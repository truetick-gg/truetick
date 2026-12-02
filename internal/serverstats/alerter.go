package serverstats

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// Alerter posts Discord webhook notifications when a server's TPS sinks below
// threshold for consecutive samples, with a cooldown and a recovery message.
// The collector feeds it after each stored sample; for servers on agent
// nodes, clustersvc.ControlServer's ReportStats feeds a separate instance
// (ObserveDetached). Webhook errors are logged and never break polling. The
// cooldown limits down-posts only —
// leaving the alerting state always posts a recovery.
//
// Detection — the streak, the hysteresis, the TickStatus == "lagging" tell —
// is NOT reimplemented here: it lives once, in dip.go's DipDetector, and this
// type drives a private instance of it. Alerter itself holds only the
// POSTING policy on top of that: alerting mirrors "a down post is currently
// outstanding" (set when one is actually sent, cleared on recovery — a
// one-bit cache, not a second detector), and lastPost/cooldown bound how
// often ANY down post goes out, the entry into a dip included, not only the
// re-post of one already announced. A separate DipDetector instance drives auto-snapshots
// for every server regardless of whether this account ever configured
// Discord — see the comment on the early return in Observe below.
type Alerter struct {
	mu       sync.Mutex
	detector *DipDetector
	state    map[string]*alertState
	post     func(url string, body []byte) error
	now      func() time.Time
	cooldown time.Duration
}

// TPSAlarmThreshold is the tick rate under which a server is called "not
// keeping up": the Alerter's default down-trigger below, and the panel badge's
// own threshold (web/lib/tps.ts's notKeepingUp keeps a hand-written copy of
// the same 18 — no compiler links the two languages, so they move together by
// hand or not at all). Exported because config validation checks the poll
// cadence against it: a cadence wide enough to sink HeadlineFloorTPS below
// this number paints the badge red on healthy servers (rate.go).
const TPSAlarmThreshold = 18.0

// alertState is posting policy, not detection: alerting mirrors whether a
// down post is currently outstanding, and lastPost is when it was posted.
type alertState struct {
	alerting bool
	lastPost time.Time
}

func NewAlerter() *Alerter {
	// The webhook URL is user-provided but API-validated to a discord.com /
	// discordapp.com webhook prefix. Refusing to follow redirects keeps that
	// guarantee: an open redirect on discord.com is the only way the validated
	// URL could re-aim the POST at an arbitrary host.
	httpc := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	post := func(url string, body []byte) error {
		resp, err := httpc.Post(url, "application/json", bytes.NewReader(body))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("discord webhook: status %d", resp.StatusCode)
		}
		return nil
	}
	return &Alerter{
		detector: NewDipDetector(),
		state:    map[string]*alertState{},
		post:     post, now: time.Now,
		cooldown: 15 * time.Minute,
	}
}

// Observe is called by the collector for every stored sample. Nil-safe so the
// collector can call it unconditionally. A webhook POST it decides on runs on
// the caller's goroutine — fine for a scrape worker, not for an RPC handler
// (see ObserveDetached).
func (a *Alerter) Observe(serverID, hostname, webhookURL string, s Sample) {
	if a == nil {
		return
	}
	a.observe(serverID, hostname, webhookURL, s, a.send)
}

// ObserveDetached is Observe for a caller that must not wait on Discord:
// clustersvc.ControlServer's ReportStats, an RPC an agent node gives 5
// seconds, where the webhook client allows a hanging Discord 10 seconds per
// post. Detection and the posting decision still run inside this call, on the
// caller's goroutine, in the order samples arrive; only the POST itself moves
// to its own goroutine. Two posts for one server can therefore land out of
// order only when Discord takes longer to answer the first than the stats
// cadence takes to produce the sample behind the second. Nil-safe, like
// Observe.
func (a *Alerter) ObserveDetached(serverID, hostname, webhookURL string, s Sample) {
	if a == nil {
		return
	}
	a.observe(serverID, hostname, webhookURL, s, func(url, hostname, text string, color int) {
		go a.send(url, hostname, text, color)
	})
}

