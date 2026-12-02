package serverstats

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"mchost/internal/store"
)

// TestAggregateMinute is the oracle from the plan/brief: TPS is counted off
// the world tick counter across the window (last-first / actual seconds),
// NOT averaged from the per-poll ratios, and the minute's p95 is the WORST
// 5-second p95 in it, never their mean.
func TestAggregateMinute(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	mk := func(offset int, ticks int64, mspt, p95 float64, status string) Sample {
		return Sample{
			At: min.Add(time.Duration(offset) * time.Second), TickLive: true,
			TickCount: ticks, TickCountLive: true, TPSSource: TPSSourceMeasured,
			MSPT: mspt, MSPTp95: p95, TickStatus: status, Players: 20, PlayersLive: true,
		}
	}
	samples := []Sample{
		mk(-30, 100_000, 40, 45, "running"), // previous minute — must be ignored
		mk(0, 100_600, 54.3, 59.6, "running"),
		mk(5, 100_688, 52.0, 61.0, "lagging"),  // 88 ticks in 5s
		mk(70, 102_000, 10.0, 12.0, "running"), // next minute — must be ignored
	}

	got, ok := aggregateMinute(samples, min)
	if !ok {
		t.Fatal("two in-window samples must produce a bucket")
	}
	if got.Samples != 2 {
		t.Fatalf("samples = %d, want 2 — the count is part of the claim", got.Samples)
	}
	if got.TPS < 17.59 || got.TPS > 17.61 {
		t.Fatalf("tps = %v, want 17.6 — counted off the tick counter across the window, "+
			"not averaged from the per-poll ratios", got.TPS)
	}
	if got.MSPTp95 == nil || *got.MSPTp95 != 61.0 {
		t.Fatalf("p95 = %v, want the WORST 5s p95 in the minute, never their mean", got.MSPTp95)
	}
	if !got.Lagging {
		t.Fatal("one lagging sample makes the minute lagging")
	}
}

// TestAggregateMinuteRefusesToInvent is the negative half of the oracle: every
// case here is a state where a naive aggregator would print a fabricated
// number (0 TPS for a sleeping server, a rate from one reading, a percentile
// for a core that never sends one), and aggregateMinute must refuse instead.
func TestAggregateMinuteRefusesToInvent(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)

	if _, ok := aggregateMinute(nil, min); ok {
		t.Fatal("no samples must not become a row")
	}

	// A sleeping server's samples carry no TPS source: a gap in the chart is
	// the honest rendering, a zero would read as "the server was stalled".
	sleeping := []Sample{{At: min, TickLive: false}}
	if _, ok := aggregateMinute(sleeping, min); ok {
		t.Fatal("samples without live tick data must not become a row")
	}

	// A single reading spans no window, so there is no rate to state.
	one := []Sample{{At: min, TickLive: true, TickCount: 100, TickCountLive: true,
		TPSSource: TPSSourceMeasured, MSPT: 50}}
	if _, ok := aggregateMinute(one, min); ok {
		t.Fatal("one counter reading cannot yield a rate")
	}

	// A core that reports its own TPS has no counter readings to subtract; its
	// bucket takes the reported numbers, and the tail stays NULL.
	core := []Sample{
		{At: min, TickLive: true, TPS: 19.9, TPSSource: TPSSourceCore, MSPT: 12},
		{At: min.Add(5 * time.Second), TickLive: true, TPS: 19.7, TPSSource: TPSSourceCore, MSPT: 13},
	}
	got, ok := aggregateMinute(core, min)
	if !ok || got.MSPTp95 != nil {
		t.Fatalf("got %+v ok=%v; want a row with a NULL tail", got, ok)
	}
	if got.TPS < 19.79 || got.TPS > 19.81 {
		t.Fatalf("tps = %v, want the mean of what the core reported (19.8)", got.TPS)
	}
}

