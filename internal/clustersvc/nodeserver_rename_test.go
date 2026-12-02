package clustersvc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

func TestNodeServerRenameServer(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "maple", Container: "mc_maple", Addr: "127.0.0.1:25707"})
	as.SetAddr("maple", "127.0.0.1:25707")
	srv := clustersvc.NewNodeServer(ctrl, prov, as)

	if _, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "maple", NewId: "quince"}); err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	if len(prov.renameCalled) != 1 || prov.renameCalled[0] != "maple->quince" {
		t.Fatalf("provisioner renames = %v", prov.renameCalled)
	}
	// Locks: both ids, always in the same (sorted) order, so a concurrent
	// reverse rename cannot deadlock against this one.
	if len(ctrl.locked) != 2 || ctrl.locked[0] != "maple" || ctrl.locked[1] != "quince" {
		t.Fatalf("locks taken = %v, want [maple quince]", ctrl.locked)
	}
	if rec, ok := as.Get("quince"); !ok || rec.Addr != "127.0.0.1:25707" {
		t.Fatalf("agent entry after rename = %+v ok=%v", rec, ok)
	}

	// I4 (fix round 1): "maple" < "quince" already, so the call above
	// alone cannot tell "always sorted" apart from "just old-then-new" — the
	// test would still pass with the sort deleted entirely. This second call
	// reverses the direction (old="quince" > new="maple") and must STILL
	// take the locks in the SAME [maple, quince] order, which only a real
	// sort produces.
	if _, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "quince", NewId: "maple"}); err != nil {
		t.Fatalf("reverse RenameServer: %v", err)
	}
	if len(ctrl.locked) != 4 || ctrl.locked[2] != "maple" || ctrl.locked[3] != "quince" {
		t.Fatalf("locks taken on the reversed call = %v, want [... maple quince]", ctrl.locked)
	}
}

// Note: these agent-level tests assert status.Code only, not errors.Is on the
// returned error — status.Errorf builds its message with fmt.Sprintf, not
// fmt.Errorf, so the *grpc/status.Status it returns does NOT preserve a Go
// %w chain back to the original sentinel. That's expected and fine: nothing
// in production calls errors.Is directly on an agent handler's return value
// — it always crosses the wire as a status first. The errors.Is contract
// I2 requires is remapped back into existence on the CONTROL side
// (remoteNode.RenameServer, from the received status's code), tested in
// internal/cluster/rename_test.go.

func TestNodeServerRenameServerMapsRunningToFailedPrecondition(t *testing.T) {
	prov := &fakeProvisioner{renameErr: lifecycle.ErrRenameRunning}
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, clustersvc.NewAgentStore())
	_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
}

// I2 (fix round 1): distinct gRPC codes per sentinel, not one shared
// FailedPrecondition bucket.
func TestNodeServerRenameServerMapsConflictToAlreadyExists(t *testing.T) {
	prov := &fakeProvisioner{renameErr: lifecycle.ErrRenameConflict}
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, clustersvc.NewAgentStore())
	_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("code = %v, want AlreadyExists", status.Code(err))
	}
}

// I2 (fix round 1): distinct gRPC codes per sentinel.
func TestNodeServerRenameServerMapsStagingToAborted(t *testing.T) {
	prov := &fakeProvisioner{renameErr: lifecycle.ErrRenameStaging}
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, clustersvc.NewAgentStore())
	_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
	if status.Code(err) != codes.Aborted {
		t.Fatalf("code = %v, want Aborted", status.Code(err))
	}
}

// Controller ruling 1 (task-13, binding addendum): lifecycle.ErrRenameNotFound
// — neither id has a container or data dir on this node — must map to
// codes.NotFound, not fall through to Internal.
func TestNodeServerRenameServerMapsNotFoundToNotFound(t *testing.T) {
	prov := &fakeProvisioner{renameErr: lifecycle.ErrRenameNotFound}
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, clustersvc.NewAgentStore())
	_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", status.Code(err))
	}
}

