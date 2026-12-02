package serverstats

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type recordedPost struct {
	url  string
	body string
}

// testAlerter returns an alerter with an injected recording post and a
// controllable clock. *posts accumulates every attempted POST.
func testAlerter() (*Alerter, *[]recordedPost, *time.Time) {
	a := NewAlerter()
	posts := &[]recordedPost{}
	a.post = func(url string, body []byte) error {
		*posts = append(*posts, recordedPost{url: url, body: string(body)})
		return nil
	}
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }
	return a, posts, &now
}

const hook = "https://discord.com/api/webhooks/123/abc"

// TPSSource: TPSSourceMeasured marks these as real readings, not the honest
// zero that comes with TPSSourceUnspecified — Observe now refuses to act on
// the latter (TestAlerterIgnoresUnspecifiedSource), so every pre-existing test
// in this file needs a real source to keep exercising the TPS-threshold path.
// TickStatus is deliberately left at its zero value (""): these two helpers
// drive the pure-number tests, i.e. a core with no status word at all.
func low() Sample  { return Sample{TPS: 12.0, MSPT: 80.0, Players: 4, TPSSource: TPSSourceMeasured} }
func high() Sample { return Sample{TPS: 19.9, MSPT: 3.0, Players: 4, TPSSource: TPSSourceMeasured} }

func TestAlerterFiresAfterThreeConsecutiveLowSamples(t *testing.T) {
	a, posts, _ := testAlerter()
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want exactly 1 down alert", len(*posts))
	}
	p := (*posts)[0]
	if p.url != hook {
		t.Fatalf("posted to %q, want webhook URL", p.url)
	}
	if !strings.Contains(p.body, "play.example") || !strings.Contains(p.body, "12.0") {
		t.Fatalf("down payload must carry hostname and TPS, got %s", p.body)
	}
}

func TestAlerterNormalSampleResetsLowStreak(t *testing.T) {
	a, posts, _ := testAlerter()
	a.Observe("s1", "play.example", hook, low())
	a.Observe("s1", "play.example", hook, low())
	a.Observe("s1", "play.example", hook, high()) // streak broken
	a.Observe("s1", "play.example", hook, low())
	a.Observe("s1", "play.example", hook, low())
	if len(*posts) != 0 {
		t.Fatalf("posts = %d, want 0 (2 lows never trigger)", len(*posts))
	}
}

func TestAlerterRecoveryPostAndStateReset(t *testing.T) {
	a, posts, _ := testAlerter()
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	a.Observe("s1", "play.example", hook, high())
	if len(*posts) != 2 {
		t.Fatalf("posts = %d, want down + recovery", len(*posts))
	}
	if !strings.Contains((*posts)[1].body, "recovered") {
		t.Fatalf("second post must be a recovery message, got %s", (*posts)[1].body)
	}
	// State reset: further healthy samples post nothing.
	a.Observe("s1", "play.example", hook, high())
	a.Observe("s1", "play.example", hook, high())
	if len(*posts) != 2 {
		t.Fatalf("posts = %d after recovery, want still 2", len(*posts))
	}
}

func TestAlerterCooldownSuppressesRepeatDownPosts(t *testing.T) {
	a, posts, now := testAlerter()
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want 1 down", len(*posts))
	}
	// Still low within the cooldown window: no repeat post.
	*now = now.Add(5 * time.Minute)
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d within cooldown, want still 1", len(*posts))
	}
	// Past the cooldown: the persisting outage posts again.
	*now = now.Add(11 * time.Minute) // 16m since the first post
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	if len(*posts) != 2 {
		t.Fatalf("posts = %d after cooldown elapsed, want 2", len(*posts))
	}
}

func TestAlerterRecoveryNotSuppressedByCooldown(t *testing.T) {
	// Cooldown limits down-posts only; leaving alerting always posts recovery.
	a, posts, now := testAlerter()
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	*now = now.Add(time.Minute) // well within cooldown
	a.Observe("s1", "play.example", hook, high())
	if len(*posts) != 2 {
		t.Fatalf("posts = %d, want recovery even inside cooldown", len(*posts))
	}
}

