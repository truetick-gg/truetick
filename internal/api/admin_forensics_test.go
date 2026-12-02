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

// fakeForensics is an in-memory implementation of ForensicsStore. recorded
// captures every RecordServerEvent call (admin-ops, slice 3, Task 3: the
// freeze stop-loop logs one system event per stopped server via
// recordOpsEvent) in call order.
type fakeForensics struct {
	evs      []store.ServerEvent
	recorded []store.ServerEvent
}

func (f *fakeForensics) ListServerEvents(_ context.Context, _ string, _ int) ([]store.ServerEvent, error) {
	return f.evs, nil
}

func (f *fakeForensics) RecordServerEvent(_ context.Context, e store.ServerEvent) error {
	f.recorded = append(f.recorded, e)
	return nil
}

// forensicsSvc builds a Service wired with the given cache/metrics/router and
// optional forensics/audit stores, seeded with an admin role for adminAcct
// (mirrors newAdminSvc in admin_test.go).
func forensicsSvc(fc *fakeCache, fm *fakeMetrics, fr *fakeRouter, ff ForensicsStore, as AuditStore) *Service {
	fa := &fakeAdmin{
		roles:  map[string]string{adminAcct: "admin", "acc-user": "user"},
		emails: map[string]string{"acc1": "u1@x.com"},
	}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, fm,
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{},
		nil, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	if ff != nil {
		svc.SetForensicsStore(ff)
	}
	if as != nil {
		svc.SetAuditStore(as)
	}
	return svc
}

// TestAdminForensicsRequiresAdmin verifies all four admin forensics RPCs
// reject a non-admin caller with PermissionDenied.
func TestAdminForensicsRequiresAdmin(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acc1"}}}
	svc := forensicsSvc(fc, &fakeMetrics{}, &fakeRouter{}, nil, nil)
	ctx := platformCtx("acc-user") // role "user", not admin

	if _, err := svc.AdminGetServer(ctx, &pb.AdminGetServerRequest{Id: "s1"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("AdminGetServer code = %v, want PermissionDenied", status.Code(err))
	}
	if _, err := svc.AdminServerTimeline(ctx, &pb.AdminServerTimelineRequest{Id: "s1"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("AdminServerTimeline code = %v, want PermissionDenied", status.Code(err))
	}
	if _, err := svc.AdminServerMetrics(ctx, &pb.AdminServerMetricsRequest{Id: "s1"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("AdminServerMetrics code = %v, want PermissionDenied", status.Code(err))
	}
	if _, err := svc.AdminGetServerLogs(ctx, &pb.AdminGetServerLogsRequest{Id: "s1"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("AdminGetServerLogs code = %v, want PermissionDenied", status.Code(err))
	}
}

// TestAdminGetServer verifies the server + ownerEmail + live sample fields
// for a server with a live tick sample (mirroring TestAdminListServersAndStates).
func TestAdminGetServer(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"a": {ID: "a", State: "running", AccountID: "acc1"}}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"a": {TPS: 12.4, MSPT: 55, Players: 2, At: time.Unix(100, 0), TickLive: true, TPSSource: serverstats.TPSSourceCore},
	}}
	svc := forensicsSvc(fc, fm, &fakeRouter{}, nil, nil)

	r, err := svc.AdminGetServer(adminCtx(), &pb.AdminGetServerRequest{Id: "a"})
	if err != nil {
		t.Fatalf("AdminGetServer: %v", err)
	}
	if r.OwnerEmail != "u1@x.com" {
		t.Errorf("OwnerEmail = %q, want u1@x.com", r.OwnerEmail)
	}
	if !r.Live || r.Tps != 12.4 || r.Mspt != 55 || r.Players != 2 {
		t.Errorf("live sample = %+v", r)
	}
	if r.Server == nil || r.Server.Id != "a" {
		t.Errorf("Server = %+v", r.Server)
	}
}

// Live follows TickLive alone — restored to its original behavior after an
// earlier pass in this same review gated it on TPSSource too (overloading a
// field every consumer reads as "tick data exists" with the narrower claim "a
// TPS reading exists", which isn't the same thing: TickLive can be true with
// no TPS reading yet — first poll after start/wake, or any other
// rateTracker.Observe ok=false case). Now that the wire carries tps_source
// directly, that is the consumer's way to tell a real zero from an absence —
// not Live. Mirrors TestGetServerMetricsLiveFollowsTickLiveNotTPSSource for
// AdminGetServer.
func TestAdminGetServerLiveFollowsTickLiveNotTPSSource(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"a": {ID: "a", State: "running", AccountID: "acc1"}}}
	fm := &fakeMetrics{m: map[string]serverstats.Sample{
		"a": {TPS: 0, MSPT: 3.0, Players: 2, At: time.Unix(100, 0), TickLive: true, TPSSource: serverstats.TPSSourceUnspecified},
	}}
	svc := forensicsSvc(fc, fm, &fakeRouter{}, nil, nil)

	r, err := svc.AdminGetServer(adminCtx(), &pb.AdminGetServerRequest{Id: "a"})
	if err != nil {
		t.Fatalf("AdminGetServer: %v", err)
	}
	if !r.Live || r.Mspt != 3.0 || r.Players != 2 {
		t.Fatalf("Live must follow TickLive alone, and real MSPT/players must still land: %+v", r)
	}
	if r.TpsSource != pb.TPSSource_TPS_SOURCE_UNSPECIFIED {
		t.Fatalf("TpsSource = %v, want UNSPECIFIED", r.TpsSource)
	}
}

