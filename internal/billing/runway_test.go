package billing

import (
	"math"
	"testing"
	"time"

	"mchost/internal/store"
)

// at builds a UTC instant on a fixed day; runway tests only care about the
// hour, because flat charges land at 00:00 UTC.
func at(hour, min int) time.Time {
	return time.Date(2026, 9, 23, hour, min, 0, 0, time.UTC)
}

// A metered-only account spends continuously: 16 GB at $0.012/GB-hour is
// 16384 × 12000 / 1024 = 192 000 µ$/h, so $3.00 lasts 3 000 000 / 192 000 =
// 15.625 h — crossing midnight changes nothing without a flat charge.
func TestRunOutMeteredOnly(t *testing.T) {
	got, ok := runOut(3_000_000, burn{meteredPerHour: 192_000}, at(12, 0), 24*time.Hour, 0)
	if !ok {
		t.Fatal("ok = false, want a run-out inside 24h")
	}
	if want := 15*time.Hour + 37*time.Minute + 30*time.Second; got != want {
		t.Fatalf("run-out = %v, want %v", got, want)
	}
}

// A flat-only account does not drain by the hour: the whole day is charged
// at 00:00 UTC, and the charge that takes the balance to $0 or below is the
// stop. $1.00 against a $1.60 day therefore lasts exactly until the next
// midnight — 4 h from 20:00, 23 h from 01:00 — not 1.00/1.60×24 = 15 h.
func TestRunOutFlatOnlyStopsAtTheMidnightCharge(t *testing.T) {
	b := burn{flatPerDay: 1_600_000}
	for _, tc := range []struct {
		now  time.Time
		want time.Duration
	}{
		{at(20, 0), 4 * time.Hour},
		{at(1, 0), 23 * time.Hour},
	} {
		got, ok := runOut(1_000_000, b, tc.now, 24*time.Hour, 0)
		if !ok || got != tc.want {
			t.Errorf("from %s: run-out = %v ok=%v, want %v", tc.now.Format("15:04"), got, ok, tc.want)
		}
	}
}

// A charge that leaves exactly $0 is a stop too: the flat biller hibernates
// at balance <= 0.
func TestRunOutFlatChargeToExactlyZeroIsAStop(t *testing.T) {
	got, ok := runOut(1_600_000, burn{flatPerDay: 1_600_000}, at(20, 0), 24*time.Hour, 0)
	if !ok || got != 4*time.Hour {
		t.Fatalf("run-out = %v ok=%v, want 4h", got, ok)
	}
}

// $2.00 covers tonight's $1.60 charge; tomorrow night's is the one it can't
// cover, 28 h out — past a 24 h window, so there is nothing to warn about yet.
func TestRunOutPastTheWindowIsNotReported(t *testing.T) {
	if got, ok := runOut(2_000_000, burn{flatPerDay: 1_600_000}, at(20, 0), 24*time.Hour, 0); ok {
		t.Fatalf("run-out = %v ok=true, want ok=false (28h is outside the 24h window)", got)
	}
}

// Mixed account from 20:00: 4 GB metered (48 000 µ$/h) takes 4 × 48 000 =
// 192 000 before midnight, the $1.60 flat charge leaves 2 000 000 − 192 000 −
// 1 600 000 = 208 000, which the metered server spends in 208 000 / 48 000 h
// = 4 h 20 min. Total: 8 h 20 min.
func TestRunOutMixedMeteredAndFlat(t *testing.T) {
	got, ok := runOut(2_000_000, burn{meteredPerHour: 48_000, flatPerDay: 1_600_000}, at(20, 0), 24*time.Hour, 0)
	if !ok {
		t.Fatal("ok = false, want a run-out inside 24h")
	}
	if want := 8*time.Hour + 20*time.Minute; got != want {
		t.Fatalf("run-out = %v, want %v", got, want)
	}
}

// Metered spend can exhaust the balance before the next flat charge lands:
// 500 000 / 192 000 h = 2 h 36 min 15 s, well before midnight.
func TestRunOutMeteredDrainsBeforeTheFlatCharge(t *testing.T) {
	got, ok := runOut(500_000, burn{meteredPerHour: 192_000, flatPerDay: 1_600_000}, at(20, 0), 24*time.Hour, 0)
	if want := 2*time.Hour + 36*time.Minute + 15*time.Second; !ok || got != want {
		t.Fatalf("run-out = %v ok=%v, want %v", got, ok, want)
	}
}

