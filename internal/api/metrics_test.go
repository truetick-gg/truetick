package api

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

type fakeMetrics struct {
	latest serverstats.Sample
	ok     bool
	series []serverstats.Sample
	// m, when non-nil, backs Latest per-id (used by fleet-stats tests);
	// otherwise Latest falls back to the fixed latest/ok pair above.
	m map[string]serverstats.Sample
}

func (f *fakeMetrics) Latest(id string) (serverstats.Sample, bool) {
	if f.m != nil {
		s, ok := f.m[id]
		return s, ok
	}
	return f.latest, f.ok
}
func (f *fakeMetrics) Series(string) []serverstats.Sample { return f.series }

func TestGetServerMetrics(t *testing.T) {
	fm := &fakeMetrics{
		latest: serverstats.Sample{TPS: 19.8, MSPT: 2.5, Players: 3, At: time.Unix(1, 0), TickLive: true, TPSSource: serverstats.TPSSourceCore}, ok: true,
		series: []serverstats.Sample{{TPS: 19.8, MSPT: 2.5, Players: 3, At: time.Unix(1, 0)}},
	}
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	r, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil || !r.Live || r.Tps != 19.8 || r.Players != 3 || len(r.Series) != 1 {
		t.Fatalf("metrics = %+v %v", r, err)
	}
}

func TestGetServerMetricsNoData(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{ok: false}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	r, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil || r.Live {
		t.Fatalf("expected live=false, got %+v %v", r, err)
	}
}

func TestGetServerMetricsResourceFields(t *testing.T) {
	t0 := time.Unix(100, 0)
	fm := &fakeMetrics{
		latest: serverstats.Sample{
			TickLive: false, CPUPercent: 42, MemUsedMB: 1800, MemLimitMB: 4096,
			At: t0,
		},
		ok: true,
		series: []serverstats.Sample{
			{CPUPercent: 40, MemUsedMB: 1700, MemLimitMB: 4096, At: t0},
		},
	}
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	out, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Live { // TickLive false → Live false even though sample is fresh
		t.Fatal("Live must be false when TickLive is false")
	}
	if out.CpuPercent != 42 || out.MemUsedMb != 1800 || out.MemLimitMb != 4096 {
		t.Fatalf("latest resource fields wrong: cpu=%v memUsed=%v memLimit=%v", out.CpuPercent, out.MemUsedMb, out.MemLimitMb)
	}
	if len(out.Series) != 1 || out.Series[0].CpuPercent != 40 || out.Series[0].MemLimitMb != 4096 {
		t.Fatalf("series resource fields wrong: %+v", out.Series)
	}
}

// TestGetServerMetricsCarriesHeap verifies that JVM heap gauges ride alongside
// the existing container-RSS resource fields (MemUsedMb/MemLimitMb) rather
// than replacing them — the panel needs both until it switches tiles over.
func TestGetServerMetricsCarriesHeap(t *testing.T) {
	fm := &fakeMetrics{
		latest: serverstats.Sample{
			TickLive: true, MemUsedMB: 13500, MemLimitMB: 16384,
			HeapUsedMB: 4096, HeapMaxMB: 12800,
		},
		ok: true,
	}
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	out, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.HeapUsedMb != 4096 || out.HeapMaxMb != 12800 {
		t.Fatalf("heap = %v/%v, want 4096/12800", out.HeapUsedMb, out.HeapMaxMb)
	}
	if out.MemLimitMb != 16384 {
		t.Fatalf("tier must still ride along as MemLimitMb, got %v", out.MemLimitMb)
	}
}

// tps_source is only meaningful alongside a live tick sample, and must never
// leak when there are no tick stats for it to describe. This round's proto
// change gave the wire the real TPSSource enum directly (tps_derived
// retired), so this asserts the exact enum value, not a collapsed bool.
func TestGetServerMetricsCarriesTPSSource(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	for _, tc := range []struct {
		name   string
		sample serverstats.Sample
		want   pb.TPSSource
	}{
		{"measured vanilla sample", serverstats.Sample{TPS: 20, MSPT: 0.2, TickLive: true, TPSSource: serverstats.TPSSourceMeasured, At: time.Unix(1, 0)}, pb.TPSSource_TPS_SOURCE_MEASURED},
		{"core-reported paper sample", serverstats.Sample{TPS: 19.8, MSPT: 2.5, TickLive: true, TPSSource: serverstats.TPSSourceCore, At: time.Unix(1, 0)}, pb.TPSSource_TPS_SOURCE_CORE},
		// Resource-only sample: a stray TPSSourceMeasured must not leak into the
		// response when there is no tick reading for it to describe.
		{"no tick stats", serverstats.Sample{MemLimitMB: 2048, TPSSource: serverstats.TPSSourceMeasured, At: time.Unix(1, 0)}, pb.TPSSource_TPS_SOURCE_UNSPECIFIED},
	} {
		fm := &fakeMetrics{latest: tc.sample, ok: true}
		svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
		r, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if r.TpsSource != tc.want {
			t.Errorf("%s: TpsSource = %v, want %v", tc.name, r.TpsSource, tc.want)
		}
	}
}

