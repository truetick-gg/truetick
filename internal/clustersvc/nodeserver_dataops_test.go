package clustersvc_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// bak-01 (best-hosting review, 2026-09-22): on an agent node, restore, reset
// world, world import and the server-move data import replaced /data with no
// lock the agent itself knew about and no look at the container. The control
// plane's per-server lock lives in the control-plane process; a player's join
// on an agent node wakes the server through the AGENT's own controller
// (cmd/controlplane/agent.go: edgeWaker -> ctl.EnsureRunning), and so does a
// panel Start (NodeServer.StartAsync). A server woken mid-restore booted on
// the old /data, the restore then deleted that directory under the live
// process, and the whole session was written into a directory that no longer
// existed.
//
// These tests drive the agent's REAL lifecycle controller — the one whose
// per-server lock EnsureRunning and StartAsync take — on a fake engine.

// agentController is the slice of the agent's controller these tests use: the
// NodeService's Controller plus EnsureRunning, which the agent's edge waker
// calls for a player's join (agent.go hands the SAME controller to both).
type agentController interface {
	clustersvc.Controller
	EnsureRunning(ctx context.Context, id string) (string, error)
}

// agentEngine is the part of the fake engine these tests read.
type agentEngine interface {
	lifecycle.Engine
	Starts(name string) int
	SetStatusErr(name string, err error)
}

// countingBackups counts the BackupOps calls that replace a server's /data.
// Atomic: the tests read them while the RPC runs in another goroutine.
type countingBackups struct {
	*fakeBackupOps
	restores, worldImports, nodeImports, commits atomic.Int32
}

func (b *countingBackups) Restore(context.Context, string, string) error {
	b.restores.Add(1)
	return nil
}

func (b *countingBackups) ImportArchive(context.Context, string, string) error {
	b.worldImports.Add(1)
	return nil
}

func (b *countingBackups) ImportNodeArchive(context.Context, string, string) error {
	b.nodeImports.Add(1)
	return nil
}

func (b *countingBackups) CommitStaged(context.Context, string) error {
	b.commits.Add(1)
	return nil
}

// resetCountingProvisioner counts ResetWorld calls (fakeProvisioner's is a
// silent no-op).
type resetCountingProvisioner struct {
	*fakeProvisioner
	resets atomic.Int32
}

func (p *resetCountingProvisioner) ResetWorld(context.Context, store.Server) error {
	p.resets.Add(1)
	return nil
}

// agentDataNode wires an agent NodeService the way cmd/controlplane/agent.go
// does for these RPCs — the real controller, the container state read from the
// engine — with server s1 known to this node and its container created and
// stopped (a sleeping server).
func agentDataNode(t *testing.T, backups clustersvc.BackupOps) (*clustersvc.NodeServer, agentController, agentEngine, *resetCountingProvisioner) {
	t.Helper()
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25565", RamMB: 1024, Plan: "metered"})
	eng := lifecycle.NewFakeEngine()
	if err := eng.Create(context.Background(), lifecycle.ContainerSpec{Name: "mc_s1"}); err != nil {
		t.Fatal(err)
	}
	ctl := lifecycle.NewController(as, eng, readyProbe{}, lifecycle.ControllerConfig{
		StartTimeout:  5 * time.Second,
		PollInterval:  time.Millisecond,
		CpusPerServer: 1,
		Cap:           lifecycle.Capacity{Cores: 8, RAMMB: 16384},
	})
	prov := &resetCountingProvisioner{fakeProvisioner: &fakeProvisioner{}}
	srv := clustersvc.NewNodeServer(ctl, prov, as,
		clustersvc.WithBackupOps(backups),
		clustersvc.WithContainerStatus(eng.Status),
		clustersvc.WithTmpDir(t.TempDir()),
	)
	return srv, ctl, eng, prov
}

// dataOp is one of the RPCs that replace (or delete part of) /data.
type dataOp struct {
	name string
	run  func(ctx context.Context, srv *clustersvc.NodeServer) error
	// touched reports how many times the op reached the layer that changes /data.
	touched func(b *countingBackups, p *resetCountingProvisioner) int32
}