// Controller ruling 2 (task-13, binding addendum): when the provisioner's
// rename succeeds but AgentStore.Rekey reports it could not move the entry
// (e.g. both ids already have live entries), the handler must return
// codes.Internal rather than a silent success without a tombstone — so the
// orchestrator reverses the on-disk rename it just made. Fix round 1 (I1)
// adds: the handler must ALSO attempt a best-effort rollback (prov.Rename
// reversed) before returning, recorded as a second provisioner call.
func TestNodeServerRenameServerRekeyFailureRollsBackAndIsInternal(t *testing.T) {
	prov := &fakeProvisioner{}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "a", Container: "mc_a"})
	as.Put(store.Server{ID: "b", Container: "mc_b"})
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, as)

	_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("code = %v, want Internal", status.Code(err))
	}
	// The provisioner rename itself must still have been attempted, AND a
	// rollback call (b->a) must follow it: Rekey false → rollback (I1).
	if len(prov.renameCalled) != 2 || prov.renameCalled[0] != "a->b" || prov.renameCalled[1] != "b->a" {
		t.Fatalf("provisioner calls = %v, want [a->b b->a] (forward, then rollback)", prov.renameCalled)
	}
}

// I1 (fix round 1): a provisioner failure on the forward call must trigger a
// best-effort rollback (the reverse call) INSIDE the same locked closure —
// both calls recorded, both server locks taken exactly once each, in sorted
// order — and the ORIGINAL error's gRPC code must still surface.
func TestNodeServerRenameServerRollsBackOnForwardFailure(t *testing.T) {
	ctrl := &fakeController{}
	prov := &fakeProvisioner{renameErr: lifecycle.ErrRenameConflict}
	srv := clustersvc.NewNodeServer(ctrl, prov, clustersvc.NewAgentStore())

	_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "maple", NewId: "quince"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("code = %v, want AlreadyExists (the ORIGINAL forward error, not swallowed by the rollback)", status.Code(err))
	}
	if len(prov.renameCalled) != 2 || prov.renameCalled[0] != "maple->quince" || prov.renameCalled[1] != "quince->maple" {
		t.Fatalf("provisioner calls = %v, want [maple->quince quince->maple]", prov.renameCalled)
	}
	// Both under the locks: taken once each, sorted order — no SEPARATE
	// WithServerLock round for the rollback.
	if len(ctrl.locked) != 2 || ctrl.locked[0] != "maple" || ctrl.locked[1] != "quince" {
		t.Fatalf("locks taken = %v, want [maple quince] taken once", ctrl.locked)
	}
}

// I1 (fix round 1): when the rollback ITSELF also fails, the original error
// must still surface (with the rollback failure noted), never masked by a
// generic Internal from the rollback attempt.
func TestNodeServerRenameServerRollbackFailureStillReportsOriginalError(t *testing.T) {
	prov := &fakeProvisioner{renameErr: lifecycle.ErrRenameConflict, renameRollbackErr: errors.New("dockerd wedged")}
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, clustersvc.NewAgentStore())

	_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("code = %v, want AlreadyExists (original error survives a failed rollback)", status.Code(err))
	}
	if len(prov.renameCalled) != 2 {
		t.Fatalf("provisioner calls = %v, want 2 (forward + failed rollback attempt)", prov.renameCalled)
	}
}

// I1 (fix round 1): once both locks are held, a caller whose context is
// already done must never reach the provisioner — sync.Mutex is not FIFO, so
// mutating for a gone caller could race a legitimate reverse waiting on the
// same lock.
func TestNodeServerRenameServerRefusesOnCancelledContextAfterLocking(t *testing.T) {
	prov := &fakeProvisioner{}
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, clustersvc.NewAgentStore())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := srv.RenameServer(ctx, &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
	if status.Code(err) != codes.Canceled {
		t.Fatalf("code = %v, want Canceled", status.Code(err))
	}
	if len(prov.renameCalled) != 0 {
		t.Fatalf("provisioner must not be called for an already-cancelled caller: %v", prov.renameCalled)
	}
}

