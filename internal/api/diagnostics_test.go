package api

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/diagnose"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeDiagnosticsStore satisfies DiagnosticsStore in memory — mirrors
// *store.Store's own contract (InsertDiagnostic/ListDiagnostics/
// LatestDiagnosticAt) without a real Postgres, the same convention as
// fakeBackupStore etc. elsewhere in this package.
//
// The three errInject fields let a test force one specific store method to
// fail (ruling R30's curated-text tests) without touching the other two —
// a real Postgres failure on one query says nothing about the others.
type fakeDiagnosticsStore struct {
	mu       sync.Mutex
	rows     map[string]store.Diagnostic
	inserted []store.Diagnostic // every InsertDiagnostic call, in order — lets a test assert "never called"

	listErr     error
	cooldownErr error
	insertErr   error
}

func (f *fakeDiagnosticsStore) InsertDiagnostic(_ context.Context, d store.Diagnostic) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.insertErr != nil {
		return f.insertErr
	}
	if f.rows == nil {
		f.rows = map[string]store.Diagnostic{}
	}
	f.rows[d.ID] = d
	f.inserted = append(f.inserted, d)
	return nil
}

func (f *fakeDiagnosticsStore) ListDiagnostics(_ context.Context, serverID string, limit int32) ([]store.Diagnostic, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []store.Diagnostic
	for _, d := range f.rows {
		if d.ServerID == serverID {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if int32(len(out)) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeDiagnosticsStore) LatestDiagnosticAt(_ context.Context, serverID string) (time.Time, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cooldownErr != nil {
		return time.Time{}, false, f.cooldownErr
	}
	var latest time.Time
	var found bool
	for _, d := range f.rows {
		if d.ServerID != serverID {
			continue
		}
		if !found || d.CreatedAt.After(latest) {
			latest, found = d.CreatedAt, true
		}
	}
	return latest, found, nil
}

// newDiagnosticsTestService builds a Service wired for the diagnostics RPCs:
// server "s1" lives on node "eu-3" (PAPER 1.21.11), owned by account "a1".
// fr/fds are returned so a test can inject a canned Router.Diagnose result
// (fr.diagnoseSnapshot/diagnoseErr) or pre-seed a row (fds.rows) without
// going through the RPC.
//
// R5 (task-9 brief): the brief's own pseudocode names a helper
// `ctxForAccount` that does not exist in this package — the actual idiom,
// used throughout ownership_test.go/admin_test.go, is `ownerCtx(acct)`. This
// helper only wires the Service+fixtures; ownerCtx builds the context.
func newDiagnosticsTestService(t *testing.T) (*Service, *fakeRouter, *fakeDiagnosticsStore) {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a1", State: "running", NodeID: "eu-3", Type: "PAPER"},
	}}
	fr := &fakeRouter{}
	fds := &fakeDiagnosticsStore{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	svc.SetDiagnosticsStore(fds)
	return svc, fr, fds
}

// newTestServiceWithDiagnostic is the brief's second fixture: a service with
// server "s1" (account "a1") and one pre-seeded diagnostic row, inserted
// directly into the fake store (bypassing RunServerDiagnostic) so
// ListServerDiagnostics is the only thing under test.
func newTestServiceWithDiagnostic(t *testing.T, d store.Diagnostic) *Service {
	t.Helper()
	svc, _, fds := newDiagnosticsTestService(t)
	if d.ID == "" {
		d.ID = newDiagnosticID()
	}
	if d.ServerID == "" {
		d.ServerID = "s1"
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now()
	}
	if err := fds.InsertDiagnostic(context.Background(), d); err != nil {
		t.Fatalf("seed diagnostic: %v", err)
	}
	return svc
}

// TestRunServerDiagnosticChecksOwnership: hard rule 7 — every new id
// operation is ownership-checked through the SAME s.ownServer helper, not a
// second copy (a second copy is how two RPCs' account-scoping drifts apart).
func TestRunServerDiagnosticChecksOwnership(t *testing.T) {
	svc, _, _ := newDiagnosticsTestService(t) // server s1 belongs to account a1
	ctx := ownerCtx("a2")
	if _, err := svc.RunServerDiagnostic(ctx, &pb.RunServerDiagnosticRequest{Id: "s1"}); err == nil {
		t.Fatal("a foreign account ran a diagnosis on someone else's server")
	} else if status.Code(err) != codes.NotFound {
		t.Fatalf("foreign account: got %v, want NotFound (existence masked)", err)
	}
}

// TestRunServerDiagnosticRateLimited: the limit lives in the API, not the
// panel. A disabled button is decoration; anyone can POST.
func TestRunServerDiagnosticRateLimited(t *testing.T) {
	svc, _, _ := newDiagnosticsTestService(t)
	ctx := ownerCtx("a1")
	if _, err := svc.RunServerDiagnostic(ctx, &pb.RunServerDiagnosticRequest{Id: "s1"}); err != nil {
		t.Fatalf("first call: %v", err)
	}
	_, err := svc.RunServerDiagnostic(ctx, &pb.RunServerDiagnosticRequest{Id: "s1"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("second immediate call: got %v, want ResourceExhausted", err)
	}
}

// TestListServerDiagnosticsKeepsAbsenceAbsent: absence must survive the last
// hop too. This is the end of the NULL chain that started in the migration.
func TestListServerDiagnosticsKeepsAbsenceAbsent(t *testing.T) {
	svc := newTestServiceWithDiagnostic(t, store.Diagnostic{
		ID: "d1", ServerID: "s1", NodeID: "eu-3", CoreType: "PAPER", MCVersion: "1.21.11",
		Kind: "auto", Depth: "counters", PlatformAbsent: "node did not answer",
	})
	out, err := svc.ListServerDiagnostics(ownerCtx("a1"), &pb.ListServerDiagnosticsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(out.Diagnostics) != 1 {
		t.Fatalf("got %d diagnostics, want 1", len(out.Diagnostics))
	}
	if out.Diagnostics[0].ThrottledPct != nil {
		t.Fatal("an unmeasured block reached the wire as a number")
	}
	if out.Diagnostics[0].PlatformAbsent == "" {
		t.Fatal("the reason was dropped — the panel would render a blank")
	}
}

// TestListServerDiagnosticsChecksOwnership: same class as
// TestRunServerDiagnosticChecksOwnership — a read endpoint leaks just as
// much as a write one if it skips s.ownServer.
func TestListServerDiagnosticsChecksOwnership(t *testing.T) {
	svc := newTestServiceWithDiagnostic(t, store.Diagnostic{
		ID: "d1", ServerID: "s1", NodeID: "eu-3", CoreType: "PAPER", MCVersion: "1.21.11",
		Kind: "auto", Depth: "counters", PlatformAbsent: "node did not answer",
	})
	if _, err := svc.ListServerDiagnostics(ownerCtx("a2"), &pb.ListServerDiagnosticsRequest{Id: "s1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign account: got %v, want NotFound", err)
	}
}

// TestRunServerDiagnosticRecordsNothingOnRouterError: Router.Diagnose's
// error means "unknown" (Task 8's own contract). No path may fall through to
// InsertDiagnostic with an empty Snapshot — that would read back as "we
// measured everything and it was all clean," the fabricated-zero shape hard
// rule 5 forbids.
func TestRunServerDiagnosticRecordsNothingOnRouterError(t *testing.T) {
	svc, fr, fds := newDiagnosticsTestService(t)
	fr.diagnoseErr = context.DeadlineExceeded
	if _, err := svc.RunServerDiagnostic(ownerCtx("a1"), &pb.RunServerDiagnosticRequest{Id: "s1"}); err == nil {
		t.Fatal("a Router.Diagnose failure was swallowed")
	}
	if len(fds.inserted) != 0 {
		t.Fatalf("InsertDiagnostic was called %d times on a router error, want 0", len(fds.inserted))
	}
}

// TestRunServerDiagnosticRouterErrorDoesNotLeakInternalAddress is lag-
// diagnostics Task 10b's ruling R30 regression test. Router.Diagnose routes
// through remoteNode.Diagnose (internal/cluster/remote.go) to a live gRPC
// call against the agent node — an unreachable node gives grpc-go's own
// dial error, which carries the cluster's internal address
// ("transport: Error while dialing: dial tcp 10.0.0.7:9443: connect:
// connection refused"). Before R30 this went straight into the RPC's
// status message via a "diagnose %q: %v" wrap, so the browser panel showed
// the internal cluster IP:port to the customer. The fix is the same
// curated-text idiom files.go's fileErr already uses: classify locally,
// answer with a fixed sentence, keep the raw error in the log only.
func TestRunServerDiagnosticRouterErrorDoesNotLeakInternalAddress(t *testing.T) {
	svc, fr, _ := newDiagnosticsTestService(t)
	const leak = "dial tcp 10.0.0.7:9443: connect: connection refused"
	fr.diagnoseErr = errors.New("rpc error: code = Unavailable desc = transport: Error while dialing: " + leak)

	_, err := svc.RunServerDiagnostic(ownerCtx("a1"), &pb.RunServerDiagnosticRequest{Id: "s1"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), leak) || strings.Contains(err.Error(), "10.0.0.7") {
		t.Fatalf("client-visible error leaked the internal cluster address: %v", err)
	}
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("code = %v, want Unavailable", status.Code(err))
	}
}

// TestRunServerDiagnosticUnavailableTextIsCauseNeutral is the Task 10b
// review's Important fix. Router.Diagnose does not fail ONLY by a node not
// responding: clientFor (internal/cluster/router.go) returns ErrUnknownNode
// when the server-to-node mapping itself is missing from the registry — not
// a silent node — and, for a server on the hub's OWN node, localNode.
// Diagnose (internal/cluster/node.go) can fail with "no diagnose prober
// wired" or a local probe error without ever dialing anywhere at all
// (cmd/controlplane/diagnoseprobe_test.go exercises exactly that path). The
// first cut of diagnosticsUnavailableText said "the node did not respond"
// unconditionally — true of only the dial-failure case the sibling leak
// test above uses, a fabricated cause for these other two. This test drives
// a non-dial error (the local "no prober wired" shape) through
// RunServerDiagnostic and asserts the curated text names no cause at all.
func TestRunServerDiagnosticUnavailableTextIsCauseNeutral(t *testing.T) {
	svc, fr, _ := newDiagnosticsTestService(t)
	fr.diagnoseErr = errors.New("cluster: local node has no diagnose prober wired")

	_, err := svc.RunServerDiagnostic(ownerCtx("a1"), &pb.RunServerDiagnosticRequest{Id: "s1"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("code = %v, want Unavailable", status.Code(err))
	}
	got := status.Convert(err).Message()
	if got != diagnosticsUnavailableText {
		t.Fatalf("message = %q, want %q", got, diagnosticsUnavailableText)
	}
	if strings.Contains(got, "did not respond") || strings.Contains(got, "node") {
		t.Fatalf("message asserts a cause (%q) this error never established — this shape never dialed a node at all", got)
	}
}

// TestListServerDiagnosticsStoreErrorIsCurated is ruling R30's other three
// paths: a raw store error (which could carry a DB connection string or
// query detail) must never reach the client either, even though it is a far
// less exotic leak than the cluster dial address above.
func TestListServerDiagnosticsStoreErrorIsCurated(t *testing.T) {
	svc, _, fds := newDiagnosticsTestService(t)
	const dbDetail = "pq: password authentication failed for user \"mchost\""
	fds.listErr = errors.New(dbDetail)

	_, err := svc.ListServerDiagnostics(ownerCtx("a1"), &pb.ListServerDiagnosticsRequest{Id: "s1"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), dbDetail) {
		t.Fatalf("client-visible error leaked the raw store error: %v", err)
	}
	if status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal", status.Code(err))
	}
	if status.Convert(err).Message() != diagnosticsListErrorText {
		t.Fatalf("message = %q, want %q", status.Convert(err).Message(), diagnosticsListErrorText)
	}
}

// TestRunServerDiagnosticCooldownCheckErrorIsCurated: same class, the
// LatestDiagnosticAt read.
func TestRunServerDiagnosticCooldownCheckErrorIsCurated(t *testing.T) {
	svc, _, fds := newDiagnosticsTestService(t)
	const dbDetail = "pq: password authentication failed for user \"mchost\""
	fds.cooldownErr = errors.New(dbDetail)

	_, err := svc.RunServerDiagnostic(ownerCtx("a1"), &pb.RunServerDiagnosticRequest{Id: "s1"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), dbDetail) {
		t.Fatalf("client-visible error leaked the raw store error: %v", err)
	}
	if status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal", status.Code(err))
	}
	if status.Convert(err).Message() != diagnosticsCooldownErrorText {
		t.Fatalf("message = %q, want %q", status.Convert(err).Message(), diagnosticsCooldownErrorText)
	}
}

// TestRunServerDiagnosticInsertErrorIsCurated: the diagnosis itself
// succeeded (Router.Diagnose answered) and only the save failed — the
// curated text says so, distinct from the other three, so the customer
// knows the measurement ran rather than assuming nothing happened.
func TestRunServerDiagnosticInsertErrorIsCurated(t *testing.T) {
	svc, _, fds := newDiagnosticsTestService(t)
	const dbDetail = "pq: password authentication failed for user \"mchost\""
	fds.insertErr = errors.New(dbDetail)

	_, err := svc.RunServerDiagnostic(ownerCtx("a1"), &pb.RunServerDiagnosticRequest{Id: "s1"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), dbDetail) {
		t.Fatalf("client-visible error leaked the raw store error: %v", err)
	}
	if status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal", status.Code(err))
	}
	if status.Convert(err).Message() != diagnosticsSaveErrorText {
		t.Fatalf("message = %q, want %q", status.Convert(err).Message(), diagnosticsSaveErrorText)
	}
}