// Each Series point carries its OWN tps_source — the proto field existed but
// no producer filled it in, so every history point silently claimed
// TPS_SOURCE_UNSPECIFIED regardless of what the sample actually was. A future
// chart (Task 10) needs this to draw a gap instead of a fabricated 0.
func TestGetServerMetricsSeriesCarriesTPSSource(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	fm := &fakeMetrics{
		latest: serverstats.Sample{TPS: 19.8, MSPT: 2.5, TickLive: true, TPSSource: serverstats.TPSSourceCore, At: time.Unix(1, 0)},
		ok:     true,
		series: []serverstats.Sample{
			{TPS: 19.8, MSPT: 2.5, TickLive: true, TPSSource: serverstats.TPSSourceCore, At: time.Unix(1, 0)},
			{TPS: 20, MSPT: 0.2, TickLive: true, TPSSource: serverstats.TPSSourceMeasured, At: time.Unix(2, 0)},
			{MSPT: 3.0, TickLive: true, TPSSource: serverstats.TPSSourceUnspecified, At: time.Unix(3, 0)},
		},
	}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	r, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Series) != 3 {
		t.Fatalf("Series len = %d, want 3", len(r.Series))
	}
	want := []pb.TPSSource{pb.TPSSource_TPS_SOURCE_CORE, pb.TPSSource_TPS_SOURCE_MEASURED, pb.TPSSource_TPS_SOURCE_UNSPECIFIED}
	for i, w := range want {
		if r.Series[i].TpsSource != w {
			t.Errorf("Series[%d].TpsSource = %v, want %v", i, r.Series[i].TpsSource, w)
		}
	}
}

// target_tps/mspt_p95/tick_status (honest-tick-metrics Task 4) ride alongside
// tps/mspt/tps_source exactly the same way — gated on TickLive, carried
// per-point in Series too. Unlike tps_source these three need no enum
// conversion (their own zero value is unambiguous), so the failure mode this
// guards against is simpler but just as real: a handler that copies tps/mspt/
// tpsSource but forgets these three, silently dropping the tail/target/state
// word the panel needs for Task 9/10.
func TestGetServerMetricsCarriesTickDetail(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	fm := &fakeMetrics{
		latest: serverstats.Sample{
			TPS: 17.55, MSPT: 54.3, MSPTp95: 59.6, TargetTPS: 20, TickStatus: "lagging",
			TickLive: true, TPSSource: serverstats.TPSSourceMeasured, At: time.Unix(1, 0),
		},
		ok: true,
		series: []serverstats.Sample{
			{MSPT: 54.3, MSPTp95: 59.6, TargetTPS: 20, TickStatus: "lagging", TickLive: true, At: time.Unix(1, 0)},
		},
	}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	r, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.TargetTps != 20 || r.MsptP95 != 59.6 || r.TickStatus != "lagging" {
		t.Fatalf("latest tick detail not carried: targetTps=%v msptP95=%v tickStatus=%q", r.TargetTps, r.MsptP95, r.TickStatus)
	}
	if len(r.Series) != 1 || r.Series[0].TargetTps != 20 || r.Series[0].MsptP95 != 59.6 || r.Series[0].TickStatus != "lagging" {
		t.Fatalf("series tick detail not carried: %+v", r.Series)
	}
}