func TestAlerterEmptyWebhookPostsNothing(t *testing.T) {
	a, posts, _ := testAlerter()
	for i := 0; i < 5; i++ {
		a.Observe("s1", "play.example", "", low())
	}
	if len(*posts) != 0 {
		t.Fatalf("posts = %d with empty webhook, want 0", len(*posts))
	}
}

func TestAlerterPostErrorDoesNotBreakState(t *testing.T) {
	a, _, _ := testAlerter()
	var calls []string
	a.post = func(url string, body []byte) error {
		calls = append(calls, string(body))
		return errors.New("discord down")
	}
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low()) // down post errors; no panic
	}
	a.Observe("s1", "play.example", hook, high()) // state machine still progresses
	if len(calls) != 2 {
		t.Fatalf("post attempts = %d, want down + recovery despite errors", len(calls))
	}
	if !strings.Contains(calls[1], "recovered") {
		t.Fatalf("second attempt must be recovery, got %s", calls[1])
	}
}

func TestNilAlerterObserveIsSafe(t *testing.T) {
	var a *Alerter
	a.Observe("s1", "play.example", hook, low()) // must not panic
}

// Wiring: the collector feeds every stored sample to the alerter with the
// server's hostname and webhook from the running provider.
func TestCollectorFeedsAlerter(t *testing.T) {
	lowDial := func(string) (RCONConn, error) {
		return &fakeConn{resp: map[string]string{
			"tps":  "§6TPS from last 1m, 5m, 15m: §a12.0, §a15, §a18",
			"mspt": "§a60.0§7/§a70.0§7/§a80.0",
			"list": "There are 4 of a max of 20 players online:",
		}}, nil
	}
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "s1", RconAddr: "127.0.0.1:26600", Hostname: "play.example", AlertWebhookURL: hook}}
	}
	c := New(running, lowDial, 60, time.Minute)
	a, posts, _ := testAlerter()
	c.SetAlerter(a)
	for i := 0; i < 3; i++ {
		c.tick(context.Background())
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want 1 down alert via collector wiring", len(*posts))
	}
	if !strings.Contains((*posts)[0].body, "play.example") {
		t.Fatalf("payload must carry hostname, got %s", (*posts)[0].body)
	}
}

// TickLive alone used to be enough to feed the alerter, but the `tick` flavor
// (Task 3) sets it as soon as MSPT/status land — BEFORE a TPS reading exists
// (first poll after start/wake, or any other rateTracker.Observe ok=false
// case). A sample in that state (TickLive=true, TPSSource=Unspecified, TPS=0
// by construction) must never reach Alerter.Observe: it compares TPS against a
// threshold with no idea a 0 can mean "never measured" instead of "the server
// tanked" — before this guard, three such honestly-absent samples in a row
// would have paged the owner "TPS dropped to 0.0" for a server nobody has any
// reason to believe is unhealthy.
func TestCollectorDoesNotAlertOnUnspecifiedTPSSource(t *testing.T) {
	dial := func(string) (RCONConn, error) {
		return &fakeConn{resp: map[string]string{
			"tick query": tickFabricRunning,
			"list":       "There are 2 of a max of 20 players online: a, b",
			// Deliberately no "time query gametime" response: parseGameTime fails
			// on every pass, so TPSSource never leaves Unspecified across all 3 ticks.
		}}, nil
	}
	running := func() []ServerAddr {
		return []ServerAddr{{ID: "s1", RconAddr: "x", Type: "FABRIC", Hostname: "play.example", AlertWebhookURL: hook}}
	}
	c := New(running, dial, 60, time.Minute)
	c.logf = func(string, ...any) {} // the gametime-failure line is asserted elsewhere
	a, posts, _ := testAlerter()
	c.SetAlerter(a)
	for i := 0; i < 3; i++ {
		c.tick(context.Background())
	}
	if len(*posts) != 0 {
		t.Fatalf("posts = %d, want 0 — a never-measured TPS must never alert", len(*posts))
	}
	got, ok := c.Latest("s1")
	if !ok || !got.TickLive || got.TPSSource != TPSSourceUnspecified {
		t.Fatalf("sanity: sample must actually be in the state this test exercises: ok=%v %+v", ok, got)
	}
}