// observe is Observe's and ObserveDetached's shared body; send is how a post
// it decides on goes out.
func (a *Alerter) observe(serverID, hostname, webhookURL string, s Sample, send func(url, hostname, text string, color int)) {
	if webhookURL == "" {
		// Discord posting genuinely requires a webhook — this early return is
		// correct for THIS consumer. It only ever gated POSTING: detection
		// itself lives in a.detector (dip.go's DipDetector), the same type any
		// other consumer can drive with its own instance, independently of
		// whether this account ever configured Discord — e.g. an auto-snapshot,
		// fed directly by the collector under a different gate entirely.
		return
	}
	// a.detector.Observe already refuses TPSSourceUnspecified on its own — the
	// honest zero an agent node sends when it never took a reading — and
	// returns DipNone with no state change, so Observe needs no separate copy
	// of that guard to avoid paging an owner about a server that is fine.
	event := a.detector.Observe(serverID, s)

	a.mu.Lock()
	st, ok := a.state[serverID]
	if !ok {
		st = &alertState{}
		a.state[serverID] = st
	}
	// EVERY down post passes the cooldown, and every down post describes a
	// sample that is actually low. Both halves are deliberate, and both were
	// lost when detection moved into DipDetector — the refactor's declared
	// gate ("alerter_test.go green, untouched") could not see either, because
	// no test in that file exercised them.
	//
	//   - Dipping(): the detector latches until recovery, so a persisting
	//     outage emits DipDown exactly once. Discord still wants a reminder
	//     every cooldown while it continues, and that re-post is Alerter's own
	//     policy — so the condition reads the latch rather than the
	//     transition, which covers the transition sample too (dipping is set
	//     by the same Observe call that returned DipDown).
	//   - Low(): the latch only says the server has not RECOVERED. That is a
	//     weaker claim than "this sample is bad", and the two diverge inside
	//     the hysteresis band: 18.5 TPS with the core silent is above
	//     thresholdDown and below thresholdUp, so it is neither. Firing on it
	//     posts "not keeping up with the tick rate at 18.5 TPS" about a sample
	//     no instrument of ours calls low — a number with a claim attached
	//     that the measurement does not support (hard rule 5).
	//   - the cooldown gating the DipDown transition itself, not just the
	//     re-post: down needs three consecutive lows, recovery needs one
	//     sample at 19+, so a server oscillating through the band completes a
	//     cycle every ~4 samples. Without this, that is a down+recovery pair
	//     per minute at our poll cadence instead of one pair per cooldown.
	//
	// Fidelity note: the pre-refactor code required three FRESH low samples
	// after each post (its streak counter reset on fire), where this requires
	// one. The two differ only if the server leaves and re-enters "low" in the
	// seconds before a 15-minute cooldown expires; for a persisting dip they
	// are identical. Reproducing the streak reset exactly would mean the
	// detector tracking Alerter's posts, which is the coupling this refactor
	// removed.
	fireDown := a.detector.Dipping(serverID) && a.detector.Low(s) &&
		a.now().Sub(st.lastPost) >= a.cooldown
	// Recovery is gated on alerting, not on the event alone: if the down post
	// was suppressed, there is no outstanding alarm to stand down from, and a
	// lone "🟢 recovered" for an alert nobody received reads as noise.
	fireRecovery := event == DipRecovered && st.alerting
	if fireDown {
		st.alerting = true
		st.lastPost = a.now()
	}
	if fireRecovery {
		st.alerting = false
	}
	a.mu.Unlock()

	if fireDown {
		// Two triggers, so two openers. "TPS dropped to X" is only true when
		// the NUMBER is what crossed. On the core's-own-word trigger the TPS
		// can sit comfortably above the threshold — 18.5 while the core says
		// it cannot keep up is precisely the case that trigger was added for
		// — and calling that a drop misdescribes the number the reader is
		// looking at AND the reason they were paged.
		//
		// The player count rides along only when `list` answered on this pass
		// (PlayersLive): otherwise Players is a zero value, and "0 players"
		// would be a count nobody took.
		players := ""
		if s.PlayersLive {
			players = fmt.Sprintf(", %d players", s.Players)
		}
		msg := fmt.Sprintf("🔴 **%s**: TPS dropped to %.1f (MSPT %.1fms%s).", hostname, s.TPS, s.MSPT, players)
		if s.TPS >= TPSAlarmThreshold {
			msg = fmt.Sprintf("🔴 **%s**: not keeping up with the tick rate at %.1f TPS (MSPT %.1fms%s).", hostname, s.TPS, s.MSPT, players)
		}
		if s.TickStatus == "lagging" {
			// Our TPS number above is our own measurement; this is the core's
			// own word about itself. The two are different claims from
			// different sources and never belong in the same sentence — this
			// is a direct quote, not our interpretation of the number.
			msg += fmt.Sprintf(" The core itself reports its tick status as: \"%s\".", s.TickStatus)
		}
		// A pointer, not a promise. This used to say "We're on it", but a dip
		// pages nobody: the lag-diagnosis auto-snapshot is the only automatic
		// follow-up, and it runs off its own detector and cooldowns whether or
		// not this post goes out.
		msg += " Live metrics are in your panel."
		send(webhookURL, hostname, msg, 0xcc3333)
	}
	if fireRecovery {
		send(webhookURL, hostname, fmt.Sprintf("🟢 **%s**: TPS recovered to %.1f.", hostname, s.TPS), 0x33aa55)
	}
}

// Evict drops alert state for servers that are no longer running, mirroring
// the collector's metric eviction: a slept server starts a fresh streak on
// wake instead of completing a stale one across the gap. Forwards to the
// detector's own Evict for the same reason — its streak/dipping state must
// reset on the same eviction, not just Alerter's posting-policy state.
func (a *Alerter) Evict(running map[string]bool) {
	if a == nil {
		return
	}
	a.detector.Evict(running)
	a.mu.Lock()
	defer a.mu.Unlock()
	for id := range a.state {
		if !running[id] {
			delete(a.state, id)
		}
	}
}

// Send posts a single embed to a validated Discord webhook URL. Exported so the
// control-plane can reuse the SSRF-safe client for start-failure notifications.
func (a *Alerter) Send(url, hostname, text string, color int) { a.send(url, hostname, text, color) }

func (a *Alerter) send(url, hostname, text string, color int) {
	body, _ := json.Marshal(map[string]any{
		"embeds": []map[string]any{{"description": text, "color": color}},
	})
	if err := a.post(url, body); err != nil {
		log.Printf("alerter: %s: %v", hostname, err)
	}
}
