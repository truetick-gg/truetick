package clustersvc

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/backup"
)

// centralFakeStore simulates the central Postgres backups table: a plain row
// store with NO filesystem-scan fallback of its own (unlike agentBackupStore
// below) — exactly like *store.Store, the BackupStore the co-located
// (control/"local") node's backup.Manager is wired to in cmd/controlplane.
type centralFakeStore struct{ rows map[string]backup.Backup }

func newCentralFakeStore() *centralFakeStore {
	return &centralFakeStore{rows: map[string]backup.Backup{}}
}

func (s *centralFakeStore) InsertBackup(_ context.Context, b backup.Backup) error {
	s.rows[b.ID] = b
	return nil
}
func (s *centralFakeStore) ListBackups(_ context.Context, serverID string) ([]backup.Backup, error) {
	var out []backup.Backup
	for _, b := range s.rows {
		if b.ServerID == serverID {
			out = append(out, b)
		}
	}
	return out, nil
}
func (s *centralFakeStore) GetBackup(_ context.Context, id string) (backup.Backup, error) {
	b, ok := s.rows[id]
	if !ok {
		return backup.Backup{}, backup.ErrNotFound
	}
	return b, nil
}
func (s *centralFakeStore) DeleteBackup(_ context.Context, id string) error {
	delete(s.rows, id)
	return nil
}

var _ backup.BackupStore = (*centralFakeStore)(nil)

// spoolCopy downloads b's archive via mgr.Open and returns the path to a temp
// file holding its bytes — standing in for the download leg of
// servermove.Move's streamBackups (Router.DownloadBackup -> a network pipe on
// the real system; a plain temp file is equivalent for this test since we
// only care about what ImportBackupArchive does with the bytes afterwards).
func spoolCopy(t *testing.T, mgr *backup.Manager, serverID, backupID string) string {
	t.Helper()
	rc, _, err := mgr.Open(context.Background(), serverID, backupID)
	if err != nil {
		t.Fatalf("Open %s/%s: %v", serverID, backupID, err)
	}
	defer rc.Close()
	tmp, err := os.CreateTemp(t.TempDir(), "spool-*.tar.gz")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	defer tmp.Close()
	if _, err := io.Copy(tmp, rc); err != nil {
		t.Fatalf("copy: %v", err)
	}
	return tmp.Name()
}