// TestRunServerDiagnosticSerializesConcurrentCalls is review Important 1's
// regression test. A DB-only cooldown (LatestDiagnosticAt, checked before
// InsertDiagnostic lands) cannot close the race between two calls for the
// SAME server arriving close together: both would read "no recent
// diagnosis" before either write happens. This forces exactly that overlap
// — the first call is parked inside Router.Diagnose (after it has already
// passed the DB cooldown check) — and asserts the second call is rejected
// immediately rather than also reaching Diagnose/InsertDiagnostic.
func TestRunServerDiagnosticSerializesConcurrentCalls(t *testing.T) {
	svc, fr, fds := newDiagnosticsTestService(t)
	fr.diagnoseStarted = make(chan struct{})
	fr.diagnoseRelease = make(chan struct{})

	type result struct {
		out *pb.Diagnostic
		err error
	}
	firstDone := make(chan result, 1)
	go func() {
		out, err := svc.RunServerDiagnostic(ownerCtx("a1"), &pb.RunServerDiagnosticRequest{Id: "s1"})
		firstDone <- result{out, err}
	}()

	select {
	case <-fr.diagnoseStarted:
		// The first call is now blocked inside Router.Diagnose, past both
		// the DB cooldown check and the in-process guard — exactly the
		// window a DB-only check leaves open.
	case <-time.After(5 * time.Second):
		t.Fatal("first call never reached Router.Diagnose")
	}

	if _, err := svc.RunServerDiagnostic(ownerCtx("a1"), &pb.RunServerDiagnosticRequest{Id: "s1"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("concurrent call: got %v, want ResourceExhausted", err)
	}

	close(fr.diagnoseRelease)
	res := <-firstDone
	if res.err != nil {
		t.Fatalf("first call: %v", res.err)
	}

	if len(fds.inserted) != 1 {
		t.Fatalf("InsertDiagnostic called %d times, want exactly 1 — the race produced a double diagnosis", len(fds.inserted))
	}
}

// TestRunServerDiagnosticHappyPathPersistsAndReturns: the successful path —
// Router.Diagnose answers, the row lands in the store with the right
// server/kind/depth, and the RPC hands back the same measurement it just
// wrote (not a re-fetched, possibly-different copy).
func TestRunServerDiagnosticHappyPathPersistsAndReturns(t *testing.T) {
	svc, fr, fds := newDiagnosticsTestService(t)
	throttled := diagnose.NewMeasuredPlatform(diagnose.Block{MeasuredAt: time.Now()}, 60, 42, 3529, 0.42, true, 6.5, 100, 200, true)
	fr.diagnoseSnapshot = diagnose.Snapshot{NodeID: "eu-3", CoreType: "PAPER", MCVersion: "1.21.11", Platform: throttled}

	out, err := svc.RunServerDiagnostic(ownerCtx("a1"), &pb.RunServerDiagnosticRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if out.Kind != "manual" || out.Depth != "counters" {
		t.Fatalf("kind/depth = %q/%q, want manual/counters", out.Kind, out.Depth)
	}
	if out.ThrottledPct == nil {
		t.Fatal("a measured throttled_pct came back absent")
	}
	if len(fds.inserted) != 1 {
		t.Fatalf("InsertDiagnostic called %d times, want 1", len(fds.inserted))
	}
	if fds.inserted[0].ServerID != "s1" {
		t.Fatalf("inserted row server_id = %q, want s1", fds.inserted[0].ServerID)
	}
}

// TestSnapshotToStoreKeepsUnmeasuredNil is R4's dedicated converter test:
// snapshotToStore is the one place that asserts "ok=false → nil pointer" for
// every field, and it must hold for a snapshot whose blocks failed outright.
func TestSnapshotToStoreKeepsUnmeasuredNil(t *testing.T) {
	snap := diagnose.Snapshot{
		NodeID: "eu-3", CoreType: "PAPER", MCVersion: "1.21.11",
		Platform: diagnose.Platform{Block: diagnose.Block{Absent: "node did not answer"}},
		Content:  diagnose.Content{Block: diagnose.Block{Absent: "no level-name known — refusing to guess a world"}},
	}
	d := SnapshotToStore(snap, "manual", "counters")

	if d.ThrottledPct != nil || d.GCWallPct != nil || d.HeapUsedBytes != nil || d.HeapMaxBytes != nil {
		t.Fatal("an absent platform block produced a measured pointer")
	}
	if d.PlatformAbsent != "node did not answer" {
		t.Fatalf("platform_absent = %q", d.PlatformAbsent)
	}
	if d.TickingEntities != nil {
		t.Fatal("an absent content block produced a ticking-entities number")
	}
	if d.WindowSeconds != nil {
		t.Fatal("an absent platform block produced a measured window")
	}
	if d.ContentAbsent != "no level-name known — refusing to guess a world" {
		t.Fatalf("content_absent = %q", d.ContentAbsent)
	}
	if d.ContentDetail != nil {
		t.Fatal("an absent content block produced non-nil detail bytes")
	}
	if d.NodeID != "eu-3" || d.CoreType != "PAPER" || d.MCVersion != "1.21.11" {
		t.Fatalf("identity fields not carried through: %+v", d)
	}
}

// TestSnapshotToStoreKeepsMeasuredZero is the honesty invariant's other
// half: a genuinely-zero measured reading (0 throttled periods out of many,
// 0 GC wall time) must survive as a pointer TO zero, never collapse to the
// same nil an unmeasured reading produces — those are opposite claims about
// the platform.
func TestSnapshotToStoreKeepsMeasuredZero(t *testing.T) {
	platform := diagnose.NewMeasuredPlatform(diagnose.Block{MeasuredAt: time.Now()}, 60, 0, 3529, 0, true, 6.5, 100, 200, true)
	snap := diagnose.Snapshot{Platform: platform}
	d := SnapshotToStore(snap, "auto", "counters")

	if d.ThrottledPct == nil || *d.ThrottledPct != 0 {
		t.Fatalf("throttled_pct = %v, want a pointer to 0", d.ThrottledPct)
	}
	if d.GCWallPct == nil || *d.GCWallPct != 0 {
		t.Fatalf("gc_wall_pct = %v, want a pointer to 0", d.GCWallPct)
	}
	if d.HeapUsedBytes == nil || *d.HeapUsedBytes != 100 {
		t.Fatalf("heap_used_bytes = %v, want 100", d.HeapUsedBytes)
	}
	if d.HeapMaxBytes == nil || *d.HeapMaxBytes != 200 {
		t.Fatalf("heap_max_bytes = %v, want 200", d.HeapMaxBytes)
	}
}

// TestSnapshotToStoreCarriesWindowSeconds: WindowSeconds must survive even
// though it has no dedicated ok-gate accessor like ThrottledPct/GCWallPct —
// the gate is Platform.Measured() itself (see SnapshotToStore's comment).
// gcOk is deliberately false here (a block that measured throttling but
// failed its GC read) to prove the window is NOT tied to any one of the
// narrower ok-gates.
func TestSnapshotToStoreCarriesWindowSeconds(t *testing.T) {
	platform := diagnose.NewMeasuredPlatform(diagnose.Block{MeasuredAt: time.Now()}, 5.043, 42, 3529, 0, false, 6.5, 100, 200, true)
	snap := diagnose.Snapshot{Platform: platform}
	d := SnapshotToStore(snap, "auto", "counters")

	if d.WindowSeconds == nil {
		t.Fatal("a measured platform block produced an absent window")
	}
	if *d.WindowSeconds != 5.043 {
		t.Fatalf("window_seconds = %v, want 5.043", *d.WindowSeconds)
	}
}

// TestDiagnosticRoundTripCarriesWindowSeconds: the value from diagnose.
// Platform must reach the public pb.Diagnostic through both hops
// (SnapshotToStore -> storeDiagnosticToPB) as the real measured number, not
// a zero — this is the sequential round-trip the wiring in this task exists
// to prove.
func TestDiagnosticRoundTripCarriesWindowSeconds(t *testing.T) {
	platform := diagnose.NewMeasuredPlatform(diagnose.Block{MeasuredAt: time.Now()}, 5.043, 42, 3529, 0.42, true, 6.5, 100, 200, true)
	snap := diagnose.Snapshot{Platform: platform}
	d := SnapshotToStore(snap, "auto", "counters")
	pbOut := storeDiagnosticToPB(d)

	if pbOut.WindowSeconds == nil {
		t.Fatal("window_seconds did not reach the public wire")
	}
	if *pbOut.WindowSeconds != 5.043 {
		t.Fatalf("window_seconds on the wire = %v, want 5.043", *pbOut.WindowSeconds)
	}

	// The other half: an absent platform block must stay absent all the way
	// through, never surface as a fabricated 0 on the public wire.
	absentSnap := diagnose.Snapshot{
		Platform: diagnose.Platform{Block: diagnose.Block{Absent: "node did not answer"}},
	}
	absentD := SnapshotToStore(absentSnap, "auto", "counters")
	absentPB := storeDiagnosticToPB(absentD)
	if absentPB.WindowSeconds != nil {
		t.Fatalf("window_seconds = %v, want nil for an absent platform block", *absentPB.WindowSeconds)
	}
}

// TestSnapshotToStoreTickingEntitiesGatedByTopEntities: diagnose.Content's
// own contract (content.go) is that ticking_entities is meaningful ONLY
// alongside a non-empty top_entities — a content block that measured mob
// caps but whose entity census failed must leave ticking_entities nil, even
// though the block overall is NOT absent.
func TestSnapshotToStoreTickingEntitiesGatedByTopEntities(t *testing.T) {
	snap := diagnose.Snapshot{
		Content: diagnose.Content{
			Block:           diagnose.Block{MeasuredAt: time.Now()},
			TickingEntities: 2871, // set, but TopEntities below is deliberately empty
			MobCaps:         []diagnose.MobCap{{Category: "creature", Current: 1416, Cap: 205}},
		},
	}
	d := SnapshotToStore(snap, "auto", "counters")
	if d.TickingEntities != nil {
		t.Fatalf("ticking_entities = %v, want nil (top_entities is empty)", d.TickingEntities)
	}
	if d.ContentDetail == nil {
		t.Fatal("mob_caps was measured but content_detail is nil")
	}
}

// TestDiagnosticRoundTripKeepsMobCapsAndTopEntities: content detail (jsonb)
// must carry mob caps and top entities through snapshotToStore ->
// storeDiagnosticToPB unchanged — this is the pair Task 11's panel renders.
func TestDiagnosticRoundTripKeepsMobCapsAndTopEntities(t *testing.T) {
	snap := diagnose.Snapshot{
		Content: diagnose.Content{
			Block:           diagnose.Block{MeasuredAt: time.Now()},
			TickingEntities: 2871,
			MobCaps:         []diagnose.MobCap{{Category: "creature", Current: 1416, Cap: 205}},
			TopEntities:     []diagnose.EntityCount{{Type: "minecraft:cow", Count: 900}},
		},
	}
	d := SnapshotToStore(snap, "auto", "counters")
	pbOut := storeDiagnosticToPB(d)

	if len(pbOut.MobCaps) != 1 || pbOut.MobCaps[0].Category != "creature" || pbOut.MobCaps[0].Current != 1416 || pbOut.MobCaps[0].Cap != 205 {
		t.Fatalf("mob_caps round trip: %+v", pbOut.MobCaps)
	}
	if len(pbOut.TopEntities) != 1 || pbOut.TopEntities[0].Type != "minecraft:cow" || pbOut.TopEntities[0].Count != 900 {
		t.Fatalf("top_entities round trip: %+v", pbOut.TopEntities)
	}
	if pbOut.TickingEntities == nil || *pbOut.TickingEntities != 2871 {
		t.Fatalf("ticking_entities round trip: %v", pbOut.TickingEntities)
	}
}