// Nothing running spends nothing: no run-out to report, however small the
// balance.
func TestRunOutWithNothingRunningIsNotReported(t *testing.T) {
	if got, ok := runOut(1, burn{}, at(20, 0), 24*time.Hour, 0); ok {
		t.Fatalf("run-out = %v ok=true, want ok=false with zero spend", got)
	}
}

// The warning tier is the tightest one the run-out falls under.
func TestLowRunwayTier(t *testing.T) {
	for _, tc := range []struct {
		runway time.Duration
		want   time.Duration
	}{
		{0, 2 * time.Hour},
		{119 * time.Minute, 2 * time.Hour},
		{2 * time.Hour, 24 * time.Hour},
		{23*time.Hour + 59*time.Minute, 24 * time.Hour},
	} {
		if got := lowRunwayTier(tc.runway); got != tc.want {
			t.Errorf("tier(%v) = %v, want %v", tc.runway, got, tc.want)
		}
	}
}

// An account's spend rate comes from the servers running right now, priced
// the way each biller charges them: metered by the GB-hour, flat by the day
// (1/30 of the GB-month price), free not from the wallet at all, partner
// discounts applied, and a server the caller skips (node down: not being
// charged) left out.
func TestBurnByAccount(t *testing.T) {
	servers := []store.Server{
		{ID: "m1", AccountID: "a", RamMB: 4096, Plan: "metered"},
		{ID: "m2", AccountID: "a", RamMB: 1024}, // empty plan bills as metered
		{ID: "f1", AccountID: "a", RamMB: 16384, Plan: "flat"},
		{ID: "free1", AccountID: "a", RamMB: 2048, Plan: "free"},
		{ID: "down", AccountID: "a", RamMB: 8192, Plan: "metered", NodeID: "eu-9"},
		{ID: "p1", AccountID: "partner", RamMB: 4096, Plan: "flat"},
	}
	got := burnByAccount(servers, map[string]int32{"partner": 5000}, 12_000, 3_000_000,
		func(s store.Server) bool { return s.NodeID == "eu-9" })

	// a: metered 4096×12000/1024 + 1024×12000/1024 = 48 000 + 12 000; flat
	// 16384 × 3 000 000 / 30720 = 1 600 000.
	if want := (burn{meteredPerHour: 60_000, flatPerDay: 1_600_000, flat: true}); got["a"] != want {
		t.Errorf("burn[a] = %+v, want %+v", got["a"], want)
	}
	// partner: 4096 MB flat is 400 000/day list, half off.
	if want := (burn{flatPerDay: 200_000, flat: true}); got["partner"] != want {
		t.Errorf("burn[partner] = %+v, want %+v", got["partner"], want)
	}
}

// A large balance at a small burn lasts centuries, which is no run-out to warn
// about. Converting that drain to a time.Duration used to overflow int64
// nanoseconds (~292 years) and wrap negative, and a negative run-out passed
// every "inside the window" check: $16k at 6 000 µ$/h (512 MB metered at
// $0.012/GB-hour) came back as -2457428h, ok=true — a 2h-tier low-balance
// warning to an account with $16 000 on it (BN-02).
func TestRunOutLargeBalanceSmallBurnIsNotReported(t *testing.T) {
	for _, tc := range []struct {
		balance int64
		b       burn
	}{
		{16_000_000_000, burn{meteredPerHour: 6_000}},  // $16k, 512 MB metered
		{40_000_000_000, burn{meteredPerHour: 12_000}}, // $40k, 1 GB metered
	} {
		if got, ok := runOut(tc.balance, tc.b, at(12, 0), 24*time.Hour, 0); ok {
			t.Errorf("runOut($%d at %d µ$/h) = %v ok=true, want ok=false (the balance lasts for centuries)", tc.balance/1_000_000, tc.b.meteredPerHour, got)
		}
	}
}