// TestBackupResolvesOnRemoteAgentAfterMoveWithoutCentralPathUpdate proves one
// direction of task-6-brief review finding 4 ("what happens to backups.path
// rows after a move — either update path, or prove by test that resolution
// on the new node works without it"): control(local, central-store-backed)
// -> remote agent.
//
// The central row's Path is left completely untouched by this test — no
// servermove code writes to it — and is even made to dangle (the source file
// is deleted, mirroring provision.Provisioner.deprovision's RemoveAll of the
// source's backup dir, which DeprovisionOnNode triggers after every move).
// Restore on the target still succeeds because the target is a remote agent:
// it never consults the central row's Path at all — agentBackupStore
// resolves purely from its own backupRoot (see its doc comment), and
// ImportBackupArchive placed the bytes at exactly the path its fs-scan
// fallback looks for.
func TestBackupResolvesOnRemoteAgentAfterMoveWithoutCentralPathUpdate(t *testing.T) {
	ctx := context.Background()
	serverID := "s1"

	// Control node: co-located Manager sharing the central store, exactly
	// like cmd/controlplane's backup.New(dataRoot, backupRoot, st, retention).
	central := newCentralFakeStore()
	controlDataRoot := t.TempDir()
	controlBackupRoot := t.TempDir()
	controlMgr := backup.New(controlDataRoot, controlBackupRoot, central, 10)

	// Seed a "world" so Create has something real to tar.
	if err := os.MkdirAll(filepath.Join(controlDataRoot, serverID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(controlDataRoot, serverID, "world.dat"), []byte("world-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := controlMgr.Create(ctx, serverID)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if b.Path == "" {
		t.Fatal("test setup: expected the control (local) node to record an explicit Path, as cluster.BackupMeta's doc comment describes")
	}

	// streamBackups' move step: download from the current owner (control),
	// import onto the target's OWN decoupled store — mirrors
	// Router.ImportBackupToNode -> NodeServer.ImportBackup ->
	// backupManagerAdapter.ImportBackupArchive on a remote agent.
	spool := spoolCopy(t, controlMgr, serverID, b.ID)
	agentBackupRoot := t.TempDir()
	agentDataRoot := t.TempDir()
	agentStore := newAgentBackupStore(agentBackupRoot)
	agentMgr := backup.New(agentDataRoot, agentBackupRoot, agentStore, 10)
	if err := agentMgr.ImportBackupArchive(ctx, serverID, b.ID, spool); err != nil {
		t.Fatalf("ImportBackupArchive on target: %v", err)
	}

	// DeprovisionOnNode(fromNode=control, serverID) cleanup: deletes BOTH the
	// data dir and the backup dir on the source (provision.Provisioner.
	// deprovision) — this is what makes the central row's Path genuinely
	// dangling, not just theoretically stale.
	if err := os.RemoveAll(filepath.Join(controlBackupRoot, serverID)); err != nil {
		t.Fatal(err)
	}
	staleRow, err := central.GetBackup(ctx, b.ID)
	if err != nil {
		t.Fatalf("GetBackup: %v", err)
	}
	if _, statErr := os.Stat(staleRow.Path); !os.IsNotExist(statErr) {
		t.Fatalf("test setup: expected the source file to be gone, stat err = %v", statErr)
	}

	// The proof: Restore on the target agent succeeds and produces the
	// correct content, entirely through agentStore's own resolution — the
	// central row (dangling Path and all) is never consulted.
	if err := agentMgr.Restore(ctx, serverID, b.ID); err != nil {
		t.Fatalf("Restore on target agent: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(agentDataRoot, serverID, "world.dat"))
	if err != nil {
		t.Fatalf("read restored world: %v", err)
	}
	if string(got) != "world-bytes" {
		t.Fatalf("restored content = %q, want %q", got, "world-bytes")
	}
}

// TestBackupResolvesOnControlNodeAfterMoveFromAgentWithoutPriorPath proves the
// other direction of the same review finding: remote agent -> control
// (local). The backup was created on the remote agent, so the row inserted
// into the CENTRAL store carries an EMPTY Path — cluster.BackupMeta's wire
// message never carries a path for a remote leg (see its doc comment), so
// CreateAndRecordBackup (internal/api/backups.go) always records "" for such
// a row, and nothing in servermove ever changes it. Restore on the (now
// current) control node still succeeds because backup.Manager.resolvePath's
// existing empty-Path convention fallback lands on exactly the path
// ImportBackupArchive just wrote the bytes to.
func TestBackupResolvesOnControlNodeAfterMoveFromAgentWithoutPriorPath(t *testing.T) {
	ctx := context.Background()
	serverID := "s1"

	// Remote agent: decoupled store, own backupRoot.
	agentBackupRoot := t.TempDir()
	agentDataRoot := t.TempDir()
	agentStore := newAgentBackupStore(agentBackupRoot)
	agentMgr := backup.New(agentDataRoot, agentBackupRoot, agentStore, 10)

	if err := os.MkdirAll(filepath.Join(agentDataRoot, serverID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDataRoot, serverID, "world.dat"), []byte("agent-world-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := agentMgr.Create(ctx, serverID)
	if err != nil {
		t.Fatalf("Create on agent: %v", err)
	}

	// Central row for a remote-created backup: Path is "" (see doc comment
	// above) — mirrors CreateAndRecordBackup forwarding cluster.BackupMeta.Path
	// as-is.
	central := newCentralFakeStore()
	if err := central.InsertBackup(ctx, backup.Backup{ID: b.ID, ServerID: b.ServerID, CreatedAt: b.CreatedAt, SizeBytes: b.SizeBytes, Path: ""}); err != nil {
		t.Fatal(err)
	}

	// streamBackups' move step: download from the agent (current owner),
	// import onto the control node's co-located Manager — mirrors
	// Router.ImportBackupToNode routing to the localNode adapter.
	spool := spoolCopy(t, agentMgr, serverID, b.ID)
	controlDataRoot := t.TempDir()
	controlBackupRoot := t.TempDir()
	controlMgr := backup.New(controlDataRoot, controlBackupRoot, central, 10)
	if err := controlMgr.ImportBackupArchive(ctx, serverID, b.ID, spool); err != nil {
		t.Fatalf("ImportBackupArchive on control: %v", err)
	}

	// DeprovisionOnNode(fromNode=agent, serverID) cleanup on the source.
	if err := os.RemoveAll(filepath.Join(agentBackupRoot, serverID)); err != nil {
		t.Fatal(err)
	}

	// The proof: Restore on the control node succeeds via the SAME central
	// row whose Path was, and remains, "" — resolvePath's convention fallback
	// (backupRoot/serverID/id.tar.gz) matches exactly where
	// ImportBackupArchive placed the file.
	if err := controlMgr.Restore(ctx, serverID, b.ID); err != nil {
		t.Fatalf("Restore on control: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(controlDataRoot, serverID, "world.dat"))
	if err != nil {
		t.Fatalf("read restored world: %v", err)
	}
	if string(got) != "agent-world-bytes" {
		t.Fatalf("restored content = %q, want %q", got, "agent-world-bytes")
	}
}

// TestBackupDeleteSucceedsAfterMoveEvenWithoutCentralRegistration is task-6
// review IMPORTANT finding 3, proven at the same level as the two Restore
// proofs above: a backup that arrived on an agent via ImportBackupArchive
// (exactly what a node-rebalance move does — that path deliberately never
// calls InsertBackup, see servermove.Deps.ListBackups/ImportBackup's doc
// comments) is never registered in the agent's in-memory store. Before the
// backup.Manager.Delete fix, Delete on such a backup returned ErrNotFound
// even though the archive file WAS removed — exactly the state
// CreateAndRecordBackup's retention-prune loop (internal/api/backups.go)
// hits after every move to an agent: bytes gone, central row immortal, an
// unrestorable "backup" the customer can never even delete.
func TestBackupDeleteSucceedsAfterMoveEvenWithoutCentralRegistration(t *testing.T) {
	ctx := context.Background()
	serverID := "s1"

	agentBackupRoot := t.TempDir()
	agentStore := newAgentBackupStore(agentBackupRoot)
	agentMgr := backup.New(t.TempDir(), agentBackupRoot, agentStore, 10)

	// Place a backup archive exactly the way ImportBackupToNode does during a
	// move — never through Create/InsertBackup, so agentStore's in-memory map
	// has no entry for this id.
	src := filepath.Join(t.TempDir(), "src.tar.gz")
	if err := os.WriteFile(src, []byte("archive-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := agentMgr.ImportBackupArchive(ctx, serverID, "bk-moved", src); err != nil {
		t.Fatalf("ImportBackupArchive: %v", err)
	}

	if err := agentMgr.Delete(ctx, serverID, "bk-moved"); err != nil {
		t.Fatalf("Delete: %v, want nil — the archive file exists and is removable even though this id was never registered in the agent's in-memory store", err)
	}

	path := filepath.Join(agentBackupRoot, serverID, "bk-moved.tar.gz")
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("archive file still present after Delete: stat err = %v", statErr)
	}
}
