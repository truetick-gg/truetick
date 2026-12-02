package api

import (
	"context"
	"os"
	"testing"

	"mchost/internal/files"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// auditWiringSvc builds a Service with both an AuditStore and the given router
// wired in, so that handler audit calls are captured.
func auditWiringSvc(fc *fakeCache, r RouterPort, as AuditStore) *Service {
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{},
		nil, &fakeAdmin{}, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "", nil, 0, r)
	if as != nil {
		svc.SetAuditStore(as)
	}
	return svc
}

// TestAuditWiringSetActiveWorld verifies that SetActiveWorld records
// world.set_active with the world name as detail.
func TestAuditWiringSetActiveWorld(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	as := &fakeAuditStore{}

	// worldsRouter that reports world_nether as a valid world dir.
	fr := &worldsRouter{}
	fr.readFile = func(_ context.Context, _ string, path string) ([]byte, bool, error) {
		if path == "world_nether/level.dat" {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}

	svc := auditWiringSvc(fc, fr, as)

	_, err := svc.SetActiveWorld(ownerCtx("acct"), &pb.SetActiveWorldRequest{Id: "s1", Name: "world_nether"})
	if err != nil {
		t.Fatalf("SetActiveWorld: %v", err)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("want 1 audit entry, got %d", len(as.inserted))
	}
	e := as.inserted[0]
	if e.ServerID != "s1" {
		t.Errorf("ServerID = %q, want s1", e.ServerID)
	}
	if e.Action != "world.set_active" {
		t.Errorf("Action = %q, want world.set_active", e.Action)
	}
	if e.Detail != "world_nether" {
		t.Errorf("Detail = %q, want world_nether", e.Detail)
	}
}

// TestAuditWiringSetWhitelistEntryAdd verifies that SetWhitelistEntry(allowed=true)
// on a sleeping server records players.whitelist_add with the player name as detail.
// Uses offline mode so the resolver skips Mojang and generates a stable offline UUID.
func TestAuditWiringSetWhitelistEntryAdd(t *testing.T) {
	fc := newFakeCache()
	fc.m["s1"] = store.Server{
		ID:        "s1",
		AccountID: "acct",
		State:     "hibernated",
		Properties: map[string]string{
			"online-mode": "false", // offline mode: resolver skips Mojang lookup
		},
	}

	as := &fakeAuditStore{}

	fr := &playersRouter{}
	// whitelist.json missing → empty list (fine for upsert)
	fr.readFile = func(_ context.Context, _ string, path string) ([]byte, bool, error) {
		return nil, false, os.ErrNotExist
	}
	fr.writeFile = func(_ context.Context, _, _ string, _ []byte) error {
		return nil
	}

	svc := auditWiringSvc(fc, fr, as)

	_, err := svc.SetWhitelistEntry(ownerCtx("acct"), &pb.SetWhitelistEntryRequest{
		Id:      "s1",
		Name:    "Notch",
		Allowed: true,
	})
	if err != nil {
		t.Fatalf("SetWhitelistEntry: %v", err)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("want 1 audit entry, got %d", len(as.inserted))
	}
	e := as.inserted[0]
	if e.ServerID != "s1" {
		t.Errorf("ServerID = %q, want s1", e.ServerID)
	}
	if e.Action != "players.whitelist_add" {
		t.Errorf("Action = %q, want players.whitelist_add", e.Action)
	}
	if e.Detail != "Notch" {
		t.Errorf("Detail = %q, want Notch", e.Detail)
	}
}

// TestAuditWiringSetServerMotd verifies that SetServerMotd records
// settings.motd with an empty detail.
func TestAuditWiringSetServerMotd(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	as := &fakeAuditStore{}
	svc := auditWiringSvc(fc, &fakeRouter{}, as)

	_, err := svc.SetServerMotd(ownerCtx("acct"), &pb.SetServerMotdRequest{Id: "s1", Motd: "Hello world"})
	if err != nil {
		t.Fatalf("SetServerMotd: %v", err)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("want 1 audit entry, got %d", len(as.inserted))
	}
	e := as.inserted[0]
	if e.ServerID != "s1" {
		t.Errorf("ServerID = %q, want s1", e.ServerID)
	}
	if e.Action != "settings.motd" {
		t.Errorf("Action = %q, want settings.motd", e.Action)
	}
	if e.Detail != "" {
		t.Errorf("Detail = %q, want empty", e.Detail)
	}
}

// Удаление файла или папки — единственная операция панели, у которой нет
// отката: корзины нет, RemoveAll рекурсивен. До этой ветки она не оставляла
// в истории сервера ничего, при том что удаление БЭКАПА (backup.delete)
// пишется в аудит с самого начала.
func TestAuditWiringDeleteFile(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &fakeAuditStore{}
	svc := auditWiringSvc(fc, &filesRouter{}, as)

	if _, err := svc.DeleteFile(ownerCtx("acct"), &pb.DeleteFileRequest{Id: "s1", Path: "world"}); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(as.inserted))
	}
	if as.inserted[0].Action != "file.delete" || as.inserted[0].Detail != "world" {
		t.Fatalf("audit = %q/%q, want file.delete/world", as.inserted[0].Action, as.inserted[0].Detail)
	}
	if as.inserted[0].AccountID != "acct" {
		t.Fatalf("audit account = %q, want the server's owner", as.inserted[0].AccountID)
	}
}

