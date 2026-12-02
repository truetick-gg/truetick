package billing

import (
	"math"
	"math/bits"
	"time"

	"mchost/internal/store"
)

// Low-balance warnings go by runway — how long the balance lasts at the rate
// the account's running servers spend it — not by a fixed dollar amount: a
// fixed $0.50 was ~2.6 h of warning for a 16 GB metered server and none at
// all for a flat one (review 2026-09-22, bill-02/bill-03/diag-04).
//
// An owner is warned once when the runway drops under a day and again under
// two hours; the billers report every sweep and the notification producer
// dedups each tier per account per run-out — the UTC day the balance is
// projected to run out, so warnings on both sides of 00:00 about one run-out
// are one. The meter estimates accounts that run only metered servers (every
// tick); the flat biller estimates accounts that run a flat server (every
// hourly sweep, right after charging them).
const lowRunwayWindow = 24 * time.Hour

// lowRunwayTiers are the warning tiers, tightest first.
var lowRunwayTiers = []time.Duration{2 * time.Hour, lowRunwayWindow}

// lowRunwayTier returns the tightest tier runway is under. Callers only ask
// for a runway runOut reported inside lowRunwayWindow, so one always matches.
func lowRunwayTier(runway time.Duration) time.Duration {
	for _, t := range lowRunwayTiers {
		if runway < t {
			return t
		}
	}
	return lowRunwayWindow
}

// LowBalanceNotice is what a biller reports when an account's runway drops
// under a warning tier.
type LowBalanceNotice struct {
	AccountID string
	// ServerID is the server whose charge surfaced the balance; the notice
	// names it, but the balance and the runway belong to the whole account.
	ServerID string
	// BalanceMicros is the balance the runway was computed from.
	BalanceMicros int64
	// Runway is runOut's estimate: how long until the servers running at At
	// stop for lack of balance, if they keep running and nothing is added.
	Runway time.Duration
	// Tier is the warning tier crossed (2h or 24h) — the dedup unit.
	Tier time.Duration
	// At is the biller clock the runway was computed at. At + Runway is the
	// projected run-out, whose UTC day the producer dedups on: a warning
	// before 00:00 and one after it about the same run-out are one episode.
	At time.Time
}

// burn is an account's spend rate given the servers running right now.
type burn struct {
	meteredPerHour int64 // µ$/h, spent continuously (one debit per meter tick)
	flatPerDay     int64 // µ$, charged whole once per UTC day (see runOut)
	// flat: the account runs at least one flat server. Only the flat biller
	// knows whether such a server's charge for today has landed yet, so only
	// it estimates the runway of these accounts (right after charging them).
	flat bool
}

// burnByAccount prices each running server the way its biller charges it:
// metered at ramMB × rate / 1024 per hour, flat at DailyMicros per day, free
// not at all (the monthly grant, never the wallet), with the account's partner
// discount applied. skip drops servers that are not being charged right now
// (a node that is down) — the same servers the billers skip.
func burnByAccount(servers []store.Server, discounts map[string]int32, meteredRatePerGBHour, flatRatePerGBMonth int64, skip func(store.Server) bool) map[string]burn {
	out := map[string]burn{}
	for _, s := range servers {
		if skip != nil && skip(s) {
			continue
		}
		b := out[s.AccountID]
		switch s.Plan {
		case "free":
			continue
		case "flat":
			b.flat = true
			b.flatPerDay += Discounted(DailyMicros(s.RamMB, flatRatePerGBMonth), discounts[s.AccountID])
		default: // metered, including the legacy empty plan
			b.meteredPerHour += Discounted(int64(s.RamMB)*meteredRatePerGBHour/1024, discounts[s.AccountID])
		}
		out[s.AccountID] = b
	}
	return out
}

// runOut estimates how long balanceMicros lasts from now at spend rate b, if
// the servers behind b keep running and no money comes in: metered spend is
// continuous, while flat spend lands whole once per UTC day — on the flat
// biller's first sweep at or after 00:00 UTC, where sweeps run every
// flatSweep from now (0: exactly at 00:00). The flat biller stops a server at
// the charge that takes the balance to $0 or below, and the meter at the tick
// that does, so the result is when servers start stopping; flat servers of an
// account whose metered spend emptied it stop on the flat biller's next sweep.
//
// ok is false when the balance outlasts within, or when b spends nothing:
// there is no stop to warn about in that window.
func runOut(balanceMicros int64, b burn, now time.Time, within, flatSweep time.Duration) (time.Duration, bool) {
	if balanceMicros <= 0 {
		return 0, true
	}
	if b.meteredPerHour <= 0 && b.flatPerDay <= 0 {
		return 0, false
	}
	u := now.UTC()
	midnight := time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
	segment := midnight.Sub(u) // metered-only stretch until the next flat charge
	if flatSweep > 0 {
		segment = (segment + flatSweep - 1) / flatSweep * flatSweep // the first sweep at or after midnight
	}
	bal := balanceMicros
	var elapsed time.Duration
	for elapsed < within {
		if b.meteredPerHour > 0 {
			need := meteredDrain(bal, b.meteredPerHour)
			if need <= segment {
				if elapsed+need < within {
					return elapsed + need, true
				}
				return 0, false
			}
			bal -= b.meteredPerHour * int64(segment/time.Second) / 3600
		}
		elapsed += segment
		if elapsed >= within {
			return 0, false
		}
		bal -= b.flatPerDay
		if bal <= 0 {
			return elapsed, true
		}
		segment = 24 * time.Hour
	}
	return 0, false
}

// maxDrain is the longest whole-second time.Duration, about 292 years.
const maxDrain = time.Duration(math.MaxInt64/int64(time.Second)) * time.Second

// meteredDrain is how long bal µ$ lasts at ratePerHour µ$/h, in whole seconds,
// saturating at maxDrain. time.Duration(bal*3600/rate)*time.Second overflowed
// int64 nanoseconds for a large balance at a small burn — $16k at 6 000 µ$/h,
// 512 MB metered at $0.012/GB-hour — and wrapped negative, and a negative
// drain passed runOut's "inside the window" checks as a 2h-tier low-balance
// warning (BN-02). bal×3600 is formed in 128 bits for the same reason: it
// leaves int64 above about $2.56 billion. A saturated drain is longer than any
// segment runOut compares it with, so the walk goes on to the next flat charge
// exactly as it would with the true, longer drain.
func meteredDrain(bal, ratePerHour int64) time.Duration {
	if bal <= 0 {
		return 0
	}
	if ratePerHour <= 0 {
		return maxDrain // spends nothing: never drains
	}
	hi, lo := bits.Mul64(uint64(bal), 3600)
	if hi >= uint64(ratePerHour) {
		return maxDrain // the quotient itself needs more than 64 bits
	}
	secs, _ := bits.Div64(hi, lo, uint64(ratePerHour))
	if secs > uint64(maxDrain/time.Second) {
		return maxDrain
	}
	return time.Duration(secs) * time.Second
}