// TestAdminGetServerNotFound verifies an unknown server id returns NotFound.
func TestAdminGetServerNotFound(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	svc := forensicsSvc(fc, &fakeMetrics{}, &fakeRouter{}, nil, nil)
	if _, err := svc.AdminGetServer(adminCtx(), &pb.AdminGetServerRequest{Id: "missing"}); status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", status.Code(err))
	}
}

// TestAdminServerTimelineMergesAndOrders verifies system events (server_events)
// and user actions (server_audit) are merged into one reverse-chronological
// feed, and that limit is respected against the FINAL merged list.
func TestAdminServerTimelineMergesAndOrders(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acc1"}}}
	ff := &fakeForensics{evs: []store.ServerEvent{
		{Kind: "state.running", Detail: "wake", CreatedAt: time.Unix(300, 0)},
		{Kind: "state.hibernated", Detail: "idle", CreatedAt: time.Unix(100, 0)},
	}}
	as := &fakeAuditStore{cannedList: []store.AuditEntry{
		{Action: "power.stop", Detail: "manual", UserID: "user-1", CreatedAt: time.Unix(200, 0)},
	}}
	svc := forensicsSvc(fc, &fakeMetrics{}, &fakeRouter{}, ff, as)

	r, err := svc.AdminServerTimeline(adminCtx(), &pb.AdminServerTimelineRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("AdminServerTimeline: %v", err)
	}
	if len(r.Entries) != 3 {
		t.Fatalf("entries = %d, want 3: %+v", len(r.Entries), r.Entries)
	}
	// ts desc: 300 (system), 200 (user, actor set), 100 (system).
	if r.Entries[0].Ts.AsTime().Unix() != 300 || r.Entries[0].Source != "system" {
		t.Errorf("entry[0] = %+v", r.Entries[0])
	}
	if r.Entries[1].Ts.AsTime().Unix() != 200 || r.Entries[1].Source != "user" || r.Entries[1].Actor != "user-1" {
		t.Errorf("entry[1] = %+v", r.Entries[1])
	}
	if r.Entries[2].Ts.AsTime().Unix() != 100 || r.Entries[2].Source != "system" {
		t.Errorf("entry[2] = %+v", r.Entries[2])
	}

	// limit=2 -> the two newest.
	r2, err := svc.AdminServerTimeline(adminCtx(), &pb.AdminServerTimelineRequest{Id: "s1", Limit: 2})
	if err != nil {
		t.Fatalf("AdminServerTimeline limit=2: %v", err)
	}
	if len(r2.Entries) != 2 {
		t.Fatalf("limited entries = %d, want 2: %+v", len(r2.Entries), r2.Entries)
	}
	if r2.Entries[0].Ts.AsTime().Unix() != 300 || r2.Entries[1].Ts.AsTime().Unix() != 200 {
		t.Errorf("limited order wrong: %+v", r2.Entries)
	}
}