// TestAuditWiringCreateFile: creating a file is one-shot structural creation
// exactly like Mkdir (which already audits file.mkdir), not a stream of
// events like WriteFile's editor Save (which deliberately does not audit —
// that volume would drown the timeline). After the panel gains "New File" and
// "New Folder" as adjacent toolbar buttons, only one of the two showing up in
// the owner's history would be a gap, not a design choice.
func TestAuditWiringCreateFile(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &fakeAuditStore{}
	svc := auditWiringSvc(fc, &filesRouter{}, as)

	if _, err := svc.CreateFile(ownerCtx("acct"), &pb.CreateFileRequest{Id: "s1", Path: "new.txt", Content: []byte("x")}); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(as.inserted))
	}
	if as.inserted[0].Action != "file.create" || as.inserted[0].Detail != "new.txt" {
		t.Fatalf("audit = %q/%q, want file.create/new.txt", as.inserted[0].Action, as.inserted[0].Detail)
	}
	if as.inserted[0].AccountID != "acct" {
		t.Fatalf("audit account = %q, want the server's owner", as.inserted[0].AccountID)
	}
}

// A refused create (destination already occupied) must leave NO audit trace
// — recording "file.create" for a file that was NOT created would be a false
// entry in the owner's own history, worse than the missing-entry gap this
// audit call exists to close.
func TestAuditWiringCreateFileNotRecordedOnFailure(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &fakeAuditStore{}
	fr := &filesRouter{createErr: files.ErrDestinationExists}
	svc := auditWiringSvc(fc, fr, as)

	if _, err := svc.CreateFile(ownerCtx("acct"), &pb.CreateFileRequest{Id: "s1", Path: "taken.txt", Content: []byte("x")}); err == nil {
		t.Fatal("CreateFile: want an error for an occupied path")
	}
	if len(as.inserted) != 0 {
		t.Fatalf("audit entries = %d, want 0 — nothing was created", len(as.inserted))
	}
}

// A failed delete must leave NO trace. An audit row for something that did not
// happen sends support looking for a deletion nobody performed.
func TestAuditWiringDeleteFileNotRecordedOnFailure(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &fakeAuditStore{}
	fr := &filesRouter{invalid: true} // makes the router return files.ErrInvalidPath
	svc := auditWiringSvc(fc, fr, as)

	if _, err := svc.DeleteFile(ownerCtx("acct"), &pb.DeleteFileRequest{Id: "s1", Path: "../etc"}); err == nil {
		t.Fatal("DeleteFile: want an error for a traversal path")
	}
	if len(as.inserted) != 0 {
		t.Fatalf("audit entries = %d, want 0 — nothing happened", len(as.inserted))
	}
}

