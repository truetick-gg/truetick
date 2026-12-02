package cluster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"mchost/internal/backup"
	"mchost/internal/diagnose"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// emptySpecOf always returns false — use for tests that don't exercise spec resolution.
func emptySpecOf(string) (store.Server, bool) { return store.Server{}, false }

// mapSpecOf builds a specOf function from a map.
func mapSpecOf(m map[string]store.Server) func(string) (store.Server, bool) {
	return func(id string) (store.Server, bool) {
		s, ok := m[id]
		return s, ok
	}
}

func TestRouterRoutesToOwningNode(t *testing.T) {
	na := &fakeCtrl{}
	eu := &fakeCtrl{}
	r := NewRouter(
		func(id string) (string, bool) {
			if id == "srv-eu" {
				return "eu-1", true
			}
			return "na-1", true
		},
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(na, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
			"eu-1": NewLocalNode(eu, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	if _, err := r.EnsureRunning(context.Background(), "srv-eu"); err != nil {
		t.Fatalf("EnsureRunning srv-eu: %v", err)
	}
	if eu.ensured != "srv-eu" || na.ensured != "" {
		t.Fatalf("routed wrong: na=%q eu=%q", na.ensured, eu.ensured)
	}
}

// TestRouterDeprovisionKeepBackupRoutesToOwningNode mirrors
// TestRouterRoutesToOwningNode but for DeprovisionKeepBackup (Task B5 review
// fix): the free-tier reaper's call must reach the owning node's provisioner
// via the keep-backup path, whether that node is local (NA) or remote (EU).
func TestRouterDeprovisionKeepBackupRoutesToOwningNode(t *testing.T) {
	naProv := &fakeProv{}
	euProv := &fakeProv{}
	r := NewRouter(
		func(id string) (string, bool) {
			if id == "srv-eu" {
				return "eu-1", true
			}
			return "na-1", true
		},
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, naProv, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
			"eu-1": NewLocalNode(&fakeCtrl{}, euProv, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	if err := r.DeprovisionKeepBackup(context.Background(), "srv-eu"); err != nil {
		t.Fatalf("DeprovisionKeepBackup srv-eu: %v", err)
	}
	if euProv.deprovisionKeepID != "srv-eu" || naProv.deprovisionKeepID != "" {
		t.Fatalf("routed wrong: na=%q eu=%q", naProv.deprovisionKeepID, euProv.deprovisionKeepID)
	}
}

func TestRouterUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	if _, err := r.EnsureRunning(context.Background(), "x"); err != ErrUnknownNode {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

// TestRouterAsyncPowerRoutes verifies Router.HibernateAsync/RestartAsync
// resolve the owning node and delegate to NodeClient.HibernateAsyncID /
// RestartAsyncSpec (Task 4).
func TestRouterAsyncPowerRoutes(t *testing.T) {
	n := &captureNode{}
	r := NewRouter(
		func(string) (string, bool) { return "na-1", true },
		func(string) (store.Server, bool) { return store.Server{ID: "s1", RamMB: 2048}, true },
		map[string]NodeClient{"na-1": n},
	)
	if err := r.HibernateAsync(context.Background(), "s1"); err != nil {
		t.Fatalf("HibernateAsync: %v", err)
	}
	if n.hibernatedAsyncID != "s1" {
		t.Fatalf("hibernatedAsyncID = %q, want s1", n.hibernatedAsyncID)
	}
	if err := r.RestartAsync(context.Background(), "s1"); err != nil {
		t.Fatalf("RestartAsync: %v", err)
	}
	if n.restartAsyncSpec.ID != "s1" {
		t.Fatalf("restartAsyncSpec.ID = %q, want s1", n.restartAsyncSpec.ID)
	}
}

func TestRouterStartAsyncResolvesSpec(t *testing.T) {
	fp := &fakeProv{}
	fc := &fakeCtrl{}
	specs := map[string]store.Server{
		"s1": {ID: "s1", RamMB: 2048, Type: "PAPER"},
	}
	// fakeNodeClient captures the spec passed to StartAsyncSpec.
	var capturedSpec store.Server
	captured := &captureNode{
		startAsync: func(s store.Server) { capturedSpec = s },
	}

	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		mapSpecOf(specs),
		map[string]NodeClient{
			"na-1": captured,
			// Also wire a localNode just in case
			"local": NewLocalNode(fc, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	if err := r.StartAsync(context.Background(), "s1"); err != nil {
		t.Fatalf("StartAsync: %v", err)
	}
	if capturedSpec.ID != "s1" {
		t.Fatalf("spec ID = %q, want s1", capturedSpec.ID)
	}
}

func TestStartAsyncRefusedWhenNodeDraining(t *testing.T) {
	var startCalled bool
	cn := &captureNode{
		startAsync: func(_ store.Server) { startCalled = true },
	}
	specs := map[string]store.Server{
		"srv1": {ID: "srv1", RamMB: 2048, Type: "PAPER"},
	}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		mapSpecOf(specs),
		map[string]NodeClient{"na-1": cn},
	)
	// Install a draining check that marks na-1 as draining.
	r.SetDrainingCheck(func(nodeID string) bool { return nodeID == "na-1" })

	err := r.StartAsync(context.Background(), "srv1")
	if err == nil {
		t.Fatal("StartAsync should return an error when node is draining")
	}
	if startCalled {
		t.Fatal("StartAsyncSpec must NOT be called when the owning node is draining")
	}
}

// TestEnsureRunningAndRestartRefusedWhenNodeDraining: the drain-vs-wake guard
// must cover EVERY container-start path, not just StartAsync — the real
// wake-on-join path routes through EnsureRunning.
func TestEnsureRunningAndRestartRefusedWhenNodeDraining(t *testing.T) {
	specs := map[string]store.Server{
		"srv1": {ID: "srv1", RamMB: 2048, Type: "PAPER"},
	}
	newR := func() *Router {
		return NewRouter(
			func(id string) (string, bool) { return "na-1", true },
			mapSpecOf(specs),
			map[string]NodeClient{"na-1": &captureNode{}},
		)
	}

	// Draining → both start paths refuse (captureNode.EnsureRunning/RestartSpec
	// return nil, so a non-nil error proves the node was never reached).
	r := newR()
	r.SetDrainingCheck(func(nodeID string) bool { return nodeID == "na-1" })
	if _, err := r.EnsureRunning(context.Background(), "srv1"); err == nil {
		t.Fatal("EnsureRunning must refuse when the owning node is draining")
	}
	if err := r.Restart(context.Background(), "srv1"); err == nil {
		t.Fatal("Restart must refuse when the owning node is draining")
	}

	// Not draining → both proceed (control: the guard is the cause above).
	r2 := newR()
	r2.SetDrainingCheck(func(nodeID string) bool { return false })
	if _, err := r2.EnsureRunning(context.Background(), "srv1"); err != nil {
		t.Fatalf("EnsureRunning should proceed when not draining: %v", err)
	}
	if err := r2.Restart(context.Background(), "srv1"); err != nil {
		t.Fatalf("Restart should proceed when not draining: %v", err)
	}
}

func TestRouterStartAsyncUnknownSpec(t *testing.T) {
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf, // always returns false
		map[string]NodeClient{"na-1": &captureNode{}},
	)
	if err := r.StartAsync(context.Background(), "s1"); err != ErrUnknownNode {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

func TestRouterProvisionRoutesByNodeID(t *testing.T) {
	fp := &fakeProv{addr: "10.0.0.1:25565"}
	fc := &fakeCtrl{}
	r := NewRouter(
		func(string) (string, bool) { return "", false }, // not used for Provision
		emptySpecOf,
		map[string]NodeClient{"eu-1": NewLocalNode(fc, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())},
	)
	srv := store.Server{ID: "s1", NodeID: "eu-1", RamMB: 2048}
	addr, err := r.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if addr != "10.0.0.1:25565" {
		t.Fatalf("addr = %q, want 10.0.0.1:25565", addr)
	}
	if fp.provisioned != "s1" {
		t.Fatalf("provisioned = %q, want s1", fp.provisioned)
	}
	if fp.provisionedFresh != "" {
		t.Fatalf("Router.Provision reached the fresh path (%q): re-provision and moves must keep their data dir", fp.provisionedFresh)
	}
}

// Router.ProvisionFresh is CreateServer's route: by srv.NodeID, like
// Provision, but onto the node's fresh path.
func TestRouterProvisionFreshRoutesByNodeIDToTheFreshPath(t *testing.T) {
	fp := &fakeProv{addr: "10.0.0.1:25565"}
	r := NewRouter(
		func(string) (string, bool) { return "", false }, // not used: routed by srv.NodeID
		emptySpecOf,
		map[string]NodeClient{"eu-1": NewLocalNode(&fakeCtrl{}, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir())},
	)
	addr, err := r.ProvisionFresh(context.Background(), store.Server{ID: "s1", NodeID: "eu-1", RamMB: 2048}, nil)
	if err != nil {
		t.Fatalf("ProvisionFresh: %v", err)
	}
	if addr != "10.0.0.1:25565" {
		t.Fatalf("addr = %q, want 10.0.0.1:25565", addr)
	}
	if fp.provisionedFresh != "s1" || fp.provisioned != "" {
		t.Fatalf("fresh=%q plain=%q, want the fresh path only", fp.provisionedFresh, fp.provisioned)
	}
	if _, err := r.ProvisionFresh(context.Background(), store.Server{ID: "s2", NodeID: "nope"}, nil); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("unknown node: err = %v, want ErrUnknownNode", err)
	}
}

// --- New tests: Task 3 ---

func TestRouterReadFileRoutesByNode(t *testing.T) {
	ff := &fakeFiles{}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, ff, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	content, truncated, err := r.ReadFile(context.Background(), "s1", "server.properties")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if truncated {
		t.Fatal("truncated should be false")
	}
	if string(content) != "content" {
		t.Fatalf("content = %q, want content", string(content))
	}
}

func TestRouterReadFileUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	_, _, err := r.ReadFile(context.Background(), "s1", "file.txt")
	if err != ErrUnknownNode {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

func TestRouterListFilesRoutesByNode(t *testing.T) {
	ff := &fakeFiles{entries: []FileEntry{{Name: "world", IsDir: true}}}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, ff, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	entries, err := r.ListFiles(context.Background(), "s1", "")
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "world" {
		t.Fatalf("entries = %+v, want [{world true 0}]", entries)
	}
}

// TestRouterGetServerBuildRoutesByNode verifies the Router resolves the
// owning node and delegates GetServerBuild to it, the same pattern as
// ListFiles/ReadFile above.
func TestRouterGetServerBuildRoutesByNode(t *testing.T) {
	fp := &fakeProv{installedBuild: "132", installedJar: "/data/paper-1.21.11-132.jar"}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, fp, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	got, err := r.GetServerBuild(context.Background(), store.Server{ID: "s1"})
	if err != nil {
		t.Fatalf("GetServerBuild: %v", err)
	}
	if got.Build != "132" || got.Jar != "/data/paper-1.21.11-132.jar" {
		t.Fatalf("got %+v, want {132 /data/paper-1.21.11-132.jar}", got)
	}
}

func TestRouterGetServerBuildUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	if _, err := r.GetServerBuild(context.Background(), store.Server{ID: "s1"}); err != ErrUnknownNode {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

func TestRouterRunCommandRoutesByNode(t *testing.T) {
	fc := &fakeConsole{out: "players: 3"}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, fc, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	out, err := r.RunCommand(context.Background(), "s1", "list")
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if out != "players: 3" {
		t.Fatalf("out = %q, want players: 3", out)
	}
}

// TestRouterRunConsoleCommandRoutesByNode mirrors
// TestRouterRunCommandRoutesByNode: Router.RunConsoleCommand resolves the
// owning node and delegates, surfacing both the output and the delivery the
// local node reports.
func TestRouterRunConsoleCommandRoutesByNode(t *testing.T) {
	fc := &fakeConsole{out: "players: 3", pipeErr: lifecycle.ErrConsoleUnsupported}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, fc, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	out, delivery, err := r.RunConsoleCommand(context.Background(), "s1", "list")
	if err != nil {
		t.Fatalf("RunConsoleCommand: %v", err)
	}
	if out != "players: 3" {
		t.Fatalf("out = %q, want players: 3", out)
	}
	if delivery != DeliveryRCON {
		t.Fatalf("delivery = %q, want %q", delivery, DeliveryRCON)
	}
}

func TestRouterServerLogsPassthroughToLocalNode(t *testing.T) {
	// Verify Router.ServerLogs routes to the owning node and the localNode
	// returns (nil, cursor, true, nil) when logs dep is nil (the default for
	// these tests which pass nil as the LocalLogs arg).
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	lines, newCursor, missing, err := r.ServerLogs(context.Background(), "s1", "ts0", 50)
	if err != nil {
		t.Fatalf("ServerLogs: %v", err)
	}
	if len(lines) != 0 {
		t.Fatalf("lines = %v, want []", lines)
	}
	if newCursor != "ts0" {
		t.Fatalf("cursor = %q, want ts0", newCursor)
	}
	if !missing {
		t.Fatalf("missing = false, want true (nil logs dep returns missing=true)")
	}
}

func TestRouterCreateBackupRoutesByNode(t *testing.T) {
	fb := &fakeBackups{}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	meta, err := r.CreateBackup(context.Background(), "s1", "scheduled")
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if meta.ID != "bk1" {
		t.Fatalf("meta.ID = %q, want bk1", meta.ID)
	}
	if fb.createdKind != "scheduled" {
		t.Fatalf("the node saw kind %q, want scheduled", fb.createdKind)
	}
}

// TestRouterCreateTransferSnapshotRoutesByNode: the Router-level counterpart
// to CreateBackup, but for the node-rebalance transfer primitive (task-6
// review IMPORTANT finding 4) — must route to the current owning node's
// CreateTransferSnapshot, not CreateBackup.
func TestRouterCreateTransferSnapshotRoutesByNode(t *testing.T) {
	fb := &fakeBackups{}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	meta, err := r.CreateTransferSnapshot(context.Background(), "s1")
	if err != nil {
		t.Fatalf("CreateTransferSnapshot: %v", err)
	}
	if meta.ID != "bk1" {
		t.Fatalf("meta.ID = %q, want bk1", meta.ID)
	}
	if fb.created != "s1" {
		t.Fatalf("expected the underlying local CreateBackup to be reached with s1, got %q", fb.created)
	}
}

// TestRouterDeleteTransferSnapshotOnNodeReachesTheNamedNode is task-7 review
// IMPORTANT finding 1's Router-level counterpart to
// TestRouterCreateTransferSnapshotRoutesByNode: the delete must reach the named
// node's DeleteTransferSnapshot (which on the local leg reaches
// LocalBackupManager.DeleteFile), not DeleteBackup — and the NAMED node, even
// while the registry resolves the server elsewhere: a failed flip can have
// moved the routing to the target while the snapshot sits on the source
// (orphan-guard review 2).
func TestRouterDeleteTransferSnapshotOnNodeReachesTheNamedNode(t *testing.T) {
	source, target := &fakeBackups{}, &fakeBackups{}
	r := NewRouter(
		func(id string) (string, bool) { return "na-2", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, source, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
			"na-2": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, target, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	if err := r.DeleteTransferSnapshotOnNode(context.Background(), "na-1", "s1", "bk1"); err != nil {
		t.Fatalf("DeleteTransferSnapshotOnNode: %v", err)
	}
	if source.deletedFileServerID != "s1" || source.deletedFileBackupID != "bk1" {
		t.Fatalf("expected the named node's local DeleteFile to be reached with (s1, bk1), got (%q, %q)", source.deletedFileServerID, source.deletedFileBackupID)
	}
	if target.deletedFileServerID != "" {
		t.Fatalf("the delete reached the node the registry resolves (%q), not the named one", target.deletedFileServerID)
	}
	if source.deleted != "" {
		t.Fatalf("DeleteTransferSnapshotOnNode must NOT reach the store-backed DeleteBackup, got deleted=%q", source.deleted)
	}
	if err := r.DeleteTransferSnapshotOnNode(context.Background(), "na-9", "s1", "bk1"); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("an unregistered node must be ErrUnknownNode, got %v", err)
	}
}

// TestRouterDownloadTransferSnapshotRoutesByNode completes the trio: the
// node-addressed wrapper for the transfer snapshot's own download, which on
// the local leg must reach LocalBackupManager.OpenFile (store-free) and never
// Open. Bound to the store-dependent Router.DownloadBackup, this is the
// 2026-07-30 production 500.
func TestRouterDownloadTransferSnapshotRoutesByNode(t *testing.T) {
	fb := &fakeBackups{openFileContent: []byte("transfer-bytes")}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, fb, &fakeConsole{}, nil, &fakeInstaller{}, t.TempDir()),
		},
	)
	var buf bytes.Buffer
	if err := r.DownloadTransferSnapshot(context.Background(), "s1", "bk1", &buf); err != nil {
		t.Fatalf("DownloadTransferSnapshot: %v", err)
	}
	if fb.openFileServerID != "s1" || fb.openFileBackupID != "bk1" {
		t.Fatalf("expected the underlying local OpenFile to be reached with (s1, bk1), got (%q, %q)", fb.openFileServerID, fb.openFileBackupID)
	}
	if fb.openServerID != "" {
		t.Fatalf("DownloadTransferSnapshot must NOT reach the store-backed Open, got openServerID=%q", fb.openServerID)
	}
	if buf.String() != "transfer-bytes" {
		t.Fatalf("streamed = %q, want transfer-bytes", buf.String())
	}
}

func TestRouterBeginInstallResolvesSpec(t *testing.T) {
	fi := &fakeInstaller{}
	specs := map[string]store.Server{
		"s1": {ID: "s1", RamMB: 4096, ModpackRef: "create-fabric"},
	}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		mapSpecOf(specs),
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, fi, t.TempDir()),
		},
	)
	started, err := r.BeginInstall(context.Background(), "s1")
	if err != nil {
		t.Fatalf("BeginInstall: %v", err)
	}
	if !started {
		t.Fatal("BeginInstall should return true")
	}
	if fi.spec.ModpackRef != "create-fabric" {
		t.Fatalf("spec.ModpackRef = %q, want create-fabric", fi.spec.ModpackRef)
	}
}

func TestRouterBeginInstallUnknownSpec(t *testing.T) {
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{"na-1": &captureNode{}},
	)
	_, err := r.BeginInstall(context.Background(), "s1")
	if err != ErrUnknownNode {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

// TestRouterBeginInstallRefusedWhenMoving is task-6 review CRITICAL finding 1:
// BeginInstall used to reach the owning node's installer unconditionally.
// For a LOCAL node that happened to be covered anyway (main.go's
// installer.SetAdmit checks moveInflight.Moving), but for a REMOTE (agent)
// node nothing ever asked — Router.BeginInstall dialed straight through to
// clustersvc.NodeServer.BeginInstall, which calls the agent's own installer
// with no gate at all. Gating here, in the Router, closes BOTH paths with one
// check, before either NodeClient is ever reached — a SETUP_ONLY install must
// never write into a data dir mid-transfer to another node.
func TestRouterBeginInstallRefusedWhenMoving(t *testing.T) {
	fi := &fakeInstaller{}
	specs := map[string]store.Server{
		"s1": {ID: "s1", RamMB: 4096, ModpackRef: "create-fabric"},
	}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		mapSpecOf(specs),
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, fi, t.TempDir()),
		},
	)
	r.SetMovingCheck(func(serverID string) bool { return serverID == "s1" })

	_, err := r.BeginInstall(context.Background(), "s1")
	if err == nil {
		t.Fatal("BeginInstall must refuse while the server is moving")
	}
	if !errors.Is(err, lifecycle.ErrServerMoving) {
		t.Fatalf("err = %v, want errors.Is(err, lifecycle.ErrServerMoving)", err)
	}
	if fi.began {
		t.Fatal("the installer must NEVER be reached while the server is moving — that is the data-loss path this gate exists to close")
	}
}

// TestRouterBeginInstallProceedsWhenNotMoving: control — an unset or
// false-returning moving check must not block a legitimate install.
func TestRouterBeginInstallProceedsWhenNotMoving(t *testing.T) {
	fi := &fakeInstaller{}
	specs := map[string]store.Server{
		"s1": {ID: "s1", RamMB: 4096, ModpackRef: "create-fabric"},
	}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		mapSpecOf(specs),
		map[string]NodeClient{
			"na-1": NewLocalNode(&fakeCtrl{}, &fakeProv{}, &fakeFiles{}, &fakeBackups{}, &fakeConsole{}, nil, fi, t.TempDir()),
		},
	)
	r.SetMovingCheck(func(serverID string) bool { return false })

	started, err := r.BeginInstall(context.Background(), "s1")
	if err != nil {
		t.Fatalf("BeginInstall: %v", err)
	}
	if !started || !fi.began {
		t.Fatal("BeginInstall should proceed to the installer when the server is not moving")
	}
}

// captureNode is a NodeClient test double that records calls.
type captureNode struct {
	startAsync func(store.Server)
	// resetWorldSpec records the WHOLE spec: level-name decides which
	// directories get deleted, and dropping it deleted the wrong world.
	resetWorldSpec store.Server
	// async power ops (Task 4)
	hibernatedAsyncID string
	restartAsyncSpec  store.Server
	// streaming
	downloadContent     []byte
	downloadFileContent []byte
	importedData        []byte
	uploadedData        []byte
	// mutation recording (Task 5)
	renameFrom, renameTo string
	mkdirPath            string
	copyMax              int64
	// extractArchiveRel/extractDestRel/extractCapBytes/extractMaxEntries record
	// ExtractArchive's args; extractRes/extractErr are what it returns (Task 4).
	extractArchiveRel string
	extractDestRel    string
	extractCapBytes   int64
	extractMaxEntries int
	extractRes        backup.Extracted
	extractErr        error
	// DB provisioning recording (Task 5)
	createDBServerID string
	createDBName     string
	createDBUser     string
	createDBPassword string
	dropDBServerID   string
	dropDBName       string
	dropDBUser       string
	rotateServerID   string
	rotateDBUser     string
	rotatePassword   string
	// deprovisionKeepBackupID records the id passed to DeprovisionKeepBackupID
	// (Task B5 review fix).
	deprovisionKeepBackupID string
	// deprovisioned counts how many times DeprovisionID was called.
	deprovisioned int
	// serverBuild is the canned response for GetServerBuild (Task 5).
	serverBuild ServerBuild
	// statResult/statPath record StatPath's canned response and the path it
	// was called with (Task 3).
	statResult StatResult
	statPath   string
	// ImportBackup recording (Task 3): the id/backupID it was called with, and
	// the bytes read off the stream.
	importedBackupServerID string
	importedBackupID       string
	importedBackupData     []byte
	// calls records every node call that a data-mutating Router method makes,
	// so the move gate's tests (router_moving_test.go) can assert the node was
	// never reached at all — not merely that an error came back.
	calls []string
	// cleared records the id ClearID was called with (orphan-guard review, M-3).
	cleared string
}

func (c *captureNode) mark(op string) { c.calls = append(c.calls, op) }

func (c *captureNode) ClearID(_ context.Context, id string) error {
	c.mark("Clear")
	c.cleared = id
	return nil
}

func (c *captureNode) EnsureRunning(_ context.Context, _ string) (string, error) {
	return "", nil
}
func (c *captureNode) StartAsyncSpec(_ context.Context, spec store.Server) error {
	if c.startAsync != nil {
		c.startAsync(spec)
	}
	return nil
}
func (c *captureNode) HibernateID(_ context.Context, _ string) error       { return nil }
func (c *captureNode) RestartSpec(_ context.Context, _ store.Server) error { return nil }
func (c *captureNode) HibernateAsyncID(_ context.Context, id string) error {
	c.hibernatedAsyncID = id
	return nil
}
func (c *captureNode) RestartAsyncSpec(_ context.Context, spec store.Server) error {
	c.restartAsyncSpec = spec
	return nil
}
func (c *captureNode) ProvisionSpec(_ context.Context, srv store.Server, _ []int) (string, error) {
	return "127.0.0.1:25600", nil
}
func (c *captureNode) ProvisionFreshSpec(_ context.Context, srv store.Server, _ []int) (string, error) {
	c.mark("ProvisionFresh")
	return "127.0.0.1:25600", nil
}
func (c *captureNode) DeprovisionID(_ context.Context, _ string) error {
	// Marked as well as counted: router_moving_test.go's table asserts the
	// node method BY NAME, which is what catches a Router method silently
	// routed to the wrong NodeClient call.
	c.mark("Deprovision")
	c.deprovisioned++
	return nil
}
func (c *captureNode) DeprovisionKeepBackupID(_ context.Context, id string) error {
	c.deprovisionKeepBackupID = id
	return nil
}
func (c *captureNode) RenameServer(context.Context, string, string) error { return nil }
func (c *captureNode) CapacitySnapshot(context.Context) (lifecycle.CapacitySnapshot, error) {
	return lifecycle.CapacitySnapshot{}, nil
}
func (c *captureNode) ListFiles(_ context.Context, _, _ string) ([]FileEntry, error) { return nil, nil }
func (c *captureNode) ReadFile(_ context.Context, _, _ string) ([]byte, bool, error) {
	return nil, false, nil
}
func (c *captureNode) WriteFile(_ context.Context, _, _ string, _ []byte) error {
	c.mark("WriteFile")
	return nil
}
func (c *captureNode) CreateFile(_ context.Context, _, _ string, _ []byte) error {
	c.mark("CreateFile")
	return nil
}
func (c *captureNode) DeleteFile(_ context.Context, _, _ string) error {
	c.mark("DeleteFile")
	return nil
}
func (c *captureNode) RunCommand(_ context.Context, _, _ string) (string, error) { return "", nil }
func (c *captureNode) RunConsoleCommand(_ context.Context, _, _ string) (string, string, error) {
	return "", "", nil
}
func (c *captureNode) ServerLogs(_ context.Context, _, cursor string, _ int) ([]string, string, bool, error) {
	return nil, cursor, false, nil
}
func (c *captureNode) ResetWorld(_ context.Context, spec store.Server) error {
	c.mark("ResetWorld")
	c.resetWorldSpec = spec
	return nil
}
func (c *captureNode) BeginInstall(_ context.Context, _ store.Server) (bool, error) { return true, nil }
func (c *captureNode) DirSizeMB(_ context.Context, _ string) (int64, bool, error) {
	return 0, false, nil
}
func (c *captureNode) Diagnose(_ context.Context, _ string, _ bool) (diagnose.Snapshot, error) {
	c.mark("Diagnose")
	return diagnose.Snapshot{}, nil
}
func (c *captureNode) StatPath(_ context.Context, _, path string) (StatResult, error) {
	c.statPath = path
	return c.statResult, nil
}
func (c *captureNode) CreateBackup(_ context.Context, _, _ string) (BackupMeta, error) {
	c.mark("CreateBackup")
	return BackupMeta{}, nil
}
func (c *captureNode) CreateTransferSnapshot(_ context.Context, _ string) (BackupMeta, error) {
	return BackupMeta{}, nil
}
func (c *captureNode) ListBackups(_ context.Context, _ string) ([]BackupMeta, error) { return nil, nil }
func (c *captureNode) RestoreBackup(_ context.Context, _, _ string) error {
	c.mark("RestoreBackup")
	return nil
}
func (c *captureNode) DeleteBackup(_ context.Context, _, _ string) error           { return nil }
func (c *captureNode) DeleteTransferSnapshot(_ context.Context, _, _ string) error { return nil }
func (c *captureNode) DownloadBackup(_ context.Context, _, _ string, w io.Writer) error {
	_, err := w.Write(c.downloadContent)
	return err
}
func (c *captureNode) DownloadTransferSnapshot(_ context.Context, _, _ string, w io.Writer) error {
	_, err := w.Write(c.downloadContent)
	return err
}
func (c *captureNode) DownloadFile(_ context.Context, _, _ string, w io.Writer) error {
	_, err := w.Write(c.downloadFileContent)
	return err
}
func (c *captureNode) ImportWorld(_ context.Context, _ string, r io.Reader) error {
	c.mark("ImportWorld")
	data, err := io.ReadAll(r)
	c.importedData = data
	return err
}
func (c *captureNode) StageWorldImport(_ context.Context, _ string, r io.Reader) error {
	c.mark("StageWorldImport")
	data, err := io.ReadAll(r)
	c.importedData = data
	return err
}
func (c *captureNode) CommitWorldImport(_ context.Context, _ string) error {
	c.mark("CommitWorldImport")
	return nil
}
func (c *captureNode) DiscardWorldImport(_ context.Context, _ string) error {
	c.mark("DiscardWorldImport")
	return nil
}
func (c *captureNode) ImportServerData(_ context.Context, _ string, r io.Reader) error {
	data, err := io.ReadAll(r)
	c.importedData = data
	return err
}
func (c *captureNode) ImportBackup(_ context.Context, serverID, backupID string, r io.Reader) error {
	data, err := io.ReadAll(r)
	c.importedBackupServerID = serverID
	c.importedBackupID = backupID
	c.importedBackupData = data
	return err
}
func (c *captureNode) UploadMod(_ context.Context, _, _ string, r io.Reader, _, _ int64) error {
	c.mark("UploadMod")
	data, err := io.ReadAll(r)
	c.uploadedData = data
	return err
}
func (c *captureNode) RenamePath(_ context.Context, _, from, to string) error {
	c.mark("RenamePath")
	c.renameFrom, c.renameTo = from, to
	return nil
}
func (c *captureNode) Mkdir(_ context.Context, _, path string) error {
	c.mark("Mkdir")
	c.mkdirPath = path
	return nil
}
func (c *captureNode) CopyPath(_ context.Context, _, _, _ string, maxBytes int64) (int64, error) {
	c.mark("CopyPath")
	c.copyMax = maxBytes
	return 0, nil
}
func (c *captureNode) ExtractArchive(_ context.Context, _, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	c.mark("ExtractArchive")
	c.extractArchiveRel, c.extractDestRel = archiveRel, destRel
	c.extractCapBytes, c.extractMaxEntries = capBytes, maxEntries
	return c.extractRes, c.extractErr
}
func (c *captureNode) CreateDatabase(_ context.Context, serverID, dbName, dbUser, password string) (string, int32, error) {
	c.createDBServerID = serverID
	c.createDBName = dbName
	c.createDBUser = dbUser
	c.createDBPassword = password
	return "db.local", 3306, nil
}
func (c *captureNode) DropDatabase(_ context.Context, serverID, dbName, dbUser string) error {
	c.dropDBServerID = serverID
	c.dropDBName = dbName
	c.dropDBUser = dbUser
	return nil
}
func (c *captureNode) RotateDatabasePassword(_ context.Context, serverID, dbUser, password string) error {
	c.rotateServerID = serverID
	c.rotateDBUser = dbUser
	c.rotatePassword = password
	return nil
}
func (c *captureNode) GetServerBuild(_ context.Context, _ store.Server) (ServerBuild, error) {
	return c.serverBuild, nil
}

// --- Task 5: Router mutation methods ---

func TestRouterMutationsRouteToNode(t *testing.T) {
	nc := &captureNode{}
	r := &Router{
		nodeOf: func(string) (string, bool) { return "n1", true },
		nodes:  map[string]NodeClient{"n1": nc},
	}
	ctx := context.Background()
	if err := r.RenamePath(ctx, "s1", "a", "b"); err != nil {
		t.Fatal(err)
	}
	if err := r.Mkdir(ctx, "s1", "d"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.CopyPath(ctx, "s1", "a", "c", 50); err != nil {
		t.Fatal(err)
	}
	if nc.renameFrom != "a" || nc.renameTo != "b" || nc.mkdirPath != "d" || nc.copyMax != 50 {
		t.Fatalf("routing: %+v", nc)
	}
	// Unknown node propagates.
	r2 := &Router{nodeOf: func(string) (string, bool) { return "ghost", true }, nodes: map[string]NodeClient{}}
	if err := r2.Mkdir(ctx, "s1", "d"); err != ErrUnknownNode {
		t.Fatalf("unknown node: %v", err)
	}
}

// TestRouterExtractArchiveRoutesByNode proves Router.ExtractArchive's
// arguments (archiveRel, destRel, capBytes, maxEntries) survive routing to
// the owning NodeClient, and its return value comes back unchanged. The
// mutatingRouterOps table only proves the move-gate; nothing before this test
// asserted the args or return value actually made it through Router itself
// (Task 4 review).
func TestRouterExtractArchiveRoutesByNode(t *testing.T) {
	cn := &captureNode{extractRes: backup.Extracted{Files: 3, Dirs: 2, Bytes: 99}}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{"na-1": cn},
	)
	res, err := r.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 5<<20, 1000)
	if err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	if cn.extractArchiveRel != "plugins/a.tar.gz" || cn.extractDestRel != "plugins" {
		t.Fatalf("routing: archiveRel/destRel = %q/%q, want plugins/a.tar.gz/plugins", cn.extractArchiveRel, cn.extractDestRel)
	}
	if cn.extractCapBytes != 5<<20 || cn.extractMaxEntries != 1000 {
		t.Fatalf("routing: capBytes/maxEntries = %d/%d, want %d/1000", cn.extractCapBytes, cn.extractMaxEntries, 5<<20)
	}
	if res != cn.extractRes {
		t.Fatalf("res = %+v, want %+v (the node's canned return)", res, cn.extractRes)
	}
}

func TestRouterExtractArchiveUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	if _, err := r.ExtractArchive(context.Background(), "s1", "a", "b", 1, 1); err != ErrUnknownNode {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

// --- Task 4: streaming Router methods ---

func TestRouterDownloadBackupRoutesByNode(t *testing.T) {
	cn := &captureNode{downloadContent: []byte("backup-content")}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{"na-1": cn},
	)
	var buf bytes.Buffer
	if err := r.DownloadBackup(context.Background(), "s1", "bk1", &buf); err != nil {
		t.Fatalf("DownloadBackup: %v", err)
	}
	if buf.String() != "backup-content" {
		t.Fatalf("got %q, want backup-content", buf.String())
	}
}

func TestRouterDownloadBackupUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	var buf bytes.Buffer
	if err := r.DownloadBackup(context.Background(), "s1", "bk1", &buf); err != ErrUnknownNode {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

func TestRouterImportWorldRoutesByNode(t *testing.T) {
	cn := &captureNode{}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{"na-1": cn},
	)
	payload := "world-data"
	if err := r.ImportWorld(context.Background(), "s1", strings.NewReader(payload)); err != nil {
		t.Fatalf("ImportWorld: %v", err)
	}
	if string(cn.importedData) != payload {
		t.Fatalf("importedData = %q, want %q", string(cn.importedData), payload)
	}
}