// TestAdminServerTimelineLimitCap verifies that a request with limit > 500
// is capped at 500 (not reset to default 100). This tests the boundary case:
// limit=1000 with 600+ events must return exactly 500 entries.
func TestAdminServerTimelineLimitCap(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acc1"}}}

	// Generate 600 system events with distinct timestamps.
	evs := make([]store.ServerEvent, 600)
	for i := 0; i < 600; i++ {
		evs[i] = store.ServerEvent{
			Kind:      "state.running",
			Detail:    "test",
			CreatedAt: time.Unix(int64(i), 0),
		}
	}
	ff := &fakeForensics{evs: evs}
	svc := forensicsSvc(fc, &fakeMetrics{}, &fakeRouter{}, ff, nil)

	// Request limit=1000; should be capped at 500.
	r, err := svc.AdminServerTimeline(adminCtx(), &pb.AdminServerTimelineRequest{Id: "s1", Limit: 1000})
	if err != nil {
		t.Fatalf("AdminServerTimeline limit=1000: %v", err)
	}
	if len(r.Entries) != 500 {
		t.Errorf("entries = %d, want 500 (not 100 or 1000)", len(r.Entries))
	}
}

// TestAdminGetServerLogsNoOwnershipCheck verifies AdminGetServerLogs delegates
// to the router and returns canned lines for a server owned by a DIFFERENT
// account than the caller — no ownership gate for admins.
func TestAdminGetServerLogsNoOwnershipCheck(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "someone-else"}}}
	fr := &fakeRouter{logLines: []string{"[INFO] hello", "[INFO] world"}, logCursor: "cursor-1"}
	svc := forensicsSvc(fc, &fakeMetrics{}, fr, nil, nil)

	r, err := svc.AdminGetServerLogs(adminCtx(), &pb.AdminGetServerLogsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("AdminGetServerLogs: %v", err)
	}
	if len(r.Lines) != 2 || r.Lines[0] != "[INFO] hello" || r.Cursor != "cursor-1" {
		t.Errorf("logs = %+v", r)
	}
}

// TestAdminServerMetricsTickLiveFalse mirrors GetServerMetricsResourceFields:
// a fresh sample with TickLive=false must still report Live=false and zero
// tick fields (only resource fields carry through).
func TestAdminServerMetricsTickLiveFalse(t *testing.T) {
	t0 := time.Unix(100, 0)
	fm := &fakeMetrics{
		latest: serverstats.Sample{TickLive: false, TPS: 19.8, MSPT: 2.5, Players: 3, CPUPercent: 42, MemUsedMB: 1800, MemLimitMB: 4096, At: t0},
		ok:     true,
	}
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acc1"}}}
	svc := forensicsSvc(fc, fm, &fakeRouter{}, nil, nil)

	r, err := svc.AdminServerMetrics(adminCtx(), &pb.AdminServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("AdminServerMetrics: %v", err)
	}
	if r.Live {
		t.Error("Live must be false when TickLive is false")
	}
	if r.Tps != 0 || r.Mspt != 0 || r.Players != 0 {
		t.Errorf("tick fields must be zero: %+v", r)
	}
	if r.CpuPercent != 42 || r.MemUsedMb != 1800 || r.MemLimitMb != 4096 {
		t.Errorf("resource fields wrong: %+v", r)
	}
}

// Live follows TickLive alone — restored to its original behavior after an
// earlier pass in this same review gated it on TPSSource too (overloading a
// field every consumer reads as "tick data exists" with the narrower claim "a
// TPS reading exists", which isn't the same thing: TickLive can be true with
// no TPS reading yet — first poll after start/wake, or any other
// rateTracker.Observe ok=false case). Now that the wire carries tps_source
// directly, that is the consumer's way to tell a real zero from an absence —
// not Live. Mirrors TestGetServerMetricsLiveFollowsTickLiveNotTPSSource for
// AdminServerMetrics.
func TestAdminServerMetricsLiveFollowsTickLiveNotTPSSource(t *testing.T) {
	fm := &fakeMetrics{
		latest: serverstats.Sample{TickLive: true, TPS: 0, MSPT: 3.0, Players: 2, TPSSource: serverstats.TPSSourceUnspecified, At: time.Unix(100, 0)},
		ok:     true,
	}
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acc1"}}}
	svc := forensicsSvc(fc, fm, &fakeRouter{}, nil, nil)

	r, err := svc.AdminServerMetrics(adminCtx(), &pb.AdminServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("AdminServerMetrics: %v", err)
	}
	if !r.Live || r.Mspt != 3.0 || r.Players != 2 {
		t.Fatalf("Live must follow TickLive alone, and real MSPT/players must still land: %+v", r)
	}
	if r.TpsSource != pb.TPSSource_TPS_SOURCE_UNSPECIFIED {
		t.Fatalf("TpsSource = %v, want UNSPECIFIED", r.TpsSource)
	}
}