func TestAlerterEvictClearsStateForNonRunningServers(t *testing.T) {
	a, posts, _ := testAlerter()
	// Build up a 2-low streak (but do not fire).
	a.Observe("s1", "play.example", hook, low())
	a.Observe("s1", "play.example", hook, low())
	if len(*posts) != 0 {
		t.Fatalf("posts = %d with 2 lows, want 0 (no fire yet)", len(*posts))
	}
	// Evict the server (it went to sleep).
	a.Evict(map[string]bool{"s1": false})
	// One more low sample: streak should have restarted (count=1), no fire.
	a.Observe("s1", "play.example", hook, low())
	if len(*posts) != 0 {
		t.Fatalf("posts = %d after evict + 1 low, want 0 (streak restarted)", len(*posts))
	}
}

func TestAlerterEvictClearsAlertingState(t *testing.T) {
	a, posts, _ := testAlerter()
	// Fire a down alert.
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want 1 down", len(*posts))
	}
	// Evict the server while alerting.
	a.Evict(map[string]bool{"s1": false})
	// High sample: no recovery post (state was cleared).
	a.Observe("s1", "play.example", hook, high())
	if len(*posts) != 1 {
		t.Fatalf("posts = %d after evict (alerting cleared) + high, want still 1 (no recovery)", len(*posts))
	}
}

func TestAlerterEvictNilIsSafe(t *testing.T) {
	var a *Alerter
	a.Evict(map[string]bool{"s1": false}) // must not panic
}

func TestAlerterSendPostsEmbed(t *testing.T) {
	var gotURL string
	var gotBody []byte
	a := &Alerter{post: func(url string, body []byte) error { gotURL = url; gotBody = body; return nil }}
	a.Send("https://discord.com/api/webhooks/x/y", "host.tld", "🔴 boom", 0xcc3333)
	if gotURL == "" || len(gotBody) == 0 {
		t.Fatal("Send did not post")
	}
	if !strings.Contains(string(gotBody), "boom") {
		t.Fatalf("body missing text: %s", gotBody)
	}
}

// The threshold was never wrong — it was fed a derived number that clamped to
// the target and could not reach it. It now gets a measurement, and a second
// trigger catches the server that is still above 18 while its own core says it
// cannot keep up: TPS 18.5 never satisfies TPS < 18, so only the status word
// can fire this one.
func TestAlerterFiresOnCoreLaggingAboveThreshold(t *testing.T) {
	a, posts, _ := testAlerter()
	s := Sample{TPS: 18.5, MSPT: 45.0, Players: 6, TPSSource: TPSSourceMeasured, TickStatus: "lagging"}
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, s)
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want 1 — three consecutive lagging samples alert even above the TPS threshold", len(*posts))
	}
	if !strings.Contains((*posts)[0].body, "18.5") {
		t.Fatalf("down payload must still carry our own TPS measurement, got %s", (*posts)[0].body)
	}
	// The body is JSON, so a literal quoted word is backslash-escaped
	// (`\"lagging\"`) — check for the escaped form plus the attribution
	// phrase, not just the bare word, so this test would fail if the quote
	// markers or the "whose word this is" framing were dropped.
	if !strings.Contains((*posts)[0].body, `\"lagging\"`) || !strings.Contains((*posts)[0].body, "core itself reports") {
		t.Fatalf("down payload must quote the core's own status word, got %s", (*posts)[0].body)
	}
	// ...and it must not open by calling 18.5 a drop. The number never crossed
	// the threshold on this trigger; describing it as one tells the owner to go
	// look for a dip that the panel will not show them.
	if strings.Contains((*posts)[0].body, "dropped to") {
		t.Fatalf("the core's-own-word trigger must not announce a TPS drop that did not happen, got %s", (*posts)[0].body)
	}
}

