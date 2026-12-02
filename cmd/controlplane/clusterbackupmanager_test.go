package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/backup"
)

// recordingBackupStore is a minimal backup.BackupStore fake that records
// every InsertBackup/ListBackups call. It backs
// TestClusterBackupManagerCreateBackupNeverPersistsOrPrunes below (task-7
// brief pitfall #2): the node-move transfer snapshot's safety on the
// local/control leg rests ENTIRELY on clusterBackupManager.CreateBackup
// calling backup.Manager.CreateFile, not backup.Manager.Create — Create
// would insert a central-DB row AND prune retention, and on a server already
// at its retention limit that prune deletes the customer's oldest REAL
// backup to make room for a throwaway transfer snapshot (task-6-brief review
// IMPORTANT finding 4). That invariant was, until now, guarded only by a
// doc comment; this test makes a future edit to the adapter that swapped
// CreateFile back for Create fail loudly instead of silently.
type recordingBackupStore struct {
	inserted []backup.Backup
	listed   int
}

func (s *recordingBackupStore) InsertBackup(_ context.Context, b backup.Backup) error {
	s.inserted = append(s.inserted, b)
	return nil
}
func (s *recordingBackupStore) ListBackups(context.Context, string) ([]backup.Backup, error) {
	s.listed++ // prune's own list call, if Create's prune ever ran
	return nil, nil
}
func (s *recordingBackupStore) GetBackup(context.Context, string) (backup.Backup, error) {
	return backup.Backup{}, backup.ErrNotFound
}
func (s *recordingBackupStore) DeleteBackup(context.Context, string) error { return nil }