// TestAggregateMinutePauseWhenEmptyWritesNoRow is the Task 7 review's finding
// 1, at the bucket level: a genuinely running, empty vanilla/Fabric world
// (TickLive/TickCountLive stay true — this is NOT the sleeping-server case
// above, which has TickLive false) parks its own tick loop when nobody is
// online, so the counter does not move across the whole minute. Writing
// TPS=0 for that minute would persist a fabricated "the server stalled" row
// to the database and later draw it as a real dip on the 24h chart.
func TestAggregateMinutePauseWhenEmptyWritesNoRow(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	samples := []Sample{
		{At: min, TickLive: true, TickCountLive: true, TickCount: 500_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, MSPT: 0.5},
		{At: min.Add(30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 500_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, MSPT: 0.5},
	}
	if got, ok := aggregateMinute(samples, min); ok {
		t.Fatalf("an unmoving counter with nobody confirmed online must write no row, got %+v", got)
	}
}

// TestAggregateMinuteGenuineStallWritesZeroTPS is the positive half: the same
// unmoving counter, but a player is confirmed online for part of the minute —
// a real stall the operator needs to see on the chart as TPS=0, not a gap.
func TestAggregateMinuteGenuineStallWritesZeroTPS(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	samples := []Sample{
		{At: min, TickLive: true, TickCountLive: true, TickCount: 500_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 3, MSPT: 200},
		{At: min.Add(30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 500_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 3, MSPT: 200},
	}
	got, ok := aggregateMinute(samples, min)
	if !ok {
		t.Fatal("a genuine stall with players present must produce a row")
	}
	if got.TPS != 0 {
		t.Fatalf("tps = %v, want 0.0", got.TPS)
	}
}

// TestAggregateMinuteTrimsAPausedTail mirrors HeadlineTPS's own fix (rate.go,
// Task 9 review round 2): a minute that crosses the moment the world's last
// player left has a real, nonzero whole-minute delta, but dividing it by the
// full minute understates the rate for however long the trailing pause has
// lasted — and unlike the headline tile, this number gets WRITTEN TO DISK,
// so an uncorrected dip would show as a permanent false lag on the 24h chart
// at the end of every play session.
func TestAggregateMinuteTrimsAPausedTail(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	samples := []Sample{
		{At: min, TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, MSPT: 40},
		{At: min.Add(15 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_300,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, MSPT: 40},
		{At: min.Add(30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_600,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, MSPT: 40}, // last player leaves
		{At: min.Add(45 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_600,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, MSPT: 0.3}, // paused
		{At: min.Add(59 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_600,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, MSPT: 0.3}, // still paused
	}
	got, ok := aggregateMinute(samples, min)
	if !ok {
		t.Fatal("30s of real ticking in the minute must produce a bucket")
	}
	if got.TPS < 19.99 || got.TPS > 20.01 {
		t.Fatalf("tps = %v, want ~20.0 (600 ticks / 30s active) — NOT ~10.0 (600/60s, diluted by the paused tail)", got.TPS)
	}
}

// The "fully paused minute is unchanged" case is already covered, with an
// identical fixture, by TestAggregateMinutePauseWhenEmptyWritesNoRow above
// (review round 4 caught the byte-for-byte duplicate this file used to carry
// under a different name — removed rather than kept as dead weight).

// TestAggregateMinuteTrimsALeadingPause mirrors HeadlineTPS's own leading-pause
// fix (rate.go, review round 4): a minute that BEGINS paused and a player joins
// partway through must not divide the active tail's real delta by the full
// minute — that would write a permanently diluted TPS row for the first part
// of every play session, the mirror image of the round-3 tail bug.
//
// Round 5 sharpened which seconds count, and this oracle moved with it: the
// step the join landed in (:30 -> :45, 300 ticks) is excluded WITH its ticks,
// because the world was parked for an unknown part of it. The row therefore
// rests on the one step that provably ticked throughout — :45 -> :59, 280
// ticks in 14 seconds.
func TestAggregateMinuteTrimsALeadingPause(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	samples := []Sample{
		{At: min, TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, MSPT: 0.3},
		{At: min.Add(15 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 0, MSPT: 0.3}, // still paused
		{At: min.Add(30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, MSPT: 40}, // a player joins
		{At: min.Add(45 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_300,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, MSPT: 40},
		{At: min.Add(59 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_580,
			TPSSource: TPSSourceMeasured, PlayersLive: true, Players: 2, MSPT: 40},
	}
	got, ok := aggregateMinute(samples, min)
	if !ok {
		t.Fatal("14s of provable ticking in the minute must produce a bucket")
	}
	if got.TPS < 19.99 || got.TPS > 20.01 {
		t.Fatalf("tps = %v, want ~20.0 (280 ticks / 14s fully ticking) — NOT ~9.7 (580/60s, diluted by the leading pause)", got.TPS)
	}
}

// fakeSeries is an in-memory SeriesReader for BucketWriter tests.
type fakeSeries struct {
	data map[string][]Sample
}

func (f fakeSeries) Series(id string) []Sample { return f.data[id] }

// fakeTickWriter is an in-memory TickMinuteWriter, with per-server error
// injection so writeOnce's "log and keep going" behavior can be exercised.
type fakeTickWriter struct {
	mu   sync.Mutex
	rows map[string]store.TickMinute
	// calls records every UpsertTickMinute invocation in order, unlike rows
	// (keyed by ServerID, so a second write for the same server overwrites
	// the first) — lets a catchUp test see how many minutes were actually
	// backfilled, not just the most recent one.
	calls     []store.TickMinute
	err       map[string]error
	pruneDays int32
	pruned    bool
}

func (w *fakeTickWriter) UpsertTickMinute(_ context.Context, m store.TickMinute) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		if err, ok := w.err[m.ServerID]; ok {
			return err
		}
	}
	if w.rows == nil {
		w.rows = map[string]store.TickMinute{}
	}
	w.rows[m.ServerID] = m
	w.calls = append(w.calls, m)
	return nil
}

func (w *fakeTickWriter) PruneTickMinutes(_ context.Context, days int32) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pruneDays = days
	w.pruned = true
	return nil
}

func twoLiveSamples(min time.Time) []Sample {
	return []Sample{
		{At: min, TickLive: true, TickCount: 100, TickCountLive: true, TPSSource: TPSSourceMeasured, MSPT: 40},
		{At: min.Add(5 * time.Second), TickLive: true, TickCount: 188, TickCountLive: true, TPSSource: TPSSourceMeasured, MSPT: 42},
	}
}

// TestBucketWriterWriteOnceSkipsSleeping proves writeOnce writes a row (with
// ServerID stamped) for a server with an in-window bucket, and writes NOTHING
// for a sleeping server — no zero-value row, no row at all. That gap is what
// makes the eventual chart honest.
func TestBucketWriterWriteOnceSkipsSleeping(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	sr := fakeSeries{data: map[string][]Sample{
		"up":     twoLiveSamples(min),
		"asleep": {{At: min, TickLive: false}},
	}}
	w := &fakeTickWriter{}
	b := NewBucketWriter(func() []ServerAddr { return []ServerAddr{{ID: "up"}, {ID: "asleep"}} }, sr, w)
	b.writeOnce(context.Background(), min)

	row, ok := w.rows["up"]
	if !ok {
		t.Fatal("server with a live in-window bucket must get a row")
	}
	if row.ServerID != "up" {
		t.Fatalf("ServerID = %q, want %q — writeOnce must stamp it from ServerAddr", row.ServerID, "up")
	}
	if _, ok := w.rows["asleep"]; ok {
		t.Fatal("a sleeping server must not get a row at all — the gap is the honest chart, not a fabricated zero")
	}
}

// TestBucketWriterWriteOnceSurvivesOneServerError proves one server's upsert
// failure does not stop the pass from writing the others (brief: "ошибки
// логирует, не роняя цикл").
func TestBucketWriterWriteOnceSurvivesOneServerError(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	sr := fakeSeries{data: map[string][]Sample{
		"broken": twoLiveSamples(min),
		"ok":     twoLiveSamples(min),
	}}
	w := &fakeTickWriter{err: map[string]error{"broken": errors.New("db down")}}
	b := NewBucketWriter(func() []ServerAddr { return []ServerAddr{{ID: "broken"}, {ID: "ok"}} }, sr, w)
	b.writeOnce(context.Background(), min)

	if _, ok := w.rows["ok"]; !ok {
		t.Fatal("one server's upsert failure must not stop the others from being written")
	}
}

// liveSamplesAcross returns, for each of n consecutive minutes starting at
// startMin, two live TickCountLive samples 5s apart — enough for
// aggregateMinute to produce a real row for every one of them, so a catchUp
// test can assert exactly how many minutes actually got backfilled.
func liveSamplesAcross(startMin time.Time, n int) []Sample {
	var out []Sample
	tick := int64(100)
	for i := 0; i < n; i++ {
		m := startMin.Add(time.Duration(i) * time.Minute)
		out = append(out,
			Sample{At: m, TickLive: true, TickCount: tick, TickCountLive: true, TPSSource: TPSSourceMeasured, MSPT: 40},
			Sample{At: m.Add(5 * time.Second), TickLive: true, TickCount: tick + 88, TickCountLive: true, TPSSource: TPSSourceMeasured, MSPT: 42},
		)
		tick += 200
	}
	return out
}

// TestBucketWriterCatchUpNormalCaseWritesExactlyOneMinute is the steady-state
// case (no dropped/delayed ticks): lastWritten trails the newly-closed
// minute by exactly one, so catchUp must write ONE row, matching writeOnce's
// old always-one-minute behavior byte for byte.
func TestBucketWriterCatchUpNormalCaseWritesExactlyOneMinute(t *testing.T) {
	now := time.Date(2026, 7, 31, 18, 5, 30, 0, time.UTC) // mid-minute, like a real tick
	closed := now.Add(-time.Minute).Truncate(time.Minute) // 18:04:00
	lastWritten := closed.Add(-time.Minute)               // 18:03:00 — one behind, steady state
	sr := fakeSeries{data: map[string][]Sample{"s1": liveSamplesAcross(closed, 1)}}
	w := &fakeTickWriter{}
	b := NewBucketWriter(func() []ServerAddr { return []ServerAddr{{ID: "s1"}} }, sr, w)

	got := b.catchUp(context.Background(), lastWritten, now)

	if got != closed {
		t.Fatalf("returned lastWritten = %v, want %v (the newly closed minute)", got, closed)
	}
	if len(w.calls) != 1 {
		t.Fatalf("upserts = %d, want 1 — steady state must not regress writeOnce's old one-minute-per-tick behavior", len(w.calls))
	}
	if !w.calls[0].Minute.Equal(closed) {
		t.Fatalf("wrote minute %v, want %v", w.calls[0].Minute, closed)
	}
}

// TestBucketWriterCatchUpBackfillsMissedMinutes is the round-4 review's core
// finding: a delayed/dropped tick (lastWritten trailing by more than one
// minute) must not silently lose the minutes in between — every closed
// minute strictly after lastWritten gets its own row, in order, since
// UpsertTickMinute is idempotent and safe to call for a minute that already
// has one.
func TestBucketWriterCatchUpBackfillsMissedMinutes(t *testing.T) {
	now := time.Date(2026, 7, 31, 18, 8, 10, 0, time.UTC)
	closed := now.Add(-time.Minute).Truncate(time.Minute) // 18:07:00
	// lastWritten trails by 3 minutes — as if two ticks were dropped/delayed.
	lastWritten := closed.Add(-3 * time.Minute) // 18:04:00
	start := closed.Add(-2 * time.Minute)       // 18:05:00 — first minute that must be backfilled
	sr := fakeSeries{data: map[string][]Sample{"s1": liveSamplesAcross(start, 3)}}
	w := &fakeTickWriter{}
	b := NewBucketWriter(func() []ServerAddr { return []ServerAddr{{ID: "s1"}} }, sr, w)

	got := b.catchUp(context.Background(), lastWritten, now)

	if got != closed {
		t.Fatalf("returned lastWritten = %v, want %v", got, closed)
	}
	if len(w.calls) != 3 {
		t.Fatalf("upserts = %d, want 3 (18:05, 18:06, 18:07) — a delayed tick must catch up every missed minute, not just the newest", len(w.calls))
	}
	for i, want := range []time.Time{start, start.Add(time.Minute), start.Add(2 * time.Minute)} {
		if !w.calls[i].Minute.Equal(want) {
			t.Fatalf("call %d wrote minute %v, want %v — backfilled minutes must be in chronological order", i, w.calls[i].Minute, want)
		}
	}
}

// TestBucketWriterCatchUpCapsAtMaxCatchUpMinutes proves a pathological stall
// (a long GC pause, a suspended debugger, days of downtime) does not turn
// into an unbounded backfill loop — only the most recent maxCatchUpMinutes
// get written, not the entire gap back to lastWritten.
func TestBucketWriterCatchUpCapsAtMaxCatchUpMinutes(t *testing.T) {
	now := time.Date(2026, 7, 31, 20, 0, 30, 0, time.UTC)
	closed := now.Add(-time.Minute).Truncate(time.Minute) // 19:59:00
	// lastWritten is 100 minutes behind — far more than the cap.
	lastWritten := closed.Add(-100 * time.Minute)
	// Samples exist across the WHOLE 100-minute gap, so if the cap didn't
	// hold, aggregateMinute would happily produce a row for every one of
	// them — the cap must be what limits the count, not a lack of data.
	start := lastWritten.Add(time.Minute)
	sr := fakeSeries{data: map[string][]Sample{"s1": liveSamplesAcross(start, 100)}}
	w := &fakeTickWriter{}
	b := NewBucketWriter(func() []ServerAddr { return []ServerAddr{{ID: "s1"}} }, sr, w)

	got := b.catchUp(context.Background(), lastWritten, now)

	if got != closed {
		t.Fatalf("returned lastWritten = %v, want %v — always advances to the newest closed minute, even when older ones were skipped", got, closed)
	}
	if len(w.calls) != maxCatchUpMinutes {
		t.Fatalf("upserts = %d, want %d (the cap) — a 100-minute-old stall must not backfill the whole gap", len(w.calls), maxCatchUpMinutes)
	}
	earliestWritten := closed.Add(-time.Duration(maxCatchUpMinutes-1) * time.Minute)
	if !w.calls[0].Minute.Equal(earliestWritten) {
		t.Fatalf("earliest backfilled minute = %v, want %v — only the most recent %d minutes, not the oldest ones", w.calls[0].Minute, earliestWritten, maxCatchUpMinutes)
	}
}

// TestBucketWriterCatchUpNoOpWhenNothingIsMissed guards a spurious extra
// fire (or a tick arriving before a full minute has actually closed): if
// lastWritten already covers the newest closed minute, catchUp must write
// nothing and return lastWritten unchanged, not re-upsert or roll backwards.
func TestBucketWriterCatchUpNoOpWhenNothingIsMissed(t *testing.T) {
	now := time.Date(2026, 7, 31, 18, 5, 30, 0, time.UTC)
	closed := now.Add(-time.Minute).Truncate(time.Minute)
	sr := fakeSeries{data: map[string][]Sample{"s1": liveSamplesAcross(closed, 1)}}
	w := &fakeTickWriter{}
	b := NewBucketWriter(func() []ServerAddr { return []ServerAddr{{ID: "s1"}} }, sr, w)

	got := b.catchUp(context.Background(), closed, now) // lastWritten == closed already

	if got != closed {
		t.Fatalf("returned lastWritten = %v, want %v unchanged", got, closed)
	}
	if len(w.calls) != 0 {
		t.Fatalf("upserts = %d, want 0 — nothing was missed, nothing should be (re-)written", len(w.calls))
	}
}

// TestAggregateMinuteKeepsTheLastAnsweredPlayerCount pins the PlayersLive
// gate on the stored player count. `list` not answering on one poll is
// ordinary (a busy server, a slow RCON round trip), and Sample.Players has no
// absence value — it is a plain int that reads 0 in exactly that case. The
// bucket takes the LAST in-window sample's count, so an ungated assignment
// lets one unanswered `list` at the end of a minute persist "0 players" for a
// minute twenty people were playing, and that row is what the 24h chart shows
// from then on.
func TestAggregateMinuteKeepsTheLastAnsweredPlayerCount(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	samples := []Sample{
		{At: min, TickLive: true, TickCount: 100, TickCountLive: true, TPSSource: TPSSourceMeasured,
			MSPT: 40, Players: 20, PlayersLive: true},
		{At: min.Add(5 * time.Second), TickLive: true, TickCount: 200, TickCountLive: true, TPSSource: TPSSourceMeasured,
			MSPT: 42, Players: 20, PlayersLive: true},
		// Last poll of the minute: `list` didn't answer. Players is its zero
		// value here, NOT a measurement of an empty server.
		{At: min.Add(10 * time.Second), TickLive: true, TickCount: 300, TickCountLive: true, TPSSource: TPSSourceMeasured,
			MSPT: 41, Players: 0, PlayersLive: false},
	}

	got, ok := aggregateMinute(samples, min)
	if !ok {
		t.Fatal("three in-window samples must produce a bucket")
	}
	if got.Players != 20 {
		t.Fatalf("players = %d, want 20 — an unanswered `list` must not overwrite a real count with its zero value", got.Players)
	}
}

// TestAggregateMinuteZeroDeltaStillHonestWithAnUnansweredLastList is the
// companion to the gate above: playersConfirmed (the thing that licenses a
// real tps=0.0 row for a stalled world) must also come only from an ANSWERED
// `list`. Here the world genuinely stopped ticking and players were confirmed
// online mid-minute, so the honest zero still gets written even though the
// final poll's `list` went unanswered.
func TestAggregateMinuteZeroDeltaStillHonestWithAnUnansweredLastList(t *testing.T) {
	min := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	samples := []Sample{
		{At: min, TickLive: true, TickCount: 500, TickCountLive: true, TPSSource: TPSSourceMeasured,
			MSPT: 50, Players: 3, PlayersLive: true},
		{At: min.Add(30 * time.Second), TickLive: true, TickCount: 500, TickCountLive: true, TPSSource: TPSSourceMeasured,
			MSPT: 50, Players: 0, PlayersLive: false},
	}

	got, ok := aggregateMinute(samples, min)
	if !ok {
		t.Fatal("a confirmed stall with players online is a real row, not an absence")
	}
	if got.TPS != 0 {
		t.Fatalf("tps = %v, want 0 — the counter never moved while someone was online", got.TPS)
	}
	if got.Players != 3 {
		t.Fatalf("players = %d, want 3 — the last ANSWERED count", got.Players)
	}
}

// TestBucketWriterRunPrunesAtStartup pins the retention promise to the data
// rather than to process uptime. The prune ticker is 24h; a control plane
// redeployed more often than that never reaches its first tick, so without a
// startup prune server_tick_minutes grows forever while the code still says
// "30-day retention". Run must prune BEFORE it blocks on the first minute
// boundary, which is what this asserts by cancelling immediately.
func TestBucketWriterRunPrunesAtStartup(t *testing.T) {
	w := &fakeTickWriter{}
	b := NewBucketWriter(func() []ServerAddr { return nil }, fakeSeries{}, w)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Run must have pruned before it ever waits on the clock
	b.Run(ctx, 30)

	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.pruned {
		t.Fatal("Run must prune once at startup — a 24h ticker alone never fires in a process that restarts daily")
	}
	if w.pruneDays != 30 {
		t.Fatalf("pruneDays = %d, want 30 — the retention Run was given", w.pruneDays)
	}
}