// The number-crossed trigger keeps its own wording: this one really is a drop,
// and the two openers must stay distinguishable or the fix above collapses
// into one message that is wrong half the time.
func TestAlerterBelowThresholdStillSaysDropped(t *testing.T) {
	a, posts, _ := testAlerter()
	s := Sample{TPS: 12.4, MSPT: 90.0, Players: 6, TPSSource: TPSSourceMeasured, TickStatus: "running"}
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, s)
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(*posts))
	}
	if !strings.Contains((*posts)[0].body, "dropped to 12.4") {
		t.Fatalf("a genuine sub-threshold reading is a drop and should say so, got %s", (*posts)[0].body)
	}
}

// The down post used to end "We're on it — live metrics in your panel." A dip
// pages no operator: the only automatic follow-up is the lag-diagnosis
// auto-snapshot, which runs off its own detector and cooldowns whether or not
// this post goes out. Telling the owner someone is acting on an alert nobody
// acts on is exactly the claim hard rule 5 forbids; the pointer to the live
// metrics is the part that is true, and it stays. Both openers, because both
// carried the sentence.
func TestAlerterDownPostPromisesNoActionNobodyTakes(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    Sample
	}{
		{"number crossed", low()},
		{"core's own word", Sample{TPS: 18.5, MSPT: 45.0, Players: 6, TPSSource: TPSSourceMeasured, TickStatus: "lagging"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, posts, _ := testAlerter()
			for i := 0; i < 3; i++ {
				a.Observe("s1", "play.example", hook, tc.s)
			}
			if len(*posts) != 1 {
				t.Fatalf("posts = %d, want 1 down alert", len(*posts))
			}
			body := (*posts)[0].body
			if strings.Contains(body, "We're on it") {
				t.Fatalf("down post promises that someone is acting on it; nobody is paged on a dip: %s", body)
			}
			if !strings.Contains(body, "in your panel") {
				t.Fatalf("down post must still point the owner at the live metrics in the panel: %s", body)
			}
		})
	}
}

// Players is a real count only when PlayersLive says `list` answered on this
// pass — without it the field is a zero value (Sample's own doc comment). A
// plugin that reformats `list` is enough to lose the count while the tick
// stats keep arriving, and the down post then told the owner "0 players"
// about a server that may be full.
func TestAlerterDownPostCountsPlayersOnlyWhenListAnswered(t *testing.T) {
	a, posts, _ := testAlerter()
	unanswered := Sample{TPS: 12.0, MSPT: 80.0, TPSSource: TPSSourceMeasured} // Players 0, PlayersLive false
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, unanswered)
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want 1 down alert", len(*posts))
	}
	if strings.Contains((*posts)[0].body, "players") {
		t.Fatalf("down post must not print a player count that `list` never answered: %s", (*posts)[0].body)
	}

	b, counted, _ := testAlerter()
	answered := Sample{TPS: 12.0, MSPT: 80.0, Players: 6, PlayersLive: true, TPSSource: TPSSourceMeasured}
	for i := 0; i < 3; i++ {
		b.Observe("s1", "play.example", hook, answered)
	}
	if len(*counted) != 1 || !strings.Contains((*counted)[0].body, "6 players") {
		t.Fatalf("down post must carry a player count `list` did answer, got %v", *counted)
	}
}

// ObserveDetached is for a caller on an RPC path — clustersvc.ControlServer's
// ReportStats, which an agent node waits on for at most 5 seconds, while the
// webhook client gives a hanging Discord 10 seconds per post. The decision
// must still be made inside the call, in the order samples arrive (the
// recovery below only posts because the down post's state was already
// recorded when the call returned); only the POST itself may not hold the
// caller.
func TestAlerterObserveDetachedDoesNotWaitOnThePost(t *testing.T) {
	a, _, _ := testAlerter()
	release := make(chan struct{})
	posted := make(chan string, 4)
	a.post = func(url string, body []byte) error {
		<-release // Discord hangs until the test lets go
		posted <- string(body)
		return nil
	}

	returned := make(chan struct{})
	go func() {
		for i := 0; i < 3; i++ {
			a.ObserveDetached("s1", "play.example", hook, low())
		}
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("ObserveDetached waited on a hanging webhook POST")
	}
	close(release)

	next := func() string {
		t.Helper()
		select {
		case body := <-posted:
			return body
		case <-time.After(5 * time.Second):
			t.Fatal("a detached post never went out")
			return ""
		}
	}
	if body := next(); !strings.Contains(body, "dropped to 12.0") {
		t.Fatalf("first post should be the down alert, got %s", body)
	}
	a.ObserveDetached("s1", "play.example", hook, high())
	if body := next(); !strings.Contains(body, "recovered") {
		t.Fatalf("second post should be the recovery, got %s", body)
	}
}

