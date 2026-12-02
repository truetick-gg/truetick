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

func TestSetPublicStatusMintsStableSlug(t *testing.T) {
	svc, _ := newAlertSvc()
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "mysmp.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	// First enable mints a slug.
	got, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: false})
	if err != nil || !got.PublicStatusEnabled || got.PublicSlug == "" {
		t.Fatalf("enable: %+v err=%v", got, err)
	}
	slug := got.PublicSlug
	// Toggling show_address / disabling does NOT change the slug.
	got, _ = svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: false, ShowAddress: false})
	if got.PublicSlug != slug || got.PublicStatusEnabled {
		t.Fatalf("disable changed slug or flag: %+v", got)
	}
	// Non-owner is rejected.
	if _, err := svc.SetPublicStatus(ownerCtx("b"), &pb.SetPublicStatusRequest{Id: "s1", Enabled: true}); status.Code(err) != codes.NotFound {
		t.Fatalf("non-owner: want NotFound, got %v", err)
	}
}

func TestGetPublicServerStatusGating(t *testing.T) {
	svc, fc := newAlertSvc()
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "mysmp.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	// Disabled / unknown slug → NotFound (anonymous ctx, no account).
	if _, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: "nope-x1y2z3"}); status.Code(err) != codes.NotFound {
		t.Fatalf("unknown slug: want NotFound, got %v", err)
	}
	en, _ := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: false})
	// Mutate the internal Addr to a sentinel so we can prove it is never leaked;
	// the public page must expose Hostname, not this value. Also pin Hostname to
	// a known sentinel directly in the fake store: CreateServer now derives the
	// region-less hostname itself (Task 5) rather than honouring the
	// client-supplied r.Hostname used above, and this test's concern is the
	// show_address gating, not hostname derivation.
	srv := fc.m["s1"]
	srv.Addr = "10.0.0.5:25571"
	srv.Hostname = "mysmp.na.truetick.gg"
	fc.m["s1"] = srv

	// Enabled, address hidden → addr empty, honest-empty metrics.
	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if res.Addr != "" {
		t.Fatalf("addr leaked while show_address=false: %q", res.Addr)
	}
	if res.Live {
		t.Fatalf("expected honest-empty (no metrics), got live")
	}

	// Flip show_address → Hostname is exposed, internal Addr is not.
	svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: true})
	res, _ = svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if res.Addr != "mysmp.na.truetick.gg" {
		t.Fatalf("addr not shown while show_address=true: %q", res.Addr)
	}
	if res.Addr == "10.0.0.5:25571" {
		t.Error("internal addr leaked")
	}

	// Disabled slug and unknown slug both return NotFound (anti-enumeration).
	_, unknownErr := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: "nope-x1y2z3"})
	if status.Code(unknownErr) != codes.NotFound {
		t.Fatalf("unknown slug: want NotFound, got %v", unknownErr)
	}

	svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: false})
	_, disabledErr := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})

	// Disabled and unknown slugs must be INDISTINGUISHABLE to a caller (anti-enumeration).
	if status.Code(disabledErr) != status.Code(unknownErr) {
		t.Fatalf("disabled slug code differs from unknown slug: disabled=%v, unknown=%v", status.Code(disabledErr), status.Code(unknownErr))
	}
	if status.Convert(disabledErr).Message() != status.Convert(unknownErr).Message() {
		t.Fatalf("disabled slug message differs from unknown slug: disabled=%q, unknown=%q", status.Convert(disabledErr).Message(), status.Convert(unknownErr).Message())
	}
}