// dataReplacingOps is those RPCs against server s1 (agentDataNode's).
func dataReplacingOps() []dataOp { return dataReplacingOpsFor("s1") }

func dataReplacingOpsFor(id string) []dataOp {
	return []dataOp{
		{
			name: "RestoreBackup",
			run: func(ctx context.Context, srv *clustersvc.NodeServer) error {
				_, err := srv.RestoreBackup(ctx, &clusterv1.BackupRefRequest{ServerId: id, BackupId: "b1"})
				return err
			},
			touched: func(b *countingBackups, _ *resetCountingProvisioner) int32 { return b.restores.Load() },
		},
		{
			name: "ResetWorld",
			run: func(ctx context.Context, srv *clustersvc.NodeServer) error {
				_, err := srv.ResetWorld(ctx, &clusterv1.IdRequest{Id: id})
				return err
			},
			touched: func(_ *countingBackups, p *resetCountingProvisioner) int32 { return p.resets.Load() },
		},
		{
			name: "ImportWorld",
			run: func(ctx context.Context, srv *clustersvc.NodeServer) error {
				return srv.ImportWorld(&fakeImportStream{ctx: ctx, chunks: []*clusterv1.WorldChunk{
					{Msg: &clusterv1.WorldChunk_Header{Header: &clusterv1.WorldImportHeader{ServerId: id}}},
					{Msg: &clusterv1.WorldChunk_Data{Data: []byte("world archive")}},
				}})
			},
			touched: func(b *countingBackups, _ *resetCountingProvisioner) int32 { return b.worldImports.Load() },
		},
		{
			// The second phase of a world import (R-N4 B7b): the swap.
			name: "CommitWorldImport",
			run: func(ctx context.Context, srv *clustersvc.NodeServer) error {
				_, err := srv.CommitWorldImport(ctx, &clusterv1.IdRequest{Id: id})
				return err
			},
			touched: func(b *countingBackups, _ *resetCountingProvisioner) int32 { return b.commits.Load() },
		},
		{
			name: "ImportServerData",
			run: func(ctx context.Context, srv *clustersvc.NodeServer) error {
				return srv.ImportServerData(&fakeImportServerDataStream{ctx: ctx, chunks: []*clusterv1.DataDirChunk{
					{Msg: &clusterv1.DataDirChunk_Header{Header: &clusterv1.DataDirImportHeader{ServerId: id}}},
					{Msg: &clusterv1.DataDirChunk_Data{Data: []byte("data-dir archive")}},
				}})
			},
			touched: func(b *countingBackups, _ *resetCountingProvisioner) int32 { return b.nodeImports.Load() },
		},
	}
}

// TestAgentRestoreRefusedWhileRunning: a restore that reaches the agent while
// the container runs must be refused before anything touches /data — whether
// the server was woken through this node's controller (a player's join), or
// the container is running behind the controller's back, which only the
// engine can tell.
func TestAgentRestoreRefusedWhileRunning(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(t *testing.T, ctl agentController, eng agentEngine)
	}{
		{"woken by a join", func(t *testing.T, ctl agentController, _ agentEngine) {
			if _, err := ctl.EnsureRunning(context.Background(), "s1"); err != nil {
				t.Fatalf("EnsureRunning: %v", err)
			}
		}},
		{"container running outside the controller", func(t *testing.T, _ agentController, eng agentEngine) {
			if err := eng.Start(context.Background(), "mc_s1"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backups := &countingBackups{fakeBackupOps: &fakeBackupOps{}}
			srv, ctl, eng, _ := agentDataNode(t, backups)
			tc.start(t, ctl, eng)

			_, err := srv.RestoreBackup(context.Background(), &clusterv1.BackupRefRequest{ServerId: "s1", BackupId: "b1"})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("RestoreBackup on a running server: code = %v (err %v), want FailedPrecondition", status.Code(err), err)
			}
			if n := backups.restores.Load(); n != 0 {
				t.Fatalf("restore ran %d time(s) against a running container — its world would be deleted under it", n)
			}
		})
	}
}