// Live follows TickLive alone — restored to its original behavior. An earlier
// pass in this same review gated Live on TPSSource too, which overloaded a
// field every consumer already reads as "tick data exists" (players/mspt are
// real) with a second, narrower claim ("a TPS reading exists") that isn't
// true of the same thing: a TickLive=true sample can have no TPS reading yet
// (TPSSourceUnspecified — first poll after start/wake, or any other
// rateTracker.Observe ok=false case) while its MSPT/players are perfectly
// real. Now that the wire carries tps_source directly, the consumer can tell
// 0.0 apart from a real zero on its own — that is tps_source's job, not
// Live's.
func TestGetServerMetricsLiveFollowsTickLiveNotTPSSource(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	fm := &fakeMetrics{latest: serverstats.Sample{
		TPS: 0, MSPT: 3.0, Players: 2, TickLive: true, TPSSource: serverstats.TPSSourceUnspecified, At: time.Unix(1, 0),
	}, ok: true}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	r, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Live || r.Mspt != 3.0 || r.Players != 2 {
		t.Fatalf("Live must follow TickLive alone, and real MSPT/players must still land: %+v", r)
	}
	if r.TpsSource != pb.TPSSource_TPS_SOURCE_UNSPECIFIED {
		t.Fatalf("TpsSource = %v, want UNSPECIFIED — this is how a consumer tells the 0.0 apart from a real zero", r.TpsSource)
	}
}

// headlineTestServer builds a Service wired for GetServerMetrics headline
// tests: server "s1" owned by account "a", with fm's series as its sample
// history and clock frozen at now.
func headlineTestServer(fm *fakeMetrics, now time.Time) *Service {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.now = func() time.Time { return now }
	return svc
}

// TestGetServerMetricsCarriesHeadlineTPS proves headline_tps/headline_window_seconds
// (Task 7) are computed off the full sample series via serverstats.HeadlineTPS,
// and stay independent from `tps` (the single latest poll, used by the
// sparkline/alerter) — the two are allowed to differ.
func TestGetServerMetricsCarriesHeadlineTPS(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	fm := &fakeMetrics{
		latest: serverstats.Sample{TPS: 17.6, MSPT: 5, TickLive: true, TPSSource: serverstats.TPSSourceMeasured, At: now},
		ok:     true,
		series: []serverstats.Sample{
			{At: now.Add(-30 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000, TPSSource: serverstats.TPSSourceMeasured},
			{At: now, TickLive: true, TickCountLive: true, TickCount: 100_600, TPSSource: serverstats.TPSSourceMeasured},
		},
	}
	svc := headlineTestServer(fm, now)
	r, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.HeadlineTps < 19.99 || r.HeadlineTps > 20.01 { // 600 ticks / 30s = 20.0
		t.Fatalf("HeadlineTps = %v, want ~20.0", r.HeadlineTps)
	}
	if r.HeadlineWindowSeconds != 30 {
		t.Fatalf("HeadlineWindowSeconds = %d, want 30 — the real span behind the two readings", r.HeadlineWindowSeconds)
	}
}

// TestGetServerMetricsHeadlineAbsentWithoutTwoReadings proves the honesty
// invariant this whole task exists to protect: fewer than two counter
// readings must leave headline_tps/headline_window_seconds at their honest
// zero, never a fabricated single-poll "rate". headline_window_seconds == 0
// is how a consumer tells "no headline yet" apart from a genuinely short
// (but real) window.
func TestGetServerMetricsHeadlineAbsentWithoutTwoReadings(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	fm := &fakeMetrics{
		latest: serverstats.Sample{TickLive: true, At: now},
		ok:     true,
		series: []serverstats.Sample{
			{At: now, TickLive: true, TickCountLive: true, TickCount: 100_000, TPSSource: serverstats.TPSSourceMeasured},
		},
	}
	svc := headlineTestServer(fm, now)
	r, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.HeadlineTps != 0 || r.HeadlineWindowSeconds != 0 {
		t.Fatalf("a single reading must not produce a headline, got tps=%v window=%d", r.HeadlineTps, r.HeadlineWindowSeconds)
	}
}

// TestGetServerMetricsHeadlineWindowRoundsUpSubSecond is a Task 7 review
// minor: truncating the real span down to whole seconds could print
// headline_window_seconds == 0 right next to a live, nonzero headline_tps —
// exactly the value the zero-value convention reserves for "no headline at
// all" (see TestGetServerMetricsHeadlineAbsentWithoutTwoReadings above). A
// sub-second window must round UP to 1, never truncate to 0.
//
// Task 9b moved the fixture (not the assertion): the old one was two readings
// half a second apart in a 60-second window, which is freshly-seeded history,
// and freshly-seeded history no longer yields a headline at all — its single
// step has nothing behind it to prove the world ticked through all of it
// (serverstats.activeTicking). The readings below cover the window instead:
// the counted step is the sub-second one at the window's opening edge, the
// world parks right after it, and the summed active span is the 0.5s this
// test is about.
func TestGetServerMetricsHeadlineWindowRoundsUpSubSecond(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	fm := &fakeMetrics{
		latest: serverstats.Sample{TickLive: true, At: now},
		ok:     true,
		series: []serverstats.Sample{
			{At: now.Add(-60 * time.Second), TickLive: true, TickCountLive: true, TickCount: 100_000, TPSSource: serverstats.TPSSourceMeasured},
			{At: now.Add(-59500 * time.Millisecond), TickLive: true, TickCountLive: true, TickCount: 100_010, TPSSource: serverstats.TPSSourceMeasured},
			{At: now, TickLive: true, TickCountLive: true, TickCount: 100_010, TPSSource: serverstats.TPSSourceMeasured},
		},
	}
	svc := headlineTestServer(fm, now)
	r, err := svc.GetServerMetrics(ownerCtx("a"), &pb.GetServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.HeadlineWindowSeconds != 1 {
		t.Fatalf("HeadlineWindowSeconds = %d, want 1 (ceiling of 0.5s) — 0 would misread as \"no headline\" beside a live, nonzero headline_tps", r.HeadlineWindowSeconds)
	}
	if r.HeadlineTps == 0 {
		t.Fatal("sanity: this case must have a nonzero headline_tps for the contradiction to be possible")
	}
}

// fakeTickHistoryStore is an in-memory TickHistoryStore for
// GetServerTickHistory tests. sinceArgs records every `since` bound the RPC
// actually queried, so tests can assert on the window the hours clamp
// produced without reaching into the handler's internals.
type fakeTickHistoryStore struct {
	rows      map[string][]store.TickMinute
	sinceArgs []time.Time
	limitArgs []int32
}

func (f *fakeTickHistoryStore) ListTickMinutesSince(ctx context.Context, serverID string, since time.Time, limit int32) ([]store.TickMinute, error) {
	f.sinceArgs = append(f.sinceArgs, since)
	f.limitArgs = append(f.limitArgs, limit)
	return f.rows[serverID], nil
}

// tickHistoryTestServer builds a Service wired for GetServerTickHistory
// tests: server "s1" owned by account "a", clock frozen at now, tickHistory
// store seeded with rows.
func tickHistoryTestServer(rows map[string][]store.TickMinute, now time.Time) (*Service, *fakeTickHistoryStore) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.now = func() time.Time { return now }
	th := &fakeTickHistoryStore{rows: rows}
	svc.SetTickHistoryStore(th)
	return svc, th
}

// Ownership + account scoping on every id-bearing RPC (project hard rule 7).
// Goes through the same s.ownServer helper GetServerMetrics uses — a foreign
// account must get NotFound (never PermissionDenied, which would leak that
// s1 exists at all).
func TestGetServerTickHistoryScopesToOwner(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	svc, _ := tickHistoryTestServer(nil, now)
	_, err := svc.GetServerTickHistory(ownerCtx("acct-b"), &pb.GetServerTickHistoryRequest{Id: "s1", Hours: 24})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("err = %v, want NotFound for a foreign account", err)
	}
}