// M1 (fix round 1): old_id/new_id must pass the same single-path-component
// rule the provisioner applies — checked in the handler so a malformed id
// never crosses into the provisioner at all.
func TestNodeServerRenameServerValidatesIDs(t *testing.T) {
	cases := []struct{ name, old, new string }{
		{"empty old", "", "b"},
		{"empty new", "a", ""},
		{"equal", "a", "a"},
		{"old path traversal", "../x", "b"},
		{"new path traversal", "a", "../x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prov := &fakeProvisioner{}
			srv := clustersvc.NewNodeServer(&fakeController{}, prov, clustersvc.NewAgentStore())
			_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: c.old, NewId: c.new})
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
			}
			if len(prov.renameCalled) != 0 {
				t.Fatalf("provisioner must not be called for an invalid id: %v", prov.renameCalled)
			}
		})
	}
}

// timeoutThenRollbackProv embeds fakeProvisioner for the methods it doesn't
// need to override and overrides Rename: the FIRST call (the forward
// attempt) blocks until ITS OWN ctx is Done and returns ctx.Err() —
// simulating a forward call that fails BECAUSE the per-step budget ran out
// (a wedged/slow dockerd, exactly the case renameNodeTimeout exists for).
// The SECOND call (the rollback) records whether ITS OWN ctx was already
// done AT ENTRY — fix round 2, N1's regression: reusing the forward call's
// already-exhausted opCtx for the rollback (round 1's original approach)
// would make this true; a correctly fresh rollback budget makes it false.
type timeoutThenRollbackProv struct {
	fakeProvisioner
	rollbackObserved      bool
	rollbackCtxErrAtEntry error
}

func (f *timeoutThenRollbackProv) Rename(ctx context.Context, oldID, newID string) error {
	f.renameCalled = append(f.renameCalled, oldID+"->"+newID)
	if len(f.renameCalled) == 1 {
		<-ctx.Done()
		return ctx.Err()
	}
	f.rollbackObserved = true
	f.rollbackCtxErrAtEntry = ctx.Err()
	return nil
}

// N1 (fix round 2): the rollback must get its OWN fresh time budget, not
// reuse the forward call's (opCtx) — which the forward call may have JUST
// exhausted. Shrinks the per-step budget via WithRenameNodeTimeout so the
// test runs fast instead of waiting on the real 2-minute production default.
func TestNodeServerRenameServerRollbackGetsFreshBudgetAfterForwardTimesOut(t *testing.T) {
	prov := &timeoutThenRollbackProv{}
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, clustersvc.NewAgentStore(),
		clustersvc.WithRenameNodeTimeout(50*time.Millisecond))

	_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
	if err == nil {
		t.Fatal("expected an error: the forward call's budget ran out")
	}
	if !prov.rollbackObserved {
		t.Fatal("rollback was never attempted after the forward call's budget ran out")
	}
	if prov.rollbackCtxErrAtEntry != nil {
		t.Fatalf("rollback's ctx was already done at entry (%v) — it reused the forward call's exhausted budget instead of getting a fresh one", prov.rollbackCtxErrAtEntry)
	}
	if len(prov.renameCalled) != 2 || prov.renameCalled[0] != "a->b" || prov.renameCalled[1] != "b->a" {
		t.Fatalf("provisioner calls = %v, want [a->b b->a] (forward, then rollback)", prov.renameCalled)
	}
}

// ctxCancelingController embeds fakeController and overrides WithServerLock:
// the call for the SECOND (inner) lock cancels the test's own cancel func
// before running fn — simulating a caller ctx that expires WHILE THIS CALL
// IS WAITING for the second lock, not before either lock was ever requested.
// Pins fix round 1 I1 / fix round 2 N5's exact claim: the ctx check inside
// the closure runs strictly AFTER both locks are already held, never before.
type ctxCancelingController struct {
	fakeController
	cancel func()
}