func TestRouterUploadModRoutesByNode(t *testing.T) {
	cn := &captureNode{}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{"na-1": cn},
	)
	payload := "jar-bytes"
	if err := r.UploadMod(context.Background(), "s1", "plugins/test.jar", strings.NewReader(payload), 1024, int64(len(payload))); err != nil {
		t.Fatalf("UploadMod: %v", err)
	}
	if string(cn.uploadedData) != payload {
		t.Fatalf("uploadedData = %q, want %q", string(cn.uploadedData), payload)
	}
}

// --- Task 6: Router.DownloadFile ---

func TestRouterDownloadFileRoutesToNode(t *testing.T) {
	want := []byte("routed file bytes")
	cn := &captureNode{downloadFileContent: want}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{"na-1": cn},
	)
	var buf bytes.Buffer
	if err := r.DownloadFile(context.Background(), "s1", "logs/latest.log", &buf); err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("got %q, want %q", buf.Bytes(), want)
	}
}

func TestRouterDownloadFileUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	var buf bytes.Buffer
	if err := r.DownloadFile(context.Background(), "s1", "file.txt", &buf); err != ErrUnknownNode {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

// --- Task 5: DB provisioning Router methods ---

func TestRouterCreateDatabaseRoutesToNode(t *testing.T) {
	cn := &captureNode{}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{"na-1": cn},
	)
	host, port, err := r.CreateDatabase(context.Background(), "s1", "mcdb_s1", "mcuser_s1", "secret")
	if err != nil {
		t.Fatalf("CreateDatabase: %v", err)
	}
	if host != "db.local" || port != 3306 {
		t.Fatalf("CreateDatabase returned host=%q port=%d, want db.local:3306", host, port)
	}
	if cn.createDBServerID != "s1" || cn.createDBName != "mcdb_s1" || cn.createDBUser != "mcuser_s1" || cn.createDBPassword != "secret" {
		t.Fatalf("captureNode args: serverID=%q dbName=%q dbUser=%q password=%q",
			cn.createDBServerID, cn.createDBName, cn.createDBUser, cn.createDBPassword)
	}
}

func TestRouterCreateDatabaseUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	_, _, err := r.CreateDatabase(context.Background(), "s1", "mcdb_s1", "mcuser_s1", "secret")
	if err != ErrUnknownNode {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
}

func TestRouterRemoveNode(t *testing.T) {
	r := NewRouter(
		func(string) (string, bool) { return "n1", true },
		emptySpecOf,
		map[string]NodeClient{"n1": &captureNode{}},
	)
	if _, ok := r.Nodes()["n1"]; !ok {
		t.Fatal("n1 should be present before removal")
	}
	r.RemoveNode("n1")
	if _, ok := r.Nodes()["n1"]; ok {
		t.Fatal("n1 should be gone after RemoveNode")
	}
	// Removing a non-existent node is a safe no-op.
	r.RemoveNode("does-not-exist")
}

// TestRouterConcurrent verifies that concurrent AddNode writes and clientFor
// reads on Router.nodes do not trigger the race detector. Prior to the
// RWMutex fix, -race would report a data race here.
func TestRouterConcurrent(t *testing.T) {
	// Seed one node so clientFor has something to read from iteration 0.
	seed := &captureNode{}
	r := NewRouter(
		func(id string) (string, bool) { return "na-1", true },
		emptySpecOf,
		map[string]NodeClient{"na-1": seed},
	)

	const iters = 1000
	var wg sync.WaitGroup
	wg.Add(2)

	// Writer: calls AddNode concurrently.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			r.AddNode("na-1", &captureNode{})
		}
	}()

	// Reader: calls clientFor (via EnsureRunning) concurrently.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			_, _ = r.EnsureRunning(context.Background(), "s1")
		}
	}()

	wg.Wait()
}

func TestImportServerDataToNodeUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "ghost", true }, emptySpecOf, map[string]NodeClient{})
	err := r.ImportServerDataToNode(context.Background(), "nope", "srv1", strings.NewReader("x"))
	if err == nil {
		t.Fatal("expected error for unknown node")
	}
}

// Уборка источника обязана идти на ЯВНО указанную ноду. Если бы она шла по
// serverID, то после флипа ноды снесла бы свежеприехавшие данные на цели.
func TestDeprovisionOnNodeHitsNamedNodeNotOwner(t *testing.T) {
	owner := &captureNode{}  // нода, на которую сервер уже переселён
	source := &captureNode{} // нода-источник, которую и надо почистить
	r := NewRouter(
		func(string) (string, bool) { return "na-2", true }, // владелец = na-2
		nil,
		map[string]NodeClient{"na-1": source, "na-2": owner},
	)
	if err := r.DeprovisionOnNode(context.Background(), "na-1", "s1"); err != nil {
		t.Fatalf("DeprovisionOnNode: %v", err)
	}
	if owner.deprovisioned != 0 {
		t.Fatal("owner node must NOT be touched — that is the data-loss bug")
	}
	if source.deprovisioned != 1 {
		t.Fatalf("source node must be deprovisioned once, got %d", source.deprovisioned)
	}
}

func TestDeprovisionOnNodeUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "na-1", true }, nil, map[string]NodeClient{})
	if err := r.DeprovisionOnNode(context.Background(), "na-9", "s1"); err == nil {
		t.Fatal("want error for unknown node")
	}
}

// A server move must carry backup archives onto the NAMED destination node,
// not wherever the server is currently believed to live — the row's owner
// (specOf/clientFor) hasn't flipped yet mid-move, so routing by ownership
// would stream the archive to the wrong box.
func TestImportBackupToNodeHitsNamedNodeNotOwner(t *testing.T) {
	owner := &captureNode{}  // where the server currently "lives" per specOf
	target := &captureNode{} // the node the archive must actually land on
	r := NewRouter(
		func(string) (string, bool) { return "na-1", true }, // owner = na-1
		nil,
		map[string]NodeClient{"na-1": owner, "na-2": target},
	)
	payload := []byte("backup-archive-bytes")
	err := r.ImportBackupToNode(context.Background(), "na-2", "s1", "bk1", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatalf("ImportBackupToNode: %v", err)
	}
	if owner.importedBackupData != nil {
		t.Fatal("owner node must NOT receive the archive")
	}
	if target.importedBackupServerID != "s1" || target.importedBackupID != "bk1" {
		t.Fatalf("target got serverID=%q backupID=%q, want s1/bk1", target.importedBackupServerID, target.importedBackupID)
	}
	if string(target.importedBackupData) != string(payload) {
		t.Fatalf("target archive content = %q, want %q", target.importedBackupData, payload)
	}
}

func TestImportBackupToNodeUnknownNode(t *testing.T) {
	r := NewRouter(func(string) (string, bool) { return "na-1", true }, nil, map[string]NodeClient{})
	err := r.ImportBackupToNode(context.Background(), "nope", "s1", "bk1", strings.NewReader("x"))
	if err == nil {
		t.Fatal("want error for unknown node")
	}
}