// TestGetPublicServerStatusEnrichment seeds player samples + a run of
// state.* events on a public-enabled server and asserts the four
// peak-players/uptime% fields (SEO Phase 1b, Task 3) are populated and in
// range, without leaking anything beyond the existing public-safe surface.
func TestGetPublicServerStatusEnrichment(t *testing.T) {
	svc, fc := newAlertSvc()
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "mysmp.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: false})
	if err != nil {
		t.Fatal(err)
	}
	// Mark the server currently running (uptime start-state fallback when no
	// prior history exists before the window).
	srv := fc.m["s1"]
	srv.State = "running"
	fc.m["s1"] = srv

	now := time.Now()
	// Player samples: one inside the 24h window, one only inside the 7d
	// window, both feeding a higher 7d peak than 24h.
	fc.playerSamples = map[string][]fakePlayerSample{
		"s1": {
			{at: now.Add(-1 * time.Hour), players: 5},
			{at: now.Add(-30 * time.Hour), players: 12}, // outside 24h, inside 7d
		},
	}
	// A hibernate/wake pair inside the 24h window: down for 10h, then back
	// up for the trailing 10h (window start-state falls back to "running"
	// since there's no event before -24h).
	fc.events = map[string][]store.ServerEvent{
		"s1": {
			{ID: "e1", ServerID: "s1", Kind: "state.hibernated", CreatedAt: now.Add(-20 * time.Hour)},
			{ID: "e2", ServerID: "s1", Kind: "state.running", CreatedAt: now.Add(-10 * time.Hour)},
		},
	}

	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatal(err)
	}
	if res.PeakPlayers_24H != 5 {
		t.Errorf("PeakPlayers_24H = %d, want 5", res.PeakPlayers_24H)
	}
	if res.PeakPlayers_7D != 12 {
		t.Errorf("PeakPlayers_7D = %d, want 12", res.PeakPlayers_7D)
	}
	// 24h window: up 0..4h (4h), down 4..14h (10h), up 14..24h (10h) => 14/24 ~= 58.3%.
	if res.UptimePct_24H < 58 || res.UptimePct_24H > 59 {
		t.Errorf("UptimePct_24H = %.2f, want ~58.3", res.UptimePct_24H)
	}
	if res.UptimePct_24H < 0 || res.UptimePct_24H > 100 || res.UptimePct_7D < 0 || res.UptimePct_7D > 100 {
		t.Fatalf("uptime pct out of [0,100]: 24h=%.2f 7d=%.2f", res.UptimePct_24H, res.UptimePct_7D)
	}
	// Anti-leak: the public response has no account/owner-only field to check
	// against (the pb type structurally excludes them) — Addr stays empty
	// since ShowAddress was never enabled for this server.
	if res.Addr != "" {
		t.Fatalf("addr leaked while show_address=false: %q", res.Addr)
	}
}

// TestGetPublicServerStatusEnrichmentYoungServer covers the C1 fix: a server
// younger than the reporting window must never have uptime% computed over
// the pre-existence period. Without the createdAt clamp, the 7d window here
// would fall back to "running" for the ~4 days before the server existed
// (no event before window-start => runningNow fallback), inflating
// UptimePct_7D to ~85.7% instead of the true ~66.7% over its real ~3-day
// lifetime.
func TestGetPublicServerStatusEnrichmentYoungServer(t *testing.T) {
	svc, fc := newAlertSvc()
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "young.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: false})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	// Server created 3 days ago (well inside the 7d window, outside the 24h
	// window) and currently running.
	srv := fc.m["s1"]
	srv.State = "running"
	srv.CreatedAt = now.Add(-72 * time.Hour)
	fc.m["s1"] = srv

	// Since creation: running for the first 24h, hibernated for the next 24h,
	// running again for the trailing 24h. Both events postdate CreatedAt, so
	// LastEventBefore(from=CreatedAt) finds nothing and the fallback is
	// runningNow=true — matching "running right when created" here.
	fc.events = map[string][]store.ServerEvent{
		"s1": {
			{ID: "e1", ServerID: "s1", Kind: "state.hibernated", CreatedAt: now.Add(-48 * time.Hour)},
			{ID: "e2", ServerID: "s1", Kind: "state.running", CreatedAt: now.Add(-24 * time.Hour)},
		},
	}

	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatal(err)
	}
	// 7d window clamped to the server's real 72h lifetime: running 0..24h
	// (24h), hibernated 24..48h (24h), running 48..72h (24h) => 48/72 =
	// 66.666...%. Pre-fix (no clamp) this would compute over the full 168h
	// window with a phantom-running pre-existence gap => ~85.71%.
	if res.UptimePct_7D < 66.6 || res.UptimePct_7D > 66.7 {
		t.Fatalf("UptimePct_7D = %.4f, want ~66.6667 (clamped to server lifetime)", res.UptimePct_7D)
	}
	// 24h window is entirely within the server's lifetime (createdAt is 72h
	// ago, well before the 24h window start) so the clamp is a no-op here:
	// hibernated 24..48h ago, running the trailing 24h => 100%.
	if res.UptimePct_24H != 100 {
		t.Fatalf("UptimePct_24H = %.4f, want 100 (clamp is a no-op for a window inside the server's lifetime)", res.UptimePct_24H)
	}
}