func (f *ctxCancelingController) WithServerLock(id string, fn func() error) error {
	f.locked = append(f.locked, id)
	if len(f.locked) == 2 {
		f.cancel()
	}
	return fn()
}

// N5 (fix round 2): pins "the ctx check happens AFTER the locks", not just
// "a pre-cancelled caller is refused" (TestNodeServerRenameServerRefusesOnCancelledContextAfterLocking
// above cancels ctx BEFORE the call even starts, which can't tell the two
// apart). Here the ctx is cancelled precisely while the SECOND WithServerLock
// call is in flight — both locks must still show as taken.
func TestNodeServerRenameServerCtxCancelledWhileWaitingForSecondLockRefusesAfterBothLocksHeld(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctrl := &ctxCancelingController{cancel: cancel}
	prov := &fakeProvisioner{}
	srv := clustersvc.NewNodeServer(ctrl, prov, clustersvc.NewAgentStore())

	_, err := srv.RenameServer(ctx, &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
	if status.Code(err) != codes.Canceled {
		t.Fatalf("code = %v, want Canceled", status.Code(err))
	}
	if len(prov.renameCalled) != 0 {
		t.Fatalf("provisioner must not be called when ctx was cancelled while waiting for the locks: %v", prov.renameCalled)
	}
	if len(ctrl.locked) != 2 {
		t.Fatalf("locked = %v, want exactly 2 — both locks must be taken BEFORE the ctx check runs", ctrl.locked)
	}
}

// --- Task 16 fix C1: the agent-side freeze -----------------------------------

// countingReprov records the reconciler's Reprovision calls.
type countingReprov struct{ calls []string }

func (r *countingReprov) Reprovision(_ context.Context, id string) error {
	r.calls = append(r.calls, id)
	return nil
}

type readyProbe struct{}

func (readyProbe) Ready(context.Context, string, bool) bool { return true }

// agentReconciler is the agent's lifecycle controller wired the way
// cmd/controlplane/agent.go wires it: Moving is the AgentStore's freeze.
func agentReconciler(as *clustersvc.AgentStore) interface {
	ReconcileAll(ctx context.Context, servers []lifecycle.ServerRecord, reprov lifecycle.Reprovisioner)
} {
	return lifecycle.NewController(as, lifecycle.NewFakeEngine(), readyProbe{}, lifecycle.ControllerConfig{
		StartTimeout: time.Second, PollInterval: time.Millisecond, CpusPerServer: 1,
		Moving: as.RenameFrozen,
	})
}

// frozenAfterFailedRollback runs a rename whose forward step failed part-way
// (a generic error: something may have moved) and whose in-handler rollback
// was refused too — the node is in a state nobody confirmed.
func frozenAfterFailedRollback(t *testing.T) (*clustersvc.NodeServer, *fakeProvisioner, *clustersvc.AgentStore) {
	t.Helper()
	prov := &fakeProvisioner{renameErr: errors.New("rename data dir: permission denied"), renameRollbackErr: errors.New("dockerd wedged")}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "maple", Container: "mc_maple"})
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, as)
	if _, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "maple", NewId: "quince"}); err == nil {
		t.Fatal("want the forward failure")
	}
	if !as.RenameFrozen("maple") || !as.RenameFrozen("quince") {
		t.Fatalf("frozen: maple=%v quince=%v — a rollback that did not come back clean must freeze both ids",
			as.RenameFrozen("maple"), as.RenameFrozen("quince"))
	}
	return srv, prov, as
}

