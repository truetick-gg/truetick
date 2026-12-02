package clustersvc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mchost/internal/backup"
)

// writeBackupFile creates a fake .tar.gz under backupRoot/<sid>/<bid>.tar.gz
// and returns the full path. Content is dummy bytes so stat returns non-zero size.
func writeBackupFile(t *testing.T, backupRoot, sid, bid string) string {
	t.Helper()
	dir := filepath.Join(backupRoot, sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	path := filepath.Join(dir, bid+".tar.gz")
	if err := os.WriteFile(path, []byte("fake-archive-content"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

// TestAgentBackupStore_ScanFallback_GetBackup verifies that GetBackup finds an
// on-disk archive after a simulated restart (empty in-memory maps).
func TestAgentBackupStore_ScanFallback_GetBackup(t *testing.T) {
	root := t.TempDir()
	sid, bid := "server-1", "backup-abc"
	path := writeBackupFile(t, root, sid, bid)

	// Simulate post-restart: empty in-memory maps, backupRoot set.
	store := newAgentBackupStore(root)

	ctx := context.Background()
	b, err := store.GetBackup(ctx, bid)
	if err != nil {
		t.Fatalf("GetBackup after restart: %v (expected scan fallback to find %s)", err, path)
	}
	if b.ID != bid {
		t.Errorf("ID: got %q, want %q", b.ID, bid)
	}
	if b.ServerID != sid {
		t.Errorf("ServerID: got %q, want %q", b.ServerID, sid)
	}
	if b.Path != path {
		t.Errorf("Path: got %q, want %q", b.Path, path)
	}
	if b.SizeBytes <= 0 {
		t.Errorf("SizeBytes: got %d, want > 0", b.SizeBytes)
	}
	if b.CreatedAt.IsZero() {
		t.Error("CreatedAt must not be zero")
	}
}

// TestAgentBackupStore_ScanFallback_ListBackups verifies ListBackups finds
// on-disk archives when in-memory is empty (post-restart).
func TestAgentBackupStore_ScanFallback_ListBackups(t *testing.T) {
	root := t.TempDir()
	sid := "server-2"
	bid1, bid2 := "bk-001", "bk-002"

	writeBackupFile(t, root, sid, bid1)
	// Small sleep to ensure different mtimes; on fast filesystems mtime may be
	// the same — sort order doesn't matter for this assertion, just count.
	writeBackupFile(t, root, sid, bid2)

	store := newAgentBackupStore(root)

	ctx := context.Background()
	bs, err := store.ListBackups(ctx, sid)
	if err != nil {
		t.Fatalf("ListBackups after restart: %v", err)
	}
	if len(bs) != 2 {
		t.Fatalf("expected 2 backups, got %d", len(bs))
	}
	ids := map[string]bool{bs[0].ID: true, bs[1].ID: true}
	if !ids[bid1] || !ids[bid2] {
		t.Errorf("expected IDs %q and %q, got %v", bid1, bid2, ids)
	}
}

// TestAgentBackupStore_ScanFallback_IgnoresPartialArchives is the agent-node
// half of the whole-branch review's C2 (its control-node twin lives in
// cmd/controlplane/clusterbackupmanager_test.go). backup.Manager.CreateFile now
// tars to <id>.tar.gz.part and promotes by rename only on success, so a
// snapshot whose process died abnormally — SIGKILL, OOM (these nodes run game
// servers and already carry a memWatch), reboot, or the agent container
// restarting, which this release's own rollout performs — leaves a .part behind
// instead of a truncated file wearing the final name.
//
// This rehydration scan is what api.AdoptOrphanBackups sees through
// remoteNode.ListBackups, and adoption cannot tell a truncated archive from a
// complete one: it knows only not-busy, not-moving, older than adoptMinAge. The
// .tar.gz suffix filter is therefore the whole defence — without it the partial
// enters the customer's restore list AND, carrying a recent mtime, prunes a
// real older backup out of retention.
func TestAgentBackupStore_ScanFallback_IgnoresPartialArchives(t *testing.T) {
	root := t.TempDir()
	sid := "server-part"
	writeBackupFile(t, root, sid, "good")
	if err := os.WriteFile(filepath.Join(root, sid, "dead.tar.gz.part"), []byte("truncated"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	store := newAgentBackupStore(root)
	bs, err := store.ListBackups(context.Background(), sid)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	for _, b := range bs {
		if strings.Contains(b.ID, "dead") {
			t.Fatalf("backups = %+v — a .part partial must stay invisible to the adoption sweep", bs)
		}
	}
	if len(bs) != 1 || bs[0].ID != "good" {
		t.Fatalf("backups = %+v, want exactly [good]", bs)
	}
}

// TestAgentBackupStore_ScanFallback_UnknownID verifies ErrNotFound for an ID
// that neither exists in memory nor on disk.
func TestAgentBackupStore_ScanFallback_UnknownID(t *testing.T) {
	root := t.TempDir()
	store := newAgentBackupStore(root)

	ctx := context.Background()
	_, err := store.GetBackup(ctx, "nonexistent-id")
	if err != backup.ErrNotFound {
		t.Errorf("expected backup.ErrNotFound, got %v", err)
	}
}

// TestAgentBackupStore_ScanFallback_ListEmpty verifies ListBackups returns an
// empty slice (not error) when no archives exist on disk.
func TestAgentBackupStore_ScanFallback_ListEmpty(t *testing.T) {
	root := t.TempDir()
	store := newAgentBackupStore(root)

	ctx := context.Background()
	bs, err := store.ListBackups(ctx, "no-such-server")
	if err != nil {
		t.Fatalf("ListBackups for unknown server: %v", err)
	}
	if len(bs) != 0 {
		t.Errorf("expected empty slice, got %v", bs)
	}
}

// TestAgentBackupStore_InMemoryHit verifies that Insert+Get still works (in-memory
// path preferred over scan) and returns the inserted backup verbatim.
func TestAgentBackupStore_InMemoryHit(t *testing.T) {
	root := t.TempDir()
	store := newAgentBackupStore(root)

	ctx := context.Background()
	want := backup.Backup{
		ID:        "mem-bk-1",
		ServerID:  "server-mem",
		CreatedAt: time.Now().UTC().Truncate(time.Second),
		SizeBytes: 1234,
		Path:      "/fake/path/mem-bk-1.tar.gz",
	}
	if err := store.InsertBackup(ctx, want); err != nil {
		t.Fatalf("InsertBackup: %v", err)
	}
	got, err := store.GetBackup(ctx, want.ID)
	if err != nil {
		t.Fatalf("GetBackup: %v", err)
	}
	if got.ID != want.ID || got.ServerID != want.ServerID || got.Path != want.Path || got.SizeBytes != want.SizeBytes {
		t.Errorf("in-memory hit mismatch: got %+v, want %+v", got, want)
	}
}

// TestAgentBackupStore_InMemoryAndDiskMerge verifies that ListBackups merges
// in-memory entries with on-disk entries without duplicating IDs.
func TestAgentBackupStore_InMemoryAndDiskMerge(t *testing.T) {
	root := t.TempDir()
	sid := "server-merge"

	// Write one backup to disk (simulating a pre-restart archive).
	diskBid := "disk-bk"
	writeBackupFile(t, root, sid, diskBid)

	store := newAgentBackupStore(root)

	// Insert another backup in-memory (the newly-created one in the current session).
	ctx := context.Background()
	memBid := "mem-bk"
	err := store.InsertBackup(ctx, backup.Backup{
		ID:        memBid,
		ServerID:  sid,
		CreatedAt: time.Now().UTC(),
		SizeBytes: 512,
		Path:      filepath.Join(root, sid, memBid+".tar.gz"),
	})
	if err != nil {
		t.Fatalf("InsertBackup: %v", err)
	}

	bs, err := store.ListBackups(ctx, sid)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(bs) != 2 {
		t.Fatalf("expected 2 backups (1 mem + 1 disk), got %d: %+v", len(bs), bs)
	}
}

// TestAgentBackupStore_GetBackup_PathTraversal verifies that GetBackup rejects
// path-traversal IDs (e.g. "../../etc/passwd") with ErrNotFound and does not
// stat any path outside backupRoot.
func TestAgentBackupStore_GetBackup_PathTraversal(t *testing.T) {
	root := t.TempDir()
	store := newAgentBackupStore(root)

	ctx := context.Background()
	_, err := store.GetBackup(ctx, "../../etc/passwd")
	if err != backup.ErrNotFound {
		t.Errorf("expected ErrNotFound for path-traversal id, got %v", err)
	}
	// Verify no file was accidentally created or stat'd outside root.
	// (The check above is sufficient; we also ensure no panic occurred.)
}

// TestAgentBackupStore_ListBackups_PathTraversal verifies that ListBackups with
// an unsafe serverID does not scan the filesystem — it returns the in-memory
// result only (empty when nothing was inserted for that key).
func TestAgentBackupStore_ListBackups_PathTraversal(t *testing.T) {
	root := t.TempDir()
	store := newAgentBackupStore(root)

	// Create a file at root/../escape.txt to make sure we'd detect an escape.
	parentDir := filepath.Dir(root)
	escapeFile := filepath.Join(parentDir, "escape-sentinel.txt")
	if err := os.WriteFile(escapeFile, []byte("should not be read"), 0o644); err != nil {
		t.Fatalf("setup: %v", err)
	}
	t.Cleanup(func() { os.Remove(escapeFile) })

	ctx := context.Background()
	bs, err := store.ListBackups(ctx, "../foo")
	if err != nil {
		t.Errorf("ListBackups with path-traversal serverID: unexpected error %v", err)
	}
	// Must return empty (no in-memory entries for "../foo"), no scan performed.
	if len(bs) != 0 {
		t.Errorf("expected 0 results for unsafe serverID, got %d", len(bs))
	}
}

// TestAgentBackupStore_InMemoryDeduplicate verifies that if the same backup
// exists both in memory and on disk, ListBackups returns it only once.
func TestAgentBackupStore_InMemoryDeduplicate(t *testing.T) {
	root := t.TempDir()
	sid := "server-dedup"
	bid := "both-bk"

	path := writeBackupFile(t, root, sid, bid)

	store := newAgentBackupStore(root)

	// Also insert the same backup into memory.
	ctx := context.Background()
	err := store.InsertBackup(ctx, backup.Backup{
		ID:        bid,
		ServerID:  sid,
		CreatedAt: time.Now().UTC(),
		SizeBytes: 999,
		Path:      path,
	})
	if err != nil {
		t.Fatalf("InsertBackup: %v", err)
	}

	bs, err := store.ListBackups(ctx, sid)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(bs) != 1 {
		t.Fatalf("expected 1 backup (deduped), got %d: %+v", len(bs), bs)
	}
	// In-memory entry preferred (SizeBytes=999 not reconstructed from disk=20).
	if bs[0].SizeBytes != 999 {
		t.Errorf("in-memory entry should be preferred: SizeBytes got %d, want 999", bs[0].SizeBytes)
	}
}

// TestAgentBackupStore_ListBackups_SortsMergedListByCreatedAt pins the
// newest-first contract of ListBackups across BOTH sources (bak-02,
// best-hosting review 2026-09-22). The merge used to put every in-memory entry
// first on the theory that "created in this session" means "newer than
// anything on disk". An archive a server move imported is on disk only — the
// import never registers it in memory — and it can be newer than a backup
// this session took, so the list came out of order. Here: an in-memory backup
// from an hour ago, an imported archive from later than that, and a
// pre-restart archive older than both.
func TestAgentBackupStore_ListBackups_SortsMergedListByCreatedAt(t *testing.T) {
	root := t.TempDir()
	sid := "server-order"
	store := newAgentBackupStore(root)
	ctx := context.Background()
	base := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)

	if err := store.InsertBackup(ctx, backup.Backup{
		ID:        "mem",
		ServerID:  sid,
		CreatedAt: base.Add(time.Hour),
		SizeBytes: 1,
		Path:      filepath.Join(root, sid, "mem.tar.gz"),
	}); err != nil {
		t.Fatalf("InsertBackup: %v", err)
	}
	for id, at := range map[string]time.Time{
		"imported":    base.Add(2 * time.Hour),
		"pre-restart": base,
	} {
		path := writeBackupFile(t, root, sid, id)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}

	bs, err := store.ListBackups(ctx, sid)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	got := make([]string, len(bs))
	for i, b := range bs {
		got[i] = b.ID
	}
	if strings.Join(got, ",") != "imported,mem,pre-restart" {
		t.Fatalf("ListBackups order = %v, want [imported mem pre-restart] — newest first across memory and disk", got)
	}
}