func TestAuditWiringRenameAndCopyRecordBothPaths(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	// CopyPath enforces disk-quota headroom before it ever reaches the router
	// (files.go:263); auditWiringSvc never wires disk tiers, so a bare put()
	// leaves DiskQuotaMB/DiskUsageMB at zero and CopyPath would refuse with
	// FailedPrecondition before recordAudit is ever in play. Give the server an
	// explicit quota with headroom so the test exercises the audit wiring, not
	// the quota guard.
	srv := fc.m["s1"]
	srv.DiskQuotaMB = 100
	usage := int64(0)
	srv.DiskUsageMB = &usage
	fc.m["s1"] = srv
	as := &fakeAuditStore{}
	svc := auditWiringSvc(fc, &filesRouter{}, as)
	ctx := ownerCtx("acct")

	if _, err := svc.RenamePath(ctx, &pb.RenamePathRequest{Id: "s1", From: "a.yml", To: "b.yml"}); err != nil {
		t.Fatalf("RenamePath: %v", err)
	}
	if _, err := svc.CopyPath(ctx, &pb.CopyPathRequest{Id: "s1", From: "a.yml", To: "c.yml"}); err != nil {
		t.Fatalf("CopyPath: %v", err)
	}
	if len(as.inserted) != 2 {
		t.Fatalf("audit entries = %d, want 2", len(as.inserted))
	}
	// Both paths must be in the detail: "renamed a.yml" alone does not say
	// where it went, and a rename out of the way is how a file disappears.
	if as.inserted[0].Action != "file.rename" || as.inserted[0].Detail != "a.yml -> b.yml" {
		t.Fatalf("rename audit = %q/%q", as.inserted[0].Action, as.inserted[0].Detail)
	}
	if as.inserted[1].Action != "file.copy" || as.inserted[1].Detail != "a.yml -> c.yml" {
		t.Fatalf("copy audit = %q/%q", as.inserted[1].Action, as.inserted[1].Detail)
	}
}

// cancelingFilesRouter is a filesRouter whose delete SUCCEEDS and kills the
// caller's context on the way out — the shape of the real thing.
// cluster.localNode.DeleteFile never forwards ctx to files.Delete, so the
// os.RemoveAll runs to completion even after the panel's fetch has aborted on
// its client timeout: the handler gets nil back with ctx already Done().
type cancelingFilesRouter struct {
	filesRouter
	cancel context.CancelFunc
}

func (r *cancelingFilesRouter) DeleteFile(ctx context.Context, serverID, path string) error {
	if err := r.filesRouter.DeleteFile(ctx, serverID, path); err != nil {
		return err
	}
	r.cancel()
	return nil
}

// The audit row has to survive the caller's context dying mid-delete, which is
// exactly the case this branch exists for: a recursive delete of a large
// world/ is the one that outruns the client timeout, and it is the one nobody
// can undo. Handing that dead ctx to InsertAudit fails the pgx Exec instantly
// and recordAuditFor swallows it — the deletion happened, the row did not.
// Same bug class, same fix as internal/api/backups.go (see its auditCtx
// comment).
func TestAuditWiringDeleteFileAuditSurvivesCallerCancellation(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &fakeAuditStore{}
	ctx, cancel := context.WithCancel(ownerCtx("acct"))
	defer cancel()
	svc := auditWiringSvc(fc, &cancelingFilesRouter{cancel: cancel}, as)

	if _, err := svc.DeleteFile(ctx, &pb.DeleteFileRequest{Id: "s1", Path: "world"}); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("setup: the caller's context must be dead by the time the handler audits")
	}
	if as.lastCtx == nil {
		t.Fatal("InsertAudit was never called")
	}
	// lastCtxErrAtCall is snapshotted inside InsertAudit; reading lastCtx.Err()
	// here would report the state after the handler's own defers fired.
	if err := as.lastCtxErrAtCall; err != nil {
		t.Fatalf("InsertAudit ctx.Err() at call time = %v, want nil — the audit write needs a context detached from the caller (context.WithoutCancel + its own bound)", err)
	}
	if len(as.inserted) != 1 || as.inserted[0].Action != "file.delete" {
		t.Fatalf("audit rows = %+v, want exactly one file.delete — the delete happened, so the row must exist", as.inserted)
	}
}

