package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/registry"
	"mchost/internal/servermove"
	"mchost/internal/store"
)

// newControlNodeRouter wires the REAL production stack for a control-node
// source: a real backup.Manager over a real filesystem, whose metadata store
// never has a row for anything (recordingBackupStore.GetBackup always returns
// ErrNotFound — central Postgres's exact shape for an id nobody inserted),
// behind the real clusterBackupManager adapter, the real cluster localNode,
// and the real cluster.Router.
//
// This is the setup the 2026-07-30 production 500 happened on: server a11 on
// na-1, which IS the control node. Every servermove test to date bound a fake
// to Deps.DownloadBackup, so the real backup manager was never once exercised
// on this shape end to end.
func newControlNodeRouter(t *testing.T) *cluster.Router {
	t.Helper()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "world", "level.dat"), []byte("live-world-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	bm := backup.New(dataRoot, backupRoot, &recordingBackupStore{}, 5)
	ln := cluster.NewLocalNode(nil, nil, nil, clusterBackupManager{bm: bm}, nil, nil, nil, t.TempDir())
	return cluster.NewRouter(
		func(string) (string, bool) { return "na-1", true },
		func(id string) (store.Server, bool) { return store.Server{ID: id, NodeID: "na-1"}, true },
		map[string]cluster.NodeClient{"na-1": ln},
	)
}

// TestMoverDepsDownloadSnapshotWorksOnAControlNodeSource is the end-to-end
// guard for the bug that shipped in v2026.07.30-4: servermove.Deps.
// DownloadSnapshot must resolve the transfer snapshot WITHOUT a metadata row,
// because Deps.CreateBackup (Router.CreateTransferSnapshot ->
// backup.Manager.CreateFile) deliberately never writes one.
//
// It calls the production Deps built by newMoverDeps — not a hand-rolled copy
// of it — so rebinding DownloadSnapshot to the store-dependent
// Router.DownloadBackup fails HERE with "backup not found" instead of in
// production with an HTTP 500 on the first real migration.
func TestMoverDepsDownloadSnapshotWorksOnAControlNodeSource(t *testing.T) {
	router := newControlNodeRouter(t)
	ctx := context.Background()

	// nil cache/store: this test drives only the two router-backed legs
	// (CreateBackup, DownloadSnapshot) — the exact pair streamData runs. The
	// DNS binding is likewise irrelevant here; TestMoverDepsCarryADNSRepointer
	// below is what proves production wires a real one.
	deps := newMoverDeps(router, nil, nil, nil)

	backupID, err := deps.CreateBackup(ctx, "s1")
	if err != nil {
		t.Fatalf("Deps.CreateBackup (transfer snapshot): %v", err)
	}
	var buf bytes.Buffer
	if err := deps.DownloadSnapshot(ctx, "s1", backupID, &buf); err != nil {
		t.Fatalf("Deps.DownloadSnapshot: %v — the transfer snapshot has NO store row by construction, so this leg must not resolve through one (production: MigrateServer a11 na-1 -> na-2, \"download: backup not found\")", err)
	}
	if buf.Len() == 0 {
		t.Fatal("downloaded transfer snapshot is empty — the move would import an empty world onto the target")
	}

	// The trap, pinned: the customer-backup download leg is store-dependent
	// and CANNOT serve this id on a control node. Deps.DownloadBackup is
	// correctly still bound to it (customer backups DO have central rows);
	// this asserts the two legs are genuinely different calls, so a future
	// "simplification" that collapses them back into one fails here.
	var trap bytes.Buffer
	if err := deps.DownloadBackup(ctx, "s1", backupID, &trap); err == nil {
		t.Fatal("Deps.DownloadBackup must NOT resolve a store-less transfer snapshot on a control node — if it does, this test no longer proves the two legs differ")
	}
}

// The DNS repointer must reach servermove.Deps: a nil RepointDNS makes every
// move refuse (servermove.Move fails closed on it), so dropping the argument
// on the floor in newMoverDeps would turn migration off entirely rather than
// degrade quietly.
func TestMoverDepsCarryADNSRepointer(t *testing.T) {
	var called bool
	deps := newMoverDeps(nil, nil, nil, func(context.Context, string, string) error {
		called = true
		return nil
	})
	if deps.RepointDNS == nil {
		t.Fatal("Deps.RepointDNS is nil — the move pipeline would refuse every migration")
	}
	if err := deps.RepointDNS(context.Background(), "s1", "na-2"); err != nil {
		t.Fatalf("RepointDNS: %v", err)
	}
	if !called {
		t.Fatal("Deps.RepointDNS is not the function that was passed in")
	}
}