// The freeze is what the agent's reconciler consults (ctlCfg.Moving): the
// entry still says maple while mc_maple may already be mc_quince, and
// ContainerMissing → Reprovision would boot maple into an empty world.
func TestAgentRenameFreezeStopsTheReconciler(t *testing.T) {
	_, _, as := frozenAfterFailedRollback(t)
	rp := &countingReprov{}
	agentReconciler(as).ReconcileAll(context.Background(), as.List(), rp) // mc_maple missing in the fake engine
	if len(rp.calls) != 0 {
		t.Fatalf("reprovision calls = %v — a frozen id must not be reconciled", rp.calls)
	}

	// The same wiring reconciles it once nothing is frozen.
	as.Remove("quince")
	as.Remove("maple")
	as.Put(store.Server{ID: "maple", Container: "mc_maple"})
	agentReconciler(as).ReconcileAll(context.Background(), as.List(), rp)
	if len(rp.calls) != 1 || rp.calls[0] != "maple" {
		t.Fatalf("reprovision calls = %v — an unfrozen missing container must still be reprovisioned", rp.calls)
	}
}

// A later rename of the same pair that ends clean — here the orchestrator's
// reverse, new -> old — proves the node's state and unfreezes both ids.
func TestAgentRenameFreezeLiftsOnACleanRetry(t *testing.T) {
	for _, dir := range []struct{ name, old, new string }{
		{"forward again", "maple", "quince"},
		{"the reverse", "quince", "maple"},
	} {
		t.Run(dir.name, func(t *testing.T) {
			srv, prov, as := frozenAfterFailedRollback(t)
			prov.renameRollbackErr = nil // every later provisioner call succeeds
			if _, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: dir.old, NewId: dir.new}); err != nil {
				t.Fatalf("clean retry: %v", err)
			}
			if as.RenameFrozen("maple") || as.RenameFrozen("quince") {
				t.Fatalf("frozen after a clean retry: maple=%v quince=%v", as.RenameFrozen("maple"), as.RenameFrozen("quince"))
			}
		})
	}
}

// REMOVE of EITHER id lifts both ids of the pair it was frozen with (Task
// 16b item 6): the control plane only sends it once it has settled the pair
// (committed and re-keyed, or deleted the server), and a partner left frozen
// would keep a future server of that name from ever waking on this node.
func TestAgentRenameFreezeLiftsThePairOnRemoveOfEitherID(t *testing.T) {
	for _, id := range []string{"maple", "quince"} {
		t.Run("REMOVE("+id+")", func(t *testing.T) {
			_, _, as := frozenAfterFailedRollback(t)
			as.Remove(id)
			if as.RenameFrozen("maple") || as.RenameFrozen("quince") {
				t.Fatalf("after REMOVE(%s): maple=%v quince=%v, want the whole pair lifted", id, as.RenameFrozen("maple"), as.RenameFrozen("quince"))
			}
		})
	}
}

// A clean rename of either id — not only of the frozen pair itself — lifts
// both ids of the pair that id was frozen with: here maple -> waffle lifts
// quince too, which a per-id freeze would have left frozen for good.
func TestAgentRenameFreezeLiftsThePairOnACleanRenameOfEitherID(t *testing.T) {
	srv, prov, as := frozenAfterFailedRollback(t)
	prov.renameRollbackErr = nil
	if _, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "maple", NewId: "waffle"}); err != nil {
		t.Fatalf("clean rename maple -> waffle: %v", err)
	}
	if as.RenameFrozen("maple") || as.RenameFrozen("quince") || as.RenameFrozen("waffle") {
		t.Fatalf("frozen: maple=%v quince=%v waffle=%v, want none", as.RenameFrozen("maple"), as.RenameFrozen("quince"), as.RenameFrozen("waffle"))
	}
}

// Lifting one pair leaves every other pair frozen.
func TestAgentRenameFreezeLiftsOnlyThatPair(t *testing.T) {
	var f clustersvc.RenameFreeze
	f.Freeze("a", "b")
	f.Freeze("c", "d")
	f.Freeze("b", "e") // b is in two pairs
	f.Lift("a")
	if f.Frozen("a") || !f.Frozen("b") || !f.Frozen("e") {
		t.Fatalf("after Lift(a): a=%v b=%v e=%v — b stays frozen by its pair with e", f.Frozen("a"), f.Frozen("b"), f.Frozen("e"))
	}
	if !f.Frozen("c") || !f.Frozen("d") {
		t.Fatal("Lift(a) lifted an unrelated pair")
	}
	f.Lift("e")
	if f.Frozen("b") || f.Frozen("e") {
		t.Fatalf("after Lift(e): b=%v e=%v, want both lifted", f.Frozen("b"), f.Frozen("e"))
	}
}