// blockingRestore parks Restore until released: the minutes a real restore
// spends extracting a large world into staging before it swaps /data.
type blockingRestore struct {
	*fakeBackupOps
	entered, release chan struct{}
	restores         atomic.Int32
}

func (b *blockingRestore) Restore(context.Context, string, string) error {
	close(b.entered)
	<-b.release
	b.restores.Add(1)
	return nil
}

// TestAgentWakeWaitsForRestoreLock is bak-01's own scenario: the server
// sleeps, the owner restores a backup, and a friend joins while the archive is
// still being extracted. The join must wait for the restore and then boot the
// RESTORED world — not boot the old one right away.
func TestAgentWakeWaitsForRestoreLock(t *testing.T) {
	backups := &blockingRestore{fakeBackupOps: &fakeBackupOps{}, entered: make(chan struct{}), release: make(chan struct{})}
	srv, ctl, eng, _ := agentDataNode(t, backups)
	ctx := context.Background()

	restoreErr := make(chan error, 1)
	go func() {
		_, err := srv.RestoreBackup(ctx, &clusterv1.BackupRefRequest{ServerId: "s1", BackupId: "b1"})
		restoreErr <- err
	}()
	select {
	case <-backups.entered:
	case err := <-restoreErr:
		t.Fatalf("RestoreBackup returned before reaching the backup layer: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("RestoreBackup never reached the backup layer")
	}

	// The join: the agent's edge waker calls EnsureRunning on this controller.
	wakeErr := make(chan error, 1)
	go func() {
		_, err := ctl.EnsureRunning(ctx, "s1")
		wakeErr <- err
	}()
	select {
	case err := <-wakeErr:
		t.Fatalf("the wake returned (err %v) while the restore was still replacing /data — it must wait for the restore", err)
	case <-time.After(200 * time.Millisecond):
	}
	if n := eng.Starts("mc_s1"); n != 0 {
		t.Fatalf("the container started %d time(s) during the restore — on the world being replaced", n)
	}

	close(backups.release)
	if err := <-restoreErr; err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	select {
	case err := <-wakeErr:
		if err != nil {
			t.Fatalf("the wake after the restore: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wake never proceeded after the restore released the lock")
	}
	if n := eng.Starts("mc_s1"); n != 1 {
		t.Fatalf("container starts = %d, want exactly 1, after the restore finished", n)
	}
}

// Every one of them refuses a running container before touching anything.
func TestAgentDataReplacingOpsRefusedWhileRunning(t *testing.T) {
	for _, op := range dataReplacingOps() {
		t.Run(op.name, func(t *testing.T) {
			backups := &countingBackups{fakeBackupOps: &fakeBackupOps{}}
			srv, _, eng, prov := agentDataNode(t, backups)
			if err := eng.Start(context.Background(), "mc_s1"); err != nil {
				t.Fatal(err)
			}
			err := op.run(context.Background(), srv)
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("%s on a running server: code = %v (err %v), want FailedPrecondition", op.name, status.Code(err), err)
			}
			if n := op.touched(backups, prov); n != 0 {
				t.Fatalf("%s changed /data %d time(s) under a running container", op.name, n)
			}
		})
	}
}

// Every one of them takes the SAME per-server lock the agent's controller holds
// across a start — here held by another holder (a boot still in its readiness
// loop, a stop) — and run only once it is free.
func TestAgentDataReplacingOpsWaitForTheServerLock(t *testing.T) {
	for _, op := range dataReplacingOps() {
		t.Run(op.name, func(t *testing.T) {
			backups := &countingBackups{fakeBackupOps: &fakeBackupOps{}}
			srv, ctl, _, prov := agentDataNode(t, backups)

			held, release := make(chan struct{}), make(chan struct{})
			go func() {
				_ = ctl.WithServerLock("s1", func() error {
					close(held)
					<-release
					return nil
				})
			}()
			<-held

			opErr := make(chan error, 1)
			go func() { opErr <- op.run(context.Background(), srv) }()
			select {
			case err := <-opErr:
				t.Fatalf("%s finished (err %v) while another holder had s1's server lock", op.name, err)
			case <-time.After(100 * time.Millisecond):
			}
			if n := op.touched(backups, prov); n != 0 {
				t.Fatalf("%s changed /data while s1's server lock was held elsewhere", op.name)
			}

			close(release)
			select {
			case err := <-opErr:
				if err != nil {
					t.Fatalf("%s after the lock was released: %v", op.name, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s never ran after the lock was released", op.name)
			}
			if n := op.touched(backups, prov); n != 1 {
				t.Fatalf("%s reached the data layer %d time(s), want 1", op.name, n)
			}
		})
	}
}

// A caller that gave up while waiting for the lock — the control plane's
// deadline passed, and it already told the owner the operation failed — must
// not have its operation run anyway once the lock frees (a sync.Mutex is not
// FIFO, and the owner may by then have started the server or retried).
func TestAgentDataReplacingOpsDropACallerThatGaveUp(t *testing.T) {
	for _, op := range dataReplacingOps() {
		t.Run(op.name, func(t *testing.T) {
			backups := &countingBackups{fakeBackupOps: &fakeBackupOps{}}
			srv, ctl, _, prov := agentDataNode(t, backups)

			held, release := make(chan struct{}), make(chan struct{})
			go func() {
				_ = ctl.WithServerLock("s1", func() error {
					close(held)
					<-release
					return nil
				})
			}()
			<-held

			ctx, cancel := context.WithCancel(context.Background())
			opErr := make(chan error, 1)
			go func() { opErr <- op.run(ctx, srv) }()
			time.Sleep(50 * time.Millisecond) // let the op reach the lock
			cancel()
			close(release)

			select {
			case err := <-opErr:
				if status.Code(err) != codes.Canceled {
					t.Fatalf("%s for a caller that gave up: code = %v (err %v), want Canceled", op.name, status.Code(err), err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s never returned", op.name)
			}
			if n := op.touched(backups, prov); n != 0 {
				t.Fatalf("%s changed /data for a caller that had already given up", op.name)
			}
		})
	}
}

// When the engine cannot say whether the container runs, the answer is not
// "then it probably doesn't": the RPC refuses, and /data stays as it is.
func TestAgentDataReplacingOpsRefuseWhenContainerStateUnknown(t *testing.T) {
	for _, op := range dataReplacingOps() {
		t.Run(op.name, func(t *testing.T) {
			backups := &countingBackups{fakeBackupOps: &fakeBackupOps{}}
			srv, _, eng, prov := agentDataNode(t, backups)
			eng.SetStatusErr("mc_s1", errors.New("Cannot connect to the Docker daemon"))

			err := op.run(context.Background(), srv)
			if status.Code(err) != codes.Unavailable {
				t.Fatalf("%s with the container state unknown: code = %v (err %v), want Unavailable", op.name, status.Code(err), err)
			}
			if n := op.touched(backups, prov); n != 0 {
				t.Fatalf("%s changed /data without knowing whether the container runs", op.name)
			}
		})
	}
}

// A malformed id never reaches the engine. Docker would be asked about
// "mc_../escaped", and its error would come back as "container state unknown"
// (Unavailable) instead of the client-attributable InvalidArgument a traversal
// id has always been answered with (TestImportServerDataRejectsPathTraversalServerID
// pins that for the move path, but with no engine wired, so it cannot see this).
func TestAgentDataReplacingOpsRejectAMalformedIDBeforeTheEngine(t *testing.T) {
	const bad = "../escaped"
	for _, op := range dataReplacingOpsFor(bad) {
		t.Run(op.name, func(t *testing.T) {
			as := clustersvc.NewAgentStore()
			// ResetWorld looks the spec up before anything else; give it one,
			// so that what gets refused is the id itself.
			as.Put(store.Server{ID: bad, Container: "mc_" + bad})
			var asked atomic.Int32
			backups := &countingBackups{fakeBackupOps: &fakeBackupOps{}}
			prov := &resetCountingProvisioner{fakeProvisioner: &fakeProvisioner{}}
			srv := clustersvc.NewNodeServer(&fakeController{}, prov, as,
				clustersvc.WithBackupOps(backups),
				clustersvc.WithContainerStatus(func(context.Context, string) (lifecycle.ContainerStatus, error) {
					asked.Add(1)
					return lifecycle.ContainerMissing, errors.New("Error response from daemon: invalid container name")
				}),
				clustersvc.WithTmpDir(t.TempDir()),
			)

			err := op.run(context.Background(), srv)
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("%s with server id %q: code = %v (err %v), want InvalidArgument", op.name, bad, status.Code(err), err)
			}
			if n := asked.Load(); n != 0 {
				t.Fatalf("%s asked the engine %d time(s) about a malformed id", op.name, n)
			}
			if n := op.touched(backups, prov); n != 0 {
				t.Fatalf("%s reached the data layer with a malformed id", op.name)
			}
		})
	}
}

// On a server move's target, ImportServerData runs BEFORE Provision
// (servermove.Move: streamData, then the flip, then Provision): this node
// holds no spec for the server yet. The running check must then look under
// the mc_<id> name every container here is created as — a container that does
// not exist is not running, and the move goes on; one left running under that
// name is refused like any other.
func TestAgentImportServerDataOnAMoveTarget(t *testing.T) {
	for _, tc := range []struct {
		name        string
		leftover    bool // a container named mc_s9 already runs on this node
		wantCode    codes.Code
		wantImports int32
	}{
		{"no container yet", false, codes.OK, 1},
		{"a container running under the id", true, codes.FailedPrecondition, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			as := clustersvc.NewAgentStore() // the target knows nothing about s9
			eng := lifecycle.NewFakeEngine()
			if tc.leftover {
				if err := eng.Create(ctx, lifecycle.ContainerSpec{Name: "mc_s9"}); err != nil {
					t.Fatal(err)
				}
				if err := eng.Start(ctx, "mc_s9"); err != nil {
					t.Fatal(err)
				}
			}
			ctl := lifecycle.NewController(as, eng, readyProbe{}, lifecycle.ControllerConfig{
				StartTimeout: time.Second, PollInterval: time.Millisecond, CpusPerServer: 1,
			})
			var askedMu sync.Mutex
			var asked []string
			backups := &countingBackups{fakeBackupOps: &fakeBackupOps{}}
			srv := clustersvc.NewNodeServer(ctl, &fakeProvisioner{}, as,
				clustersvc.WithBackupOps(backups),
				clustersvc.WithContainerStatus(func(ctx context.Context, name string) (lifecycle.ContainerStatus, error) {
					askedMu.Lock()
					asked = append(asked, name)
					askedMu.Unlock()
					return eng.Status(ctx, name)
				}),
				clustersvc.WithTmpDir(t.TempDir()),
			)

			err := srv.ImportServerData(&fakeImportServerDataStream{ctx: ctx, chunks: []*clusterv1.DataDirChunk{
				{Msg: &clusterv1.DataDirChunk_Header{Header: &clusterv1.DataDirImportHeader{ServerId: "s9"}}},
				{Msg: &clusterv1.DataDirChunk_Data{Data: []byte("data-dir archive")}},
			}})
			if status.Code(err) != tc.wantCode {
				t.Fatalf("ImportServerData on a move target: code = %v (err %v), want %v", status.Code(err), err, tc.wantCode)
			}
			if n := backups.nodeImports.Load(); n != tc.wantImports {
				t.Fatalf("data-dir imports = %d, want %d", n, tc.wantImports)
			}
			askedMu.Lock()
			defer askedMu.Unlock()
			if len(asked) != 1 || asked[0] != "mc_s9" {
				t.Fatalf("engine asked about %q, want exactly [mc_s9] — the name a container for s9 has on this node", asked)
			}
		})
	}
}