// TestGetServerTickHistoryClampsWindow pins the exact clamp semantics, not
// just "somewhere in range": 0 (unset) defaults to a day, a negative value
// floors at 1, and anything past 720 ceilings there. The response's own Hours
// field must report the window actually applied in every case.
func TestGetServerTickHistoryClampsWindow(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	for _, tc := range []struct {
		in   int32
		want int32
	}{
		{0, 24},
		{-5, 1},
		{1000, 720},
		{12, 12}, // in-range values pass through unchanged
	} {
		svc, _ := tickHistoryTestServer(nil, now)
		resp, err := svc.GetServerTickHistory(ownerCtx("a"), &pb.GetServerTickHistoryRequest{Id: "s1", Hours: tc.in})
		if err != nil {
			t.Fatalf("hours=%d: %v", tc.in, err)
		}
		if resp.Hours != tc.want {
			t.Fatalf("hours=%d clamped to %d, want %d", tc.in, resp.Hours, tc.want)
		}
		if resp.Hours < minTickHistoryHours || resp.Hours > maxTickHistoryHours {
			t.Fatalf("hours=%d clamped to %d, want within [1,720]", tc.in, resp.Hours)
		}
	}
}

// TestGetServerTickHistoryQueriesSinceFromClampedHours proves the clamp isn't
// cosmetic: the store is actually queried with a `since` built from the
// CLAMPED hours, not the raw (possibly out-of-range) request value.
func TestGetServerTickHistoryQueriesSinceFromClampedHours(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	svc, th := tickHistoryTestServer(nil, now)
	if _, err := svc.GetServerTickHistory(ownerCtx("a"), &pb.GetServerTickHistoryRequest{Id: "s1", Hours: 1000}); err != nil {
		t.Fatal(err)
	}
	if len(th.sinceArgs) != 1 {
		t.Fatalf("want exactly one ListTickMinutesSince call, got %d", len(th.sinceArgs))
	}
	want := now.Add(-720 * time.Hour)
	if !th.sinceArgs[0].Equal(want) {
		t.Fatalf("since = %v, want %v (now - clamped 720h, not the raw 1000)", th.sinceArgs[0], want)
	}
}