// The bug this fix closes, and it predates this branch: GetPublicServerStatus
// used to key `live`/`tps` off Latest()'s own ok, which is true for ANY fresh
// sample — including a resource-only one with no RCON at all (a VELOCITY
// proxy, or here, a server whose collector sample never got a tick reading).
// TickLive is the real "tick data is real" gate, same as every other metrics
// endpoint (metrics.go, admin.go, admin_forensics.go) — and this is the most
// public surface in the product (the /s/<slug> page and its badge.svg, per
// web/lib/badge.ts), so a fabricated "live: true, tps: 0.0" here is the worst
// place for it to happen: it renders as a red 0.0 badge on a page anyone can
// see, including the owner's prospective customers.
func TestGetPublicServerStatusGatesOnTickLive(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"s1": {TPS: 0, MSPT: 0, Players: 0, TickLive: false, CPUPercent: 3, MemLimitMB: 512, At: time.Now()},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetApiKeys(&fakeApiKeys{})
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "resource-only.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: false})
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if res.Live {
		t.Fatalf("a resource-only (TickLive=false) sample must not report live: %+v", res)
	}
	if res.Tps != 0 || res.TpsSource != pb.TPSSource_TPS_SOURCE_UNSPECIFIED {
		t.Fatalf("tps/tps_source must stay honest-empty when not live: %+v", res)
	}
}

// The positive case: a genuinely live sample publishes its real tps AND
// tps_source, exactly like the owner-facing GetServerMetrics.
func TestGetPublicServerStatusCarriesTPSSource(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"s1": {TPS: 19.8, MSPT: 2.5, Players: 3, TickLive: true, TPSSource: serverstats.TPSSourceCore, At: time.Now()},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetApiKeys(&fakeApiKeys{})
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "live.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: false})
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !res.Live || res.Tps != 19.8 || res.Mspt != 2.5 || res.Players != 3 {
		t.Fatalf("a live sample must publish its real numbers: %+v", res)
	}
	if res.TpsSource != pb.TPSSource_TPS_SOURCE_CORE {
		t.Fatalf("TpsSource = %v, want CORE", res.TpsSource)
	}
}

// The exact state neither of the two tests above constructs: TickLive=true
// (tick data is real — MSPT/players land) but TPSSource=Unspecified (no TPS
// reading exists yet — first poll after start/wake, or any other
// rateTracker.Observe ok=false case). This is the correct, already-existing
// Go-side contract this round locks in with a test: Live stays true (TickLive
// drives it, not TPSSource — see TestGetServerMetricsLiveFollowsTickLiveNotTPSSource
// for why), Tps is honestly 0, and TpsSource says UNSPECIFIED so the consumer
// — badge.ts, og-status.ts, PublicStatus.tsx, all on the most public surface
// in the product — can render the absence as an absence instead of a
// measured zero.
func TestGetPublicServerStatusLiveWithNoTPSReading(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"s1": {TPS: 0, MSPT: 3.0, Players: 2, TickLive: true, TPSSource: serverstats.TPSSourceUnspecified, At: time.Now()},
	}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetApiKeys(&fakeApiKeys{})
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "unmeasured.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: false})
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !res.Live || res.Mspt != 3.0 || res.Players != 2 {
		t.Fatalf("Live follows TickLive; MSPT/players are real regardless of TPSSource: %+v", res)
	}
	if res.TpsSource != pb.TPSSource_TPS_SOURCE_UNSPECIFIED {
		t.Fatalf("TpsSource = %v, want UNSPECIFIED", res.TpsSource)
	}
}

// Each Series point carries its OWN tps_source — mirrors
// TestGetServerMetricsSeriesCarriesTPSSource for the public endpoint.
func TestGetPublicServerStatusSeriesCarriesTPSSource(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fm := &fakeMetrics{
		m: map[string]serverstats.Sample{
			"s1": {TPS: 19.8, MSPT: 2.5, TickLive: true, TPSSource: serverstats.TPSSourceCore, At: time.Now()},
		},
		series: []serverstats.Sample{
			{TPS: 19.8, MSPT: 2.5, TickLive: true, TPSSource: serverstats.TPSSourceCore, At: time.Unix(1, 0)},
			{MSPT: 3.0, TickLive: true, TPSSource: serverstats.TPSSourceUnspecified, At: time.Unix(2, 0)},
		},
	}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetApiKeys(&fakeApiKeys{})
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "series.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: false})
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(res.Series) != 2 {
		t.Fatalf("Series len = %d, want 2", len(res.Series))
	}
	if res.Series[0].TpsSource != pb.TPSSource_TPS_SOURCE_CORE {
		t.Errorf("Series[0].TpsSource = %v, want CORE", res.Series[0].TpsSource)
	}
	if res.Series[1].TpsSource != pb.TPSSource_TPS_SOURCE_UNSPECIFIED {
		t.Errorf("Series[1].TpsSource = %v, want UNSPECIFIED", res.Series[1].TpsSource)
	}
}