// Deps.NodeOf answers Move's "is it still on fromNode" check, and the answer
// lives in two places: the registry's in-memory routing entry
// (cache.ResolveByID) — what every id-routed step (Hibernate, the transfer
// snapshot and its download) and all later routing act on — and the store row
// (cache.GetServer). They can disagree: a node flip whose write reported an
// error may have committed while the cache stayed behind (orphan-guard review,
// I-1). Either source read alone lets a move pass the check against the node
// the server does NOT run on and then clear the one it does, so NodeOf reads
// both and refuses unless they agree. An unknown server is an error too, never
// an empty node that some caller's empty fromNode could match.
func TestMoverDepsNodeOfRequiresTheCacheAndTheStoreToAgree(t *testing.T) {
	ctx := context.Background()
	st := &specStore{rows: map[string]store.Server{
		"s1": {ID: "s1", Container: "mc_s1", NodeID: "eu-2", State: "hibernated"},
		"s2": {ID: "s2", Container: "mc_s2", NodeID: "eu-2", State: "hibernated"},
	}}
	cache, err := registry.New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	deps := newMoverDeps(nil, cache, nil, nil)
	if deps.NodeOf == nil {
		t.Fatal("Deps.NodeOf is nil — servermove.Move would refuse every migration")
	}
	if got, err := deps.NodeOf(ctx, "s1"); err != nil || got != "eu-2" {
		t.Fatalf("NodeOf(s1) = %q, %v; want eu-2", got, err)
	}
	// The store moves on without the cache: s2's flip committed, its cache
	// entry (and so its routing) still says eu-2.
	s2 := st.rows["s2"]
	s2.NodeID = "eu-3"
	st.rows["s2"] = s2
	if got, err := deps.NodeOf(ctx, "s2"); err == nil {
		t.Fatalf("NodeOf(s2) = %q with no error — the cache routes it to eu-2 while the store says eu-3, and a move must not act on either", got)
	}
	if got, err := deps.NodeOf(ctx, "ghost"); err == nil {
		t.Fatalf("NodeOf(ghost) = %q with no error — an unknown server must not read as a node", got)
	}
}

// firstStepCtrl is a lifecycle.Controller whose only live method is
// Hibernate — a move's first id-routed step. It counts the call and fails it,
// so a move that got that far stops there. Any other call panics on the nil
// embedded interface.
type firstStepCtrl struct {
	lifecycle.Controller
	calls int
}

func (h *firstStepCtrl) Hibernate(context.Context, string) error {
	h.calls++
	return errors.New("test: the move got as far as hibernating the server")
}