// A metered drain too long to be a Duration must not end the walk: a flat
// charge can still take the balance to $0 at the next sweep. $10 against a
// $16 day with 1 µ$/h metered beside it stops at tonight's charge, 4 h from
// 20:00 — the metered side alone (10 000 000 h) would never have.
func TestRunOutFlatChargeStillStopsBesideAnEndlessMeteredDrain(t *testing.T) {
	got, ok := runOut(10_000_000, burn{meteredPerHour: 1, flatPerDay: 16_000_000}, at(20, 0), 24*time.Hour, 0)
	if !ok || got != 4*time.Hour {
		t.Fatalf("run-out = %v ok=%v, want 4h (the midnight flat charge)", got, ok)
	}
}

// Whatever the balance and burn, a reported run-out is a real one: never
// negative and inside the window. The sweep reaches the int64 edges on
// purpose — bal*3600 itself overflows above ~$2.56 billion.
func TestRunOutReportsOnlyRunOutsInsideTheWindow(t *testing.T) {
	balances := []int64{1, 999, 1_000_000, 15_000_000_000, 16_000_000_000, 1 << 40, 2_600_000_000_000_000, math.MaxInt64 / 3600, math.MaxInt64 / 3599, math.MaxInt64}
	rates := []int64{1, 7, 6_000, 12_000, 192_000, 1 << 31}
	flats := []int64{0, 1_600_000}
	for _, bal := range balances {
		for _, rate := range rates {
			for _, flat := range flats {
				for _, now := range []time.Time{at(0, 0), at(12, 0), at(23, 59)} {
					got, ok := runOut(bal, burn{meteredPerHour: rate, flatPerDay: flat}, now, 24*time.Hour, 0)
					if ok && (got < 0 || got >= 24*time.Hour) {
						t.Errorf("runOut(%d, metered %d, flat %d, %s) = %v ok=true, want a run-out in [0, 24h)", bal, rate, flat, now.Format("15:04"), got)
					}
				}
			}
		}
	}
}

// meteredDrain is exact where bal×3600 no longer fits in int64, and saturates
// only where the true drain is longer than a Duration can hold.
func TestMeteredDrainIsExactPastInt64(t *testing.T) {
	for _, tc := range []struct {
		bal, rate int64
		want      time.Duration
	}{
		{3_000_000, 192_000, 15*time.Hour + 37*time.Minute + 30*time.Second},
		{math.MaxInt64, math.MaxInt64, time.Hour},         // bal×3600 needs 75 bits
		{math.MaxInt64, math.MaxInt64 / 2, 2 * time.Hour}, // floor, not rounded
		{16_000_000_000, 6_000, maxDrain},                 // 9.6e9 s: past ~292 years
		{math.MaxInt64 / 3600 * 2, 1, maxDrain},           // fits 64 bits, not a Duration
		{math.MaxInt64, 1, maxDrain},                      // the quotient needs more than 64 bits
		{1, 3_600_000_000, 0},                             // under a second
	} {
		if got := meteredDrain(tc.bal, tc.rate); got != tc.want {
			t.Errorf("meteredDrain(%d, %d) = %v, want %v", tc.bal, tc.rate, got, tc.want)
		}
	}
}

// The flat biller charges a day on its first hourly sweep at or after 00:00
// UTC, not at 00:00 itself: sweeping at :17 past each hour, the charge that
// $1.00 cannot cover lands at 00:17, so from the 20:17 sweep the balance
// lasts 4 h, not the 3 h 43 min to midnight. Without that, a flat estimate
// ran up to 59 minutes short.
func TestRunOutFlatChargeLandsOnTheNextSweep(t *testing.T) {
	got, ok := runOut(1_000_000, burn{flatPerDay: 1_600_000}, at(20, 17), 24*time.Hour, time.Hour)
	if !ok || got != 4*time.Hour {
		t.Fatalf("run-out = %v ok=%v, want 4h (charge on the 00:17 sweep)", got, ok)
	}
	// At the sweep that just charged today, tomorrow's charge is a full day out.
	if got, ok := runOut(1_000_000, burn{flatPerDay: 1_600_000}, at(0, 17), 24*time.Hour, time.Hour); ok {
		t.Fatalf("run-out = %v ok=true, want none inside 24h (next charge is 24 h out)", got)
	}
}