// target_tps/mspt_p95/tick_status (honest-tick-metrics Task 4) must ride
// alongside tps/mspt/tps_source on the MOST public surface too — mirrors
// TestGetPublicServerStatusCarriesTPSSource, plus the series.
func TestGetPublicServerStatusCarriesTickDetail(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	sample := serverstats.Sample{
		TPS: 17.55, MSPT: 54.3, MSPTp95: 59.6, TargetTPS: 20, TickStatus: "lagging",
		Players: 20, TickLive: true, TPSSource: serverstats.TPSSourceMeasured, At: time.Now(),
	}
	fm := &fakeMetrics{
		m:      map[string]serverstats.Sample{"s1": sample},
		series: []serverstats.Sample{sample},
	}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetApiKeys(&fakeApiKeys{})
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "tickdetail.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true, ShowAddress: false})
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if res.TargetTps != 20 || res.MsptP95 != 59.6 || res.TickStatus != "lagging" {
		t.Fatalf("latest tick detail not carried: targetTps=%v msptP95=%v tickStatus=%q", res.TargetTps, res.MsptP95, res.TickStatus)
	}
	if len(res.Series) != 1 || res.Series[0].TargetTps != 20 || res.Series[0].MsptP95 != 59.6 || res.Series[0].TickStatus != "lagging" {
		t.Fatalf("series tick detail not carried: %+v", res.Series)
	}
}

// TestGetPublicServerStatusWakesOnJoin: the public page used to tell every
// visitor of a non-running server that it "wakes the instant a player joins",
// but the public state collapses every non-running state into "sleeping".
// wakes_on_join mirrors what a join really does: the node's wakeJoinBlocked
// (a boot in progress admits the join whatever the toggle) and the admit gates
// a sleeping server fails on — state, toggle, quota, frozen, wallet, email,
// free grant, spend cap. Transient refusals (capacity, disk, a move) are not
// modelled.
func TestGetPublicServerStatusWakesOnJoin(t *testing.T) {
	fb := &fakeBilling{walletPos: true}
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := NewService(fc, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetApiKeys(&fakeApiKeys{})
	svc.SetFreeGrantSeconds(3600)
	sc := &fakeSpendCap{}
	svc.SetSpendCapStore(sc)
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "w.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, _ := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true})
	type tc struct {
		name   string
		mutate func(*store.Server)
		wallet bool
		free   int64
		capped bool // metered spend cap reached this month
		want   bool
	}
	for _, c := range []tc{
		{"hibernated, toggle on", func(s *store.Server) { s.State, s.WakeOnJoin = "hibernated", true }, true, 0, false, true},
		{"hibernated, toggle off", func(s *store.Server) { s.State, s.WakeOnJoin = "hibernated", false }, true, 0, false, false},
		{"running: nothing to wake", func(s *store.Server) { s.State, s.WakeOnJoin = "running", true }, true, 0, false, false},
		{"starting, toggle off: the join rides the boot", func(s *store.Server) { s.State, s.WakeOnJoin = "starting", false }, true, 0, false, true},
		{"start_failed: auto-wake latched off", func(s *store.Server) { s.State, s.WakeOnJoin = "start_failed", true }, true, 0, false, false},
		{"install_failed", func(s *store.Server) { s.State, s.WakeOnJoin = "install_failed", true }, true, 0, false, false},
		{"installing", func(s *store.Server) { s.State, s.WakeOnJoin = "installing", true }, true, 0, false, false},
		{"stopping", func(s *store.Server) { s.State, s.WakeOnJoin = "stopping", true }, true, 0, false, false},
		{"over disk quota", func(s *store.Server) { s.State, s.WakeOnJoin, s.QuotaExceeded = "hibernated", true, true }, true, 0, false, false},
		{"empty wallet", func(s *store.Server) { s.State, s.WakeOnJoin, s.QuotaExceeded = "hibernated", true, false }, false, 0, false, false},
		{"free plan, grant used up", func(s *store.Server) { s.State, s.WakeOnJoin, s.Plan = "hibernated", true, "free" }, true, 3600, false, false},
		{"metered, spend cap reached", func(s *store.Server) { s.State, s.WakeOnJoin, s.Plan = "hibernated", true, "metered" }, true, 0, true, false},
		{"free plan, grant left", func(s *store.Server) { s.State, s.WakeOnJoin, s.Plan = "hibernated", true, "free" }, true, 60, false, true},
	} {
		srv := fc.m["s1"]
		srv.Plan, srv.QuotaExceeded = "metered", false
		c.mutate(&srv)
		fc.m["s1"] = srv
		fb.walletPos, fb.freeUsedSecs = c.wallet, c.free
		sc.cap, sc.spend = 0, 0
		if c.capped {
			sc.cap, sc.spend = 5_000_000, 5_000_000
		}
		res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
		if err != nil {
			t.Fatal(err)
		}
		if res.WakesOnJoin != c.want {
			t.Errorf("%s: wakes_on_join=%v, want %v", c.name, res.WakesOnJoin, c.want)
		}
	}
}