// Each Series point carries its OWN tps_source — mirrors
// TestGetServerMetricsSeriesCarriesTPSSource for the admin forensics endpoint.
func TestAdminServerMetricsSeriesCarriesTPSSource(t *testing.T) {
	fm := &fakeMetrics{
		latest: serverstats.Sample{TPS: 19.8, MSPT: 2.5, TickLive: true, TPSSource: serverstats.TPSSourceCore, At: time.Unix(1, 0)},
		ok:     true,
		series: []serverstats.Sample{
			{TPS: 19.8, MSPT: 2.5, TickLive: true, TPSSource: serverstats.TPSSourceCore, At: time.Unix(1, 0)},
			{MSPT: 3.0, TickLive: true, TPSSource: serverstats.TPSSourceUnspecified, At: time.Unix(2, 0)},
		},
	}
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acc1"}}}
	svc := forensicsSvc(fc, fm, &fakeRouter{}, nil, nil)

	r, err := svc.AdminServerMetrics(adminCtx(), &pb.AdminServerMetricsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("AdminServerMetrics: %v", err)
	}
	if len(r.Series) != 2 {
		t.Fatalf("Series len = %d, want 2", len(r.Series))
	}
	if r.Series[0].TpsSource != pb.TPSSource_TPS_SOURCE_CORE {
		t.Errorf("Series[0].TpsSource = %v, want CORE", r.Series[0].TpsSource)
	}
	if r.Series[1].TpsSource != pb.TPSSource_TPS_SOURCE_UNSPECIFIED {
		t.Errorf("Series[1].TpsSource = %v, want UNSPECIFIED", r.Series[1].TpsSource)
	}
}

// target_tps/mspt_p95/tick_status (honest-tick-metrics Task 4) must ride
// alongside tps/mspt/tps_source through BOTH admin forensics endpoints —
// AdminGetServer's latest sample and AdminServerMetrics' latest+series.
func TestAdminForensicsCarriesTickDetail(t *testing.T) {
	sample := serverstats.Sample{
		TPS: 17.55, MSPT: 54.3, MSPTp95: 59.6, TargetTPS: 20, TickStatus: "lagging",
		TickLive: true, TPSSource: serverstats.TPSSourceMeasured, At: time.Unix(100, 0),
	}
	fc := &fakeCache{m: map[string]store.Server{"a": {ID: "a", State: "running", AccountID: "acc1"}}}

	fmGet := &fakeMetrics{m: map[string]serverstats.Sample{"a": sample}}
	svcGet := forensicsSvc(fc, fmGet, &fakeRouter{}, nil, nil)
	g, err := svcGet.AdminGetServer(adminCtx(), &pb.AdminGetServerRequest{Id: "a"})
	if err != nil {
		t.Fatalf("AdminGetServer: %v", err)
	}
	if g.TargetTps != 20 || g.MsptP95 != 59.6 || g.TickStatus != "lagging" {
		t.Fatalf("AdminGetServer tick detail not carried: targetTps=%v msptP95=%v tickStatus=%q", g.TargetTps, g.MsptP95, g.TickStatus)
	}

	fmMetrics := &fakeMetrics{latest: sample, ok: true, series: []serverstats.Sample{sample}}
	svcMetrics := forensicsSvc(fc, fmMetrics, &fakeRouter{}, nil, nil)
	m, err := svcMetrics.AdminServerMetrics(adminCtx(), &pb.AdminServerMetricsRequest{Id: "a"})
	if err != nil {
		t.Fatalf("AdminServerMetrics: %v", err)
	}
	if m.TargetTps != 20 || m.MsptP95 != 59.6 || m.TickStatus != "lagging" {
		t.Fatalf("AdminServerMetrics latest tick detail not carried: targetTps=%v msptP95=%v tickStatus=%q", m.TargetTps, m.MsptP95, m.TickStatus)
	}
	if len(m.Series) != 1 || m.Series[0].TargetTps != 20 || m.Series[0].MsptP95 != 59.6 || m.Series[0].TickStatus != "lagging" {
		t.Fatalf("AdminServerMetrics series tick detail not carried: %+v", m.Series)
	}
}