// A refusal the provisioner only raises before touching anything (running,
// staging, nothing on the node, and — Task 16b item 6 — a conflict found by
// the pre-checks) leaves the node as it was even when the symmetric rollback
// refuses the same way — no freeze.
func TestAgentRenameFreezeNotSetForAnUntouchedRefusal(t *testing.T) {
	for _, sentinel := range []error{lifecycle.ErrRenameRunning, lifecycle.ErrRenameStaging, lifecycle.ErrRenameNotFound, lifecycle.ErrRenameConflict} {
		prov := &fakeProvisioner{renameErr: sentinel, renameRollbackErr: sentinel}
		as := clustersvc.NewAgentStore()
		srv := clustersvc.NewNodeServer(&fakeController{}, prov, as)
		_, _ = srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "maple", NewId: "quince"})
		if as.RenameFrozen("maple") || as.RenameFrozen("quince") {
			t.Fatalf("%v: froze an untouched refusal", sentinel)
		}
	}
}

// A Rekey refusal comes after the provisioner moved everything: a failed
// rollback there leaves the files under the new name — freeze.
func TestAgentRenameFreezeAfterRekeyFailureAndFailedRollback(t *testing.T) {
	prov := &fakeProvisioner{renameRollbackErr: errors.New("dockerd wedged")}
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "a", Container: "mc_a"})
	as.Put(store.Server{ID: "b", Container: "mc_b"}) // Rekey refuses: both live
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, as)
	if _, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"}); err == nil {
		t.Fatal("want the Rekey failure")
	}
	if !as.RenameFrozen("a") || !as.RenameFrozen("b") {
		t.Fatalf("frozen: a=%v b=%v, want both", as.RenameFrozen("a"), as.RenameFrozen("b"))
	}
}

// A conflict raised AFTER a mutation (moveDir, once the container was
// renamed) may have split the pair: when the rollback refuses too, both ids
// freeze, and the control hears its own code.
func TestAgentRenameFreezeSetForAMidwayConflict(t *testing.T) {
	prov := &fakeProvisioner{renameErr: lifecycle.ErrRenameConflictMidway, renameRollbackErr: lifecycle.ErrRenameConflict}
	as := clustersvc.NewAgentStore()
	srv := clustersvc.NewNodeServer(&fakeController{}, prov, as)
	_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "maple", NewId: "quince"})
	if status.Code(err) != codes.DataLoss {
		t.Fatalf("code = %v, want DataLoss (the midway conflict's own code)", status.Code(err))
	}
	if !as.RenameFrozen("maple") || !as.RenameFrozen("quince") {
		t.Fatalf("frozen: maple=%v quince=%v, want both", as.RenameFrozen("maple"), as.RenameFrozen("quince"))
	}
}

// The pre-check conflict keeps AlreadyExists; the midway one never shares it.
func TestNodeServerRenameServerMapsTheTwoConflictsApart(t *testing.T) {
	for sentinel, want := range map[error]codes.Code{
		lifecycle.ErrRenameConflict:       codes.AlreadyExists,
		lifecycle.ErrRenameConflictMidway: codes.DataLoss,
	} {
		srv := clustersvc.NewNodeServer(&fakeController{}, &fakeProvisioner{renameErr: sentinel}, clustersvc.NewAgentStore())
		_, err := srv.RenameServer(context.Background(), &clusterv1.RenameServerRequest{OldId: "a", NewId: "b"})
		if status.Code(err) != want {
			t.Fatalf("%v: code = %v, want %v", sentinel, status.Code(err), want)
		}
	}
}