// ResetServerWorld removes world, world_nether AND world_the_end
// (provision.ResetWorld) — a superset of deleting world/ through the file
// manager, behind a single panel button (web/components/ResetWorldButton.tsx) —
// and it recorded nothing at all. Predates this branch, but shipping "file
// mutations leave a trace" while the most destructive action leaves none makes
// that claim false the day it lands (whole-branch review, Finding 2).
//
// world.*, not file.*: the panel already has a World category, and
// world.set_active / world.delete already live under it.
func TestAuditWiringResetServerWorld(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &fakeAuditStore{}
	rr := &resetWorldRouter{}
	svc := auditWiringSvc(fc, rr, as)

	if _, err := svc.ResetServerWorld(ownerCtx("acct"), &pb.ResetServerWorldRequest{Id: "s1"}); err != nil {
		t.Fatalf("ResetServerWorld: %v", err)
	}
	if rr.resetWorldID != "s1" {
		t.Fatalf("setup: router ResetWorld was not called (id = %q)", rr.resetWorldID)
	}
	if len(as.inserted) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(as.inserted))
	}
	e := as.inserted[0]
	// The detail names the world the reset deleted (R-N4 B7a delta review):
	// the active world, "world" by default.
	if e.Action != "world.reset" || e.Detail != "world" {
		t.Fatalf("audit = %q/%q, want world.reset of \"world\"", e.Action, e.Detail)
	}
	if e.ServerID != "s1" || e.AccountID != "acct" {
		t.Fatalf("audit server/account = %q/%q, want s1/acct", e.ServerID, e.AccountID)
	}
}

// A reset refused because the server is running deleted nothing, so it must
// leave no trace — same rule as the failed delete above.
func TestAuditWiringResetServerWorldNotRecordedWhenRefused(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "running")
	as := &fakeAuditStore{}
	svc := auditWiringSvc(fc, &resetWorldRouter{}, as)

	if _, err := svc.ResetServerWorld(ownerCtx("acct"), &pb.ResetServerWorldRequest{Id: "s1"}); err == nil {
		t.Fatal("ResetServerWorld on a running server: want an error")
	}
	if len(as.inserted) != 0 {
		t.Fatalf("audit entries = %d, want 0 — nothing was deleted", len(as.inserted))
	}
}

// cancelingResetRouter succeeds and kills the caller's context on the way out.
// provision.ResetWorld takes `_ context.Context` and runs three os.RemoveAll —
// the worlds go regardless of what the caller's context is doing, so the audit
// write here needs the same detachment as DeleteFile's.
type cancelingResetRouter struct {
	fakeRouter
	cancel context.CancelFunc
}

func (r *cancelingResetRouter) ResetWorld(_ context.Context, _ string) error {
	r.cancel()
	return nil
}

func TestAuditWiringResetServerWorldAuditSurvivesCallerCancellation(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &fakeAuditStore{}
	ctx, cancel := context.WithCancel(ownerCtx("acct"))
	defer cancel()
	svc := auditWiringSvc(fc, &cancelingResetRouter{cancel: cancel}, as)

	if _, err := svc.ResetServerWorld(ctx, &pb.ResetServerWorldRequest{Id: "s1"}); err != nil {
		t.Fatalf("ResetServerWorld: %v", err)
	}
	if as.lastCtx == nil {
		t.Fatal("InsertAudit was never called")
	}
	if err := as.lastCtxErrAtCall; err != nil {
		t.Fatalf("InsertAudit ctx.Err() at call time = %v, want nil — the audit write must be detached from the caller's context", err)
	}
	if len(as.inserted) != 1 || as.inserted[0].Action != "world.reset" {
		t.Fatalf("audit rows = %+v, want exactly one world.reset — three world dirs are gone", as.inserted)
	}
}