// Recovery must require the number AND the core's word: a bounced TPS reading
// while the core still reports lagging is not something a player would call
// "fixed", and telling the owner otherwise burns trust in the next real alert.
func TestAlerterRecoveryNeedsBothConditions(t *testing.T) {
	a, posts, _ := testAlerter()
	laggingLow := Sample{TPS: 17.0, MSPT: 90.0, Players: 4, TPSSource: TPSSourceMeasured, TickStatus: "lagging"}
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, laggingLow)
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want 1 down alert to set up the recovery check", len(*posts))
	}

	// TPS recovered but the core still says it is behind: not a recovery.
	a.Observe("s1", "play.example", hook,
		Sample{TPS: 19.5, MSPT: 12.0, Players: 4, TPSSource: TPSSourceMeasured, TickStatus: "lagging"})
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, recovery must not post while the core still reports lagging", len(*posts))
	}

	// Now the core agrees too: both conditions met, recovery posts.
	a.Observe("s1", "play.example", hook,
		Sample{TPS: 19.5, MSPT: 12.0, Players: 4, TPSSource: TPSSourceMeasured, TickStatus: "running"})
	if len(*posts) != 2 {
		t.Fatalf("posts = %d, both conditions met — recovery must post", len(*posts))
	}
	if !strings.Contains((*posts)[1].body, "recovered") {
		t.Fatalf("second post must be a recovery message, got %s", (*posts)[1].body)
	}
}

// A node that sent no source sent no measurement; TPS is the honest zero that
// comes with TPSSourceUnspecified, not a real reading. The collector already
// keeps such samples from reaching Observe (they never pass its TickLive &&
// HasTPSReading gate), but Observe is called directly by these tests — and
// could be called directly by other code someday — so it must refuse to trust
// an unmeasured TPS on its own instead of relying only on the caller's gate.
func TestAlerterIgnoresUnspecifiedSource(t *testing.T) {
	a, posts, _ := testAlerter()
	for i := 0; i < 5; i++ {
		a.Observe("s1", "play.example", hook, Sample{TPS: 0, TPSSource: TPSSourceUnspecified})
	}
	if len(*posts) != 0 {
		t.Fatalf("posts = %d, want 0 — an unmeasured sample must never alert", len(*posts))
	}
}

// A core with no status word at all (Forge/NeoForge, anything pre-1.20.3,
// Pumpkin) must keep behaving exactly as it did before this task: healthy TPS
// with an empty TickStatus is not "lagging" and must not fire — the empty
// string means "this core has no such output", not "everything is fine" and
// not "it's struggling".
func TestAlerterEmptyTickStatusOnlyGatesOnTPS(t *testing.T) {
	a, posts, _ := testAlerter()
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook,
			Sample{TPS: 19.9, MSPT: 3.0, Players: 1, TPSSource: TPSSourceCore, TickStatus: ""})
	}
	if len(*posts) != 0 {
		t.Fatalf("posts = %d, want 0 — healthy TPS with no status word must not alert", len(*posts))
	}
}

// ── Posting policy the DipDetector refactor changed silently ────────────────
//
// The refactor that lifted detection into DipDetector declared its own gate
// as "alerter_test.go stays green without a single edit" — i.e. prod Discord
// alerting is unchanged. The tests below are the ones that gate would have
// needed to be true: the file was green because nothing in it exercised
// either behaviour, not because either behaviour survived.
//
// Both are restored to the shipped semantics, deliberately. See the fireDown
// comment in alerter.go for why.