// The I-1 scenario through the production bindings. The store says s1 moved to
// na-2 (a flip whose write reported an error but committed); the cache — so
// every id-routed step, and the server itself — is still on na-1. A move
// planned from the store's answer, Move(s1, na-2, na-1), passed the old
// store-only "still on fromNode" check and cleared na-1: the live world and its
// backups. Refused now before anything is touched, in either direction.
func TestMoverRefusesAMoveWhenTheStoreAndTheCacheDisagree(t *testing.T) {
	ctx := context.Background()
	st := &specStore{rows: map[string]store.Server{
		"s1": {ID: "s1", Container: "mc_s1", NodeID: "na-1", State: "hibernated"},
	}}
	cache, err := registry.New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	s1 := st.rows["s1"]
	s1.NodeID = "na-2"
	st.rows["s1"] = s1

	type fixture struct {
		files []string
		eng   interface{ Removed(string) bool }
		ctrl  *firstStepCtrl
	}
	fx := map[string]*fixture{}
	nodes := map[string]cluster.NodeClient{}
	for _, id := range []string{"na-1", "na-2"} {
		dataRoot, backupRoot := t.TempDir(), t.TempDir()
		eng := lifecycle.NewFakeEngine()
		prov := provision.New(eng, provision.NewPortAllocator(25600, 25699),
			provision.Config{DataRoot: dataRoot, BackupRoot: backupRoot, RconPassword: "pw", CpusPerServer: 1}, nil)
		ctrl := &firstStepCtrl{}
		nodes[id] = cluster.NewLocalNode(ctrl, prov, nil, nil, nil, nil, nil, t.TempDir())
		f := &fixture{eng: eng, ctrl: ctrl, files: []string{
			filepath.Join(dataRoot, "s1", "world", "level.dat"),
			filepath.Join(backupRoot, "s1", "b1.tar.gz"),
		}}
		for _, p := range f.files {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(id), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		fx[id] = f
	}
	router := cluster.NewRouter(
		func(id string) (string, bool) {
			b, ok := cache.ResolveByID(id)
			return b.NodeID, ok
		},
		func(id string) (store.Server, bool) { return cache.GetServer(ctx, id) },
		nodes,
	)
	mover := servermove.New(newMoverDeps(router, cache, nil, func(context.Context, string, string) error { return nil }), servermove.NewInflight())

	for _, mv := range [][2]string{{"na-2", "na-1"}, {"na-1", "na-2"}} {
		if err := mover.Move(ctx, "s1", mv[0], mv[1]); err == nil {
			t.Fatalf("Move(s1, %s, %s) succeeded while the cache and the store disagree on the node", mv[0], mv[1])
		}
	}
	for id, f := range fx {
		for _, p := range f.files {
			if b, err := os.ReadFile(p); err != nil || string(b) != id {
				t.Fatalf("%s: %s = %q, %v — a refused move cleared it", id, p, b, err)
			}
		}
		if f.eng.Removed("mc_s1") {
			t.Fatalf("%s: container mc_s1 was removed by a refused move", id)
		}
		if f.ctrl.calls != 0 {
			t.Fatalf("%s: the server was hibernated %d time(s) — the refusal must come before the server is touched", id, f.ctrl.calls)
		}
	}
}

// Deps.ClearTarget must be the FAIL-CLOSED clear (router.ClearOnNode), not the
// best-effort DeprovisionOnNode the source cleanup uses (orphan-guard review,
// M-3). Pinned through what only the strict path does on the control node's
// own leg: a RUNNING mc_<id> on the target is refused, container and files
// untouched — a move only takes a server the database says is asleep, so
// something started this one around the platform — where a plain Deprovision
// force-removes it with the world under it. (Not the I-1 guard: in the
// store/routing split the server is asleep and its container stopped; NodeOf
// refuses that move, TestMoverRefusesAMoveWhenTheStoreAndTheCacheDisagree.)
func TestMoverDepsClearTargetRefusesARunningServerOnTheTarget(t *testing.T) {
	ctx := context.Background()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	eng := lifecycle.NewFakeEngine()
	if err := eng.Create(ctx, lifecycle.ContainerSpec{Name: "mc_s1", DataDir: filepath.Join(dataRoot, "s1")}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx, "mc_s1"); err != nil {
		t.Fatal(err)
	}
	world := filepath.Join(dataRoot, "s1", "world", "level.dat")
	if err := os.MkdirAll(filepath.Dir(world), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(world, []byte("live"), 0o644); err != nil {
		t.Fatal(err)
	}
	prov := provision.New(eng, provision.NewPortAllocator(25600, 25699),
		provision.Config{DataRoot: dataRoot, BackupRoot: backupRoot, RconPassword: "pw", CpusPerServer: 1}, nil)
	router := cluster.NewRouter(
		func(string) (string, bool) { return "na-1", true },
		func(id string) (store.Server, bool) { return store.Server{ID: id, NodeID: "na-1"}, true },
		map[string]cluster.NodeClient{"na-2": cluster.NewLocalNode(nil, prov, nil, nil, nil, nil, nil, t.TempDir())},
	)
	deps := newMoverDeps(router, nil, nil, nil)
	if err := deps.ClearTarget(ctx, "na-2", "s1"); err == nil {
		t.Fatal("ClearTarget cleared a node where mc_s1 is running")
	}
	if eng.Removed("mc_s1") || !eng.IsRunning("mc_s1") {
		t.Fatal("the running container was removed")
	}
	if b, err := os.ReadFile(world); err != nil || string(b) != "live" {
		t.Fatalf("the running server's world was touched: %q, %v", b, err)
	}
}

// Deps.ClearTarget must be NODE-addressed (router.ClearOnNode): Move calls it
// with toNode while the registry still says the server lives on fromNode.
// Bound to the id-routed router.Deprovision instead, it would resolve through
// the registry to fromNode and wipe the only copy of the world — the same
// trap DeprovisionOn documents for the source cleanup.
func TestMoverDepsClearTargetWipesOnlyTheNamedNode(t *testing.T) {
	ctx := context.Background()
	roots := map[string][2]string{
		"na-1": {t.TempDir(), t.TempDir()}, // data root, backup root
		"na-2": {t.TempDir(), t.TempDir()},
	}
	nodes := map[string]cluster.NodeClient{}
	for id, r := range roots {
		prov := provision.New(lifecycle.NewFakeEngine(), provision.NewPortAllocator(25600, 25699),
			provision.Config{DataRoot: r[0], BackupRoot: r[1], RconPassword: "pw", CpusPerServer: 1}, nil)
		nodes[id] = cluster.NewLocalNode(nil, prov, nil, nil, nil, nil, nil, t.TempDir())
		for _, f := range []string{filepath.Join(r[0], "s1", "world", "level.dat"), filepath.Join(r[1], "s1", "b1.tar.gz")} {
			if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, []byte(id), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	router := cluster.NewRouter(
		func(string) (string, bool) { return "na-1", true }, // the registry: s1 lives on na-1
		func(id string) (store.Server, bool) { return store.Server{ID: id, NodeID: "na-1"}, true },
		nodes,
	)
	deps := newMoverDeps(router, nil, nil, nil)
	if deps.ClearTarget == nil {
		t.Fatal("Deps.ClearTarget is nil — servermove.Move would refuse every migration")
	}
	if err := deps.ClearTarget(ctx, "na-2", "s1"); err != nil {
		t.Fatalf("ClearTarget(na-2, s1): %v", err)
	}
	for _, p := range []string{filepath.Join(roots["na-2"][0], "s1"), filepath.Join(roots["na-2"][1], "s1")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s must be gone from the named target, stat err = %v", p, err)
		}
	}
	for _, f := range []string{filepath.Join(roots["na-1"][0], "s1", "world", "level.dat"), filepath.Join(roots["na-1"][1], "s1", "b1.tar.gz")} {
		if b, err := os.ReadFile(f); err != nil || string(b) != "na-1" {
			t.Fatalf("the server's live node was touched: %s = %q, %v", f, b, err)
		}
	}
}

// Deps.DetachNetworkMember must reach servermove wired, not dropped on the
// floor (task 14): a nil hook makes servermove.Move refuse EVERY migration
// (the same fail-closed contract TestMoverDepsCarryADNSRepointer pins for
// RepointDNS), which would silently turn the admin MigrateServer RPC off
// entirely rather than degrade in any visible way.
func TestMoverDepsCarryADetachNetworkMemberHook(t *testing.T) {
	deps := newMoverDeps(nil, nil, nil, nil)
	if deps.DetachNetworkMember == nil {
		t.Fatal("Deps.DetachNetworkMember is nil — servermove.Move would refuse every migration")
	}
}

// The transfer snapshot is taken on the source, and a flip that reported an
// error can still have moved the routing to the target (the registry brings
// the cache along when its re-read finds the target). The snapshot cleanup
// that follows must reach the SOURCE: routed by id it went to the target,
// whose control-node DeleteFile takes a missing file as success — so the
// snapshot stayed on the source, with no row and no log line. Deps.DeleteBackup
// is node-addressed, and servermove.Move names fromNode.
func TestMoverDepsTransferSnapshotCleanupReachesTheSource(t *testing.T) {
	ctx := context.Background()
	routed := "na-1"
	nodes := map[string]cluster.NodeClient{}
	backupRoots := map[string]string{}
	for _, id := range []string{"na-1", "na-2"} {
		dataRoot, backupRoot := t.TempDir(), t.TempDir()
		world := filepath.Join(dataRoot, "s1", "world", "level.dat")
		if err := os.MkdirAll(filepath.Dir(world), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(world, []byte(id), 0o644); err != nil {
			t.Fatal(err)
		}
		bm := backup.New(dataRoot, backupRoot, &recordingBackupStore{}, 5)
		nodes[id] = cluster.NewLocalNode(nil, nil, nil, clusterBackupManager{bm: bm}, nil, nil, nil, t.TempDir())
		backupRoots[id] = backupRoot
	}
	router := cluster.NewRouter(
		func(string) (string, bool) { return routed, true },
		func(id string) (store.Server, bool) { return store.Server{ID: id, NodeID: routed}, true },
		nodes,
	)
	deps := newMoverDeps(router, nil, nil, nil)

	backupID, err := deps.CreateBackup(ctx, "s1")
	if err != nil {
		t.Fatalf("Deps.CreateBackup (transfer snapshot): %v", err)
	}
	snapshot := filepath.Join(backupRoots["na-1"], "s1", backupID+".tar.gz")
	if _, err := os.Stat(snapshot); err != nil {
		t.Fatalf("the transfer snapshot must be on the source: %v", err)
	}
	routed = "na-2" // the flip reached the routing although SetServerNode reported an error

	if err := deps.DeleteBackup(ctx, "na-1", "s1", backupID); err != nil {
		t.Fatalf("Deps.DeleteBackup: %v", err)
	}
	if _, err := os.Stat(snapshot); !os.IsNotExist(err) {
		t.Fatalf("the transfer snapshot is still on the source (%s, stat err = %v): the cleanup went where the routing points, not where the snapshot is", snapshot, err)
	}
}