// RemoveServerMod on an uploaded jar calls the same router.DeleteFile this
// branch just instrumented, reached through a different RPC: the customer's
// uploaded plugin leaves the data volume permanently and, before this, without
// a trace (whole-branch review, Finding 3). The catalog-sourced sources record
// too — dropping a mod changes what the server runs either way.
func TestAuditWiringRemoveServerMod(t *testing.T) {
	ctx := ownerCtx("acct")
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Type: "PAPER", State: "hibernated", AccountID: "acct"},
	}}
	fm := newFakeMods()
	dfr := &deleteFileRouter{}
	as := &fakeAuditStore{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, fm, &fakeBackupStore{},
		&fakeCatalog{}, &fakeAdmin{}, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "", nil, 0, dfr)
	svc.SetAuditStore(as)

	if err := fm.UpsertServerMod(ctx, store.ServerMod{ServerID: "s1", Source: "upload", ProjectID: "plugins/Foo.jar", Name: "Foo.jar"}); err != nil {
		t.Fatal(err)
	}
	if err := fm.UpsertServerMod(ctx, store.ServerMod{ServerID: "s1", Source: "modrinth", ProjectID: "worldedit", Name: "WorldEdit"}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.RemoveServerMod(ctx, &pb.RemoveServerModRequest{Id: "s1", Source: "upload", ProjectId: "plugins/Foo.jar"}); err != nil {
		t.Fatalf("RemoveServerMod(upload): %v", err)
	}
	if _, err := svc.RemoveServerMod(ctx, &pb.RemoveServerModRequest{Id: "s1", Source: "modrinth", ProjectId: "worldedit"}); err != nil {
		t.Fatalf("RemoveServerMod(modrinth): %v", err)
	}

	if len(as.inserted) != 2 {
		t.Fatalf("audit entries = %d, want 2", len(as.inserted))
	}
	// Source belongs in the detail: "worldedit" alone does not say whether a
	// catalog entry was dropped or a jar was deleted off the volume.
	if as.inserted[0].Action != "mods.remove" || as.inserted[0].Detail != "upload plugins/Foo.jar" {
		t.Fatalf("upload audit = %q/%q, want mods.remove/\"upload plugins/Foo.jar\"", as.inserted[0].Action, as.inserted[0].Detail)
	}
	if as.inserted[1].Action != "mods.remove" || as.inserted[1].Detail != "modrinth worldedit" {
		t.Fatalf("modrinth audit = %q/%q, want mods.remove/\"modrinth worldedit\"", as.inserted[1].Action, as.inserted[1].Detail)
	}
	if as.inserted[0].ServerID != "s1" || as.inserted[0].AccountID != "acct" {
		t.Fatalf("audit server/account = %q/%q, want s1/acct", as.inserted[0].ServerID, as.inserted[0].AccountID)
	}
}

func TestAuditWiringMkdir(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &fakeAuditStore{}
	svc := auditWiringSvc(fc, &filesRouter{}, as)

	if _, err := svc.Mkdir(ownerCtx("acct"), &pb.MkdirRequest{Id: "s1", Path: "plugins/new"}); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if len(as.inserted) != 1 || as.inserted[0].Action != "file.mkdir" || as.inserted[0].Detail != "plugins/new" {
		t.Fatalf("audit = %+v", as.inserted)
	}
}

// TestAuditWiringMkdirNotRecordedOnFailure is Mkdir's own instance of
// TestAuditWiringCreateFileNotRecordedOnFailure above: before whole-branch
// review I1 closed internal/files.FileStore.Mkdir's collision gap, Mkdir
// onto an existing folder returned nil (a silent no-op), so this exact call
// shape recorded a file.mkdir audit row for a folder that already existed —
// a false entry in the owner's own history, the same class the CreateFile
// test above guards against. Now that Mkdir refuses with
// files.ErrDestinationExists instead, the API layer's existing
// `if err != nil { return nil, s.fileErr(err) }` (before recordAuditDetached
// is ever reached) makes this pass with no additional wiring — this test
// pins that the store-level fix actually closes the audit gap too, not just
// the collision refusal.
func TestAuditWiringMkdirNotRecordedOnFailure(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &fakeAuditStore{}
	fr := &filesRouter{mkdirErr: files.ErrDestinationExists}
	svc := auditWiringSvc(fc, fr, as)

	if _, err := svc.Mkdir(ownerCtx("acct"), &pb.MkdirRequest{Id: "s1", Path: "plugins"}); err == nil {
		t.Fatal("Mkdir: want an error for an occupied path")
	}
	if len(as.inserted) != 0 {
		t.Fatalf("audit entries = %d, want 0 — nothing was created", len(as.inserted))
	}
}