// TestAlerterDeadZoneSampleDoesNotRepostWhileLatched: a sample at 18.5 TPS
// with the core NOT saying "lagging" is low by neither of the detector's two
// tells. The detector's dipping flag is still latched (nothing has crossed
// the 19 recovery threshold), and the post-cooldown leg of fireDown did not
// require the CURRENT sample to be low — so this sample re-posted "🔴 ...:
// not keeping up with the tick rate at 18.5 TPS", a sentence no instrument
// of ours supports about that sample. That is a hard-rule-5 problem, not a
// tuning preference: the number is real and the claim attached to it is not.
func TestAlerterDeadZoneSampleDoesNotRepostWhileLatched(t *testing.T) {
	a, posts, now := testAlerter()
	// Enter the dip on the core's own word, so TPS never has to go under 18.
	lagging := Sample{TPS: 17.0, MSPT: 90.0, Players: 6, TPSSource: TPSSourceMeasured, TickStatus: "lagging"}
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, lagging)
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want 1 down alert to set up the latch", len(*posts))
	}

	// Past the cooldown, so only the "is this sample actually low" gate can
	// suppress the re-post.
	*now = now.Add(16 * time.Minute)
	// 18.5 TPS, core silent: above thresholdDown (18), below thresholdUp (19)
	// — the detector calls this neither low nor a recovery, so it stays
	// latched and emits DipNone.
	a.Observe("s1", "play.example", hook,
		Sample{TPS: 18.5, MSPT: 45.0, Players: 6, TPSSource: TPSSourceMeasured, TickStatus: "running"})

	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want still 1 — a sample our own detector does not call low must not be announced as one: %q",
			len(*posts), (*posts)[len(*posts)-1].body)
	}
}

// TestAlerterRepeatDipInsideCooldownIsSuppressed: a server oscillating
// through the hysteresis band re-enters the dip repeatedly. Down needs three
// consecutive low samples; recovery needs one sample at 19+. So a flapping
// server can complete a down/recovery cycle roughly every four samples —
// against a poll cadence measured in seconds, that is a Discord post per
// minute. The cooldown is what bounds it, and it must bound the transition
// too, not only the re-post of a persisting dip.
func TestAlerterRepeatDipInsideCooldownIsSuppressed(t *testing.T) {
	a, posts, now := testAlerter()
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	a.Observe("s1", "play.example", hook, high()) // recovery posts (never cooldown-gated)
	if len(*posts) != 2 {
		t.Fatalf("posts = %d, want down + recovery", len(*posts))
	}

	*now = now.Add(time.Minute) // well inside the 15m cooldown
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low()) // dips again
	}
	if len(*posts) != 2 {
		t.Fatalf("posts = %d, want still 2 — a repeat dip inside the cooldown must not post: %q",
			len(*posts), (*posts)[len(*posts)-1].body)
	}

	a.Observe("s1", "play.example", hook, high()) // recovers, but the down above never posted
	if len(*posts) != 2 {
		t.Fatalf("posts = %d, want still 2 — a recovery with no outstanding alert must not post: %q",
			len(*posts), (*posts)[len(*posts)-1].body)
	}
}

// TestAlerterRepeatDipAfterCooldownPosts is the other half of the test
// above, and the one that keeps the fix from becoming "never post twice":
// once the cooldown has actually elapsed, a fresh dip is news and must post.
func TestAlerterRepeatDipAfterCooldownPosts(t *testing.T) {
	a, posts, now := testAlerter()
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	a.Observe("s1", "play.example", hook, high())
	if len(*posts) != 2 {
		t.Fatalf("posts = %d, want down + recovery", len(*posts))
	}

	*now = now.Add(16 * time.Minute)
	for i := 0; i < 3; i++ {
		a.Observe("s1", "play.example", hook, low())
	}
	if len(*posts) != 3 {
		t.Fatalf("posts = %d, want 3 — a dip that returns after the cooldown is news", len(*posts))
	}
	if !strings.Contains((*posts)[2].body, "dropped to 12.0") {
		t.Fatalf("third post should be the down alert for the repeat dip, got %s", (*posts)[2].body)
	}
}