// TestGetServerTickHistoryBoundsRowsToTheWindow proves the store is given a
// row cap sized from the CLAMPED window, not left unbounded. One row per
// minute is the table's own primary key, so a cap of hours*60+1 can never cut
// real data — but without any cap a single authenticated GET reads however
// many rows the table happens to hold for that server.
//
// The +1 is asserted explicitly rather than "some number >= hours*60": a cap
// of exactly hours*60 would be the one value that could, at a window edge,
// decide what the caller sees, and that is the property worth pinning.
func TestGetServerTickHistoryBoundsRowsToTheWindow(t *testing.T) {
	for _, tc := range []struct{ hours, want int32 }{
		{0, 24*60 + 1},     // unset → default 24h
		{1, 1*60 + 1},      // the floor
		{1000, 720*60 + 1}, // clamped down to 720h, and the cap follows the clamp
	} {
		svc, th := tickHistoryTestServer(nil, time.Unix(1_785_000_060, 0))
		if _, err := svc.GetServerTickHistory(ownerCtx("a"), &pb.GetServerTickHistoryRequest{Id: "s1", Hours: tc.hours}); err != nil {
			t.Fatal(err)
		}
		if len(th.limitArgs) != 1 || th.limitArgs[0] != tc.want {
			t.Errorf("hours=%d: limit = %v, want [%d]", tc.hours, th.limitArgs, tc.want)
		}
	}
}

// TestGetServerTickHistoryUnconfiguredStoreFails proves a Service with no
// tick-history store wired (SetTickHistoryStore never called — the zero
// value) fails closed instead of panicking on a nil interface call.
func TestGetServerTickHistoryUnconfiguredStoreFails(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "a"}}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	_, err := svc.GetServerTickHistory(ownerCtx("a"), &pb.GetServerTickHistoryRequest{Id: "s1", Hours: 24})
	if status.Code(err) != codes.Internal {
		t.Fatalf("unconfigured tick-history store must fail Internal, got %v", err)
	}
}

// TestGetServerTickHistoryMapsRows proves the store→wire mapping is complete
// and, specifically, that a NULL mspt_p95 (cores below the tick-command
// floor — Forge/NeoForge, vanilla/Fabric below 1.20.3) round-trips through
// the RPC as an ABSENT optional field, never a fabricated 0.0 that would read
// as a perfectly smooth minute.
func TestGetServerTickHistoryMapsRows(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	minute := time.Date(2026, 7, 31, 18, 4, 0, 0, time.UTC)
	p95 := 59.6
	rows := map[string][]store.TickMinute{
		"s1": {
			{ServerID: "s1", Minute: minute, TPS: 17.6, MSPTMean: 54.3, MSPTp95: &p95, Players: 3, Lagging: true, Samples: 12},
			{ServerID: "s1", Minute: minute.Add(time.Minute), TPS: 19.9, MSPTMean: 12.0, MSPTp95: nil, Players: 3, Lagging: false, Samples: 2},
		},
	}
	svc, _ := tickHistoryTestServer(rows, now)
	resp, err := svc.GetServerTickHistory(ownerCtx("a"), &pb.GetServerTickHistoryRequest{Id: "s1", Hours: 24})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Minutes) != 2 {
		t.Fatalf("Minutes len = %d, want 2", len(resp.Minutes))
	}
	m0 := resp.Minutes[0]
	if m0.Tps != 17.6 || m0.MsptMean != 54.3 || m0.Players != 3 || !m0.Lagging || m0.Samples != 12 {
		t.Fatalf("minute[0] fields wrong: %+v", m0)
	}
	if m0.MsptP95 == nil || *m0.MsptP95 != 59.6 {
		t.Fatalf("minute[0].MsptP95 = %v, want present 59.6", m0.MsptP95)
	}
	m1 := resp.Minutes[1]
	if m1.MsptP95 != nil {
		t.Fatalf("minute[1].MsptP95 = %v, want nil (NULL tail) — a core below the tick-command floor must round-trip as absent, not 0.0", *m1.MsptP95)
	}
}