// The control node's own leg labels an operation's safety snapshot for the
// offsite mirror, as an agent does (ADR-0102 §6, R-N4 B6).
func TestClusterBackupManagerLabelsASafetySnapshot(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := clusterBackupManager{bm: backup.New(dataRoot, backupRoot, &recordingBackupStore{}, 5)}
	meta, err := a.CreateBackup(context.Background(), "s1", backup.KindPreop)
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	fi, err := os.Stat(meta.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(backup.SnapshotMtime) {
		t.Fatalf("snapshot mtime = %v, want the label %v", fi.ModTime(), backup.SnapshotMtime)
	}
}

func TestClusterBackupManagerCreateBackupNeverPersistsOrPrunes(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "server.properties"), []byte("motd=hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := &recordingBackupStore{}
	bm := backup.New(dataRoot, backupRoot, st, 5)
	a := clusterBackupManager{bm: bm}

	meta, err := a.CreateBackup(context.Background(), "s1", "")
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if meta.ID == "" || meta.Path == "" {
		t.Fatalf("meta must carry an id and a path: %+v", meta)
	}
	if len(st.inserted) != 0 {
		t.Fatalf("clusterBackupManager.CreateBackup must never insert a central row (would double-write with the api layer's own InsertBackup, and would make a throwaway transfer snapshot look like a real customer backup) — got %d inserts", len(st.inserted))
	}
	if st.listed != 0 {
		t.Fatalf("clusterBackupManager.CreateBackup must never prune retention (would delete a real customer backup to make room for a throwaway transfer snapshot) — ListBackups (prune's own list call) was invoked %d times", st.listed)
	}
	if _, err := os.Stat(meta.Path); err != nil {
		t.Fatalf("archive file must exist at meta.Path: %v", err)
	}
}

// TestClusterBackupManagerDeleteFileNeverTouchesStore is task-7 review
// IMPORTANT finding 1's lock-down test (mirrors
// TestClusterBackupManagerCreateBackupNeverPersistsOrPrunes above): the
// node-move transfer snapshot's cleanup on the local/control leg rests
// ENTIRELY on clusterBackupManager.DeleteFile calling backup.Manager.DeleteFile,
// never backup.Manager.Delete. Delete calls store.GetBackup FIRST and
// returns whatever error that produces (ErrNotFound here — a transfer
// snapshot never has a row) BEFORE it will ever remove the file; using
// Delete for this cleanup call would silently leak the archive on disk
// forever while the move pipeline's log claims cleanup succeeded
// (task-7 review IMPORTANT finding 1 — that is exactly the bug this test
// guards against).
func TestClusterBackupManagerDeleteFileNeverTouchesStore(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	archiveDir := filepath.Join(backupRoot, "s1")
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(archiveDir, "bk1.tar.gz")
	if err := os.WriteFile(archivePath, []byte("fake archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	// GetBackup always returns ErrNotFound here — exactly a transfer
	// snapshot's real shape (CreateFile never inserts a row).
	st := &recordingBackupStore{}
	bm := backup.New(dataRoot, backupRoot, st, 5)
	a := clusterBackupManager{bm: bm}

	if err := a.DeleteFile(context.Background(), "s1", "bk1"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if _, err := os.Stat(archivePath); !os.IsNotExist(err) {
		t.Fatalf("archive must be removed — if DeleteFile called bm.Delete instead of bm.DeleteFile, GetBackup's ErrNotFound would abort before os.Remove ever ran (stat err = %v)", err)
	}
}

// TestClusterBackupManagerListBackupsMergesFilesystemScan pins the 2026-08-05
// review finding: without a filesystem-scan fallback, ListBackups on the
// local/control leg returns only what bm.List's store already knows — and in
// production that store is the SAME central Postgres store
// api.AdoptOrphanBackups diffs it against (both `a.bm`'s store and the
// adoption sweep's BackupStore argument are cmd/controlplane's `st`). That
// makes orphan adoption a structural no-op for every server hosted on the
// control node itself: the "on-disk" side and the "known" side of the diff
// would be two calls to the identical query against the identical table.
// Only remote/agent-node servers benefited before this fix (agentBackupStore
// already had its own scan). An archive written directly to backupRoot
// (exactly what a snapshot whose caller went away before InsertBackup ran
// leaves behind) must still be reported.
func TestClusterBackupManagerListBackupsMergesFilesystemScan(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	archiveDir := filepath.Join(backupRoot, "s1")
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(archiveDir, "orphan1.tar.gz")
	const contents = "fake archive bytes"
	if err := os.WriteFile(archivePath, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	st := &recordingBackupStore{} // ListBackups returns nil, nil: nothing known in the DB
	bm := backup.New(dataRoot, backupRoot, st, 5)
	a := clusterBackupManager{bm: bm, backupRoot: backupRoot}

	metas, err := a.ListBackups(context.Background(), "s1")
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(metas) != 1 || metas[0].ID != "orphan1" {
		t.Fatalf("metas = %+v, want exactly [{orphan1 ...}] recovered from the filesystem scan", metas)
	}
	if metas[0].SizeBytes != int64(len(contents)) {
		t.Fatalf("SizeBytes = %d, want %d (the file's real size)", metas[0].SizeBytes, len(contents))
	}
	if metas[0].Path != archivePath {
		t.Fatalf("Path = %q, want %q", metas[0].Path, archivePath)
	}
}

// TestClusterBackupManagerListBackupsIgnoresPartialArchives is the scanner-side
// half of the whole-branch review's C2. backup.Manager.CreateFile now tars to
// <id>.tar.gz.part and promotes by rename only on success, so a snapshot whose
// process died abnormally (SIGKILL/OOM/reboot/agent-container restart) leaves a
// .part behind rather than a truncated file wearing the final name.
//
// This scan feeds AdoptOrphanBackups, which cannot tell a truncated archive
// from a complete one — it only knows not-busy, not-moving, older than
// adoptMinAge. So the ONLY thing standing between a corrupt partial and (a) the
// customer's restore list and (b) a retention prune that evicts a real older
// backup is this suffix filter. Pinning it here means a future "be helpful and
// also list .part files" edit fails loudly.
func TestClusterBackupManagerListBackupsIgnoresPartialArchives(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	archiveDir := filepath.Join(backupRoot, "s1")
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archiveDir, "good.tar.gz"), []byte("complete archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A snapshot killed mid-tar: truncated bytes, final name never claimed.
	if err := os.WriteFile(filepath.Join(archiveDir, "dead.tar.gz.part"), []byte("truncated"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := &recordingBackupStore{}
	bm := backup.New(dataRoot, backupRoot, st, 5)
	a := clusterBackupManager{bm: bm, backupRoot: backupRoot}

	metas, err := a.ListBackups(context.Background(), "s1")
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	for _, m := range metas {
		if strings.Contains(m.ID, "dead") {
			t.Fatalf("metas = %+v — a .part partial must never be visible to the adoption sweep: it would enter the restore list and its recent mtime would prune a real older backup out", metas)
		}
	}
	if len(metas) != 1 || metas[0].ID != "good" {
		t.Fatalf("metas = %+v, want exactly [good]", metas)
	}
}

// TestClusterBackupManagerListBackupsSkipsUnsafeServerID guards the
// filesystem-scan fallback's path-traversal defence: a serverID that is not
// a safe single path component must never reach os.ReadDir at all (the same
// defence agentBackupStore.safeComponent applies on the remote-node leg).
//
// This is a POSITIVE CONTROL (2026-08-05 review round 2): the traversal
// string is made to resolve to a directory that GENUINELY EXISTS and
// GENUINELY CONTAINS a .tar.gz. A prior version of this test only asserted
// "metas is empty" against a traversal target that simply didn't exist on
// disk — filepath.Join(backupRoot, "../../etc") resolved to a path with
// nothing there, so os.ReadDir would return IsNotExist and metas would come
// back empty whether or not safeBackupPathComponent ran at all. That
// version would have passed identically with the guard deleted; it pinned a
// symptom (no directory there), not the mechanism (the guard rejecting a
// reachable file). Here the escape target is planted with a real archive
// first, so only an ACTIVE guard can explain "planted" being absent from
// metas.
//
// backupRoot is built two levels under a private root (root/a/b) so
// "../../etc" resolves to root/etc — entirely inside this test's own
// t.TempDir() sandbox, never dependent on the ambient OS temp directory's
// own nesting depth (which t.TempDir() does not guarantee across Go
// versions/platforms).
func TestClusterBackupManagerListBackupsSkipsUnsafeServerID(t *testing.T) {
	root := t.TempDir()
	backupRoot := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(backupRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	dataRoot := t.TempDir()

	// Plant a real, readable archive at exactly the path "../../etc"
	// resolves to from backupRoot — the positive control.
	escapeDir := filepath.Join(root, "etc")
	if err := os.MkdirAll(escapeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(escapeDir, "planted.tar.gz"), []byte("must never be reachable via traversal"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pin the assumption the whole test rests on, so a change to Go's
	// filepath.Join cleaning rules would fail loudly here instead of quietly
	// degrading this test back into the vacuous shape the review flagged.
	if got := filepath.Join(backupRoot, "../../etc"); got != escapeDir {
		t.Fatalf("test setup assumption broken: filepath.Join(backupRoot, \"../../etc\") = %q, want %q", got, escapeDir)
	}

	st := &recordingBackupStore{}
	bm := backup.New(dataRoot, backupRoot, st, 5)
	a := clusterBackupManager{bm: bm, backupRoot: backupRoot}

	metas, err := a.ListBackups(context.Background(), "../../etc")
	if err != nil {
		t.Fatalf("ListBackups must not error on an unsafe id, just skip the scan: %v", err)
	}
	for _, m := range metas {
		if m.ID == "planted" {
			t.Fatalf("metas = %+v — the guard let a path-traversal serverID reach a real file outside backupRoot", metas)
		}
	}
	if len(metas) != 0 {
		t.Fatalf("metas = %+v, want none — an unsafe serverID must never reach the filesystem", metas)
	}
}

// The control node's listing says what the adoption sweep needs to know about
// a lost snapshot: an archive a scan finds carrying the label is "preop" (R-N4
// B6 review, I1); any other scanned archive has no kind.
func TestClusterBackupManagerListBackupsKnowsALabelledSnapshot(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := clusterBackupManager{bm: backup.New(dataRoot, backupRoot, &recordingBackupStore{}, 5), backupRoot: backupRoot}
	snap, err := a.CreateBackup(context.Background(), "s1", backup.KindPreop)
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.CreateBackup(context.Background(), "s1", backup.KindManual)
	if err != nil {
		t.Fatal(err)
	}
	metas, err := a.ListBackups(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, m := range metas {
		kinds[m.ID] = m.Kind
	}
	if kinds[snap.ID] != backup.KindPreop || kinds[other.ID] != "" {
		t.Fatalf("kinds = %v, want %s: preop and %s: none", kinds, snap.ID, other.ID)
	}
}
