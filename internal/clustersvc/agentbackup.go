package clustersvc

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"mchost/internal/backup"
)

// agentBackupStore is a DB-less implementation of backup.BackupStore for agent
// nodes that have no access to Postgres. Metadata is kept in-memory for the
// current session; on agent restart the in-memory state is empty.
//
// To survive restarts, GetBackup and ListBackups fall back to a filesystem scan
// of backupRoot/<serverID>/*.tar.gz when the requested entry is not found in
// memory. Reconstructed entries derive CreatedAt from the file's mtime and
// SizeBytes from its size. The in-memory entry is always preferred when present
// (e.g. a backup created in the current session has the original metadata).
type agentBackupStore struct {
	mu         sync.Mutex
	backupRoot string
	byID       map[string]backup.Backup
	byServer   map[string][]string // serverID → ordered list of backupIDs (newest first)
}

// newAgentBackupStore creates an empty in-memory backup store that uses
// backupRoot for filesystem-scan fallbacks on cache miss.
func newAgentBackupStore(backupRoot string) *agentBackupStore {
	return &agentBackupStore{
		backupRoot: backupRoot,
		byID:       make(map[string]backup.Backup),
		byServer:   make(map[string][]string),
	}
}

// InsertBackup stores backup metadata in memory.
func (s *agentBackupStore) InsertBackup(_ context.Context, b backup.Backup) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[b.ID] = b
	// Prepend so byServer is newest-first (matching the BackupStore contract).
	s.byServer[b.ServerID] = append([]string{b.ID}, s.byServer[b.ServerID]...)
	return nil
}

// safeComponent reports whether s is a safe path component: non-empty, not "."
// or "..", and containing no path separators or ".." sequences. Used to
// validate caller-supplied IDs and directory names before joining them into
// filesystem paths, providing defence-in-depth against path-traversal on the
// agent node (the agent is a remote node; a buggy or crafted control request
// must not escape backupRoot).
func safeComponent(s string) bool {
	return s != "" && s != "." && s != ".." &&
		!strings.ContainsAny(s, `/\`) && !strings.Contains(s, "..")
}

// ListBackups returns all backups for serverID, newest first by CreatedAt.
// In-memory entries are merged with a filesystem scan of
// backupRoot/<serverID>/*.tar.gz so that archives created before an agent
// restart — or imported by a server move — are also visible. In-memory entries
// take precedence over reconstructed ones for the same ID (dedup by ID).
func (s *agentBackupStore) ListBackups(_ context.Context, serverID string) ([]backup.Backup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Start with the in-memory entries (already newest-first by insertBackup).
	seen := make(map[string]struct{}, len(s.byServer[serverID]))
	out := make([]backup.Backup, 0, len(s.byServer[serverID]))
	for _, id := range s.byServer[serverID] {
		if b, ok := s.byID[id]; ok {
			out = append(out, b)
			seen[id] = struct{}{}
		}
	}

	// Reject unsafe serverID before any filesystem access.
	if !safeComponent(serverID) {
		return out, nil
	}

	// Scan the filesystem for archives not in memory (post-restart rehydration).
	serverDir := filepath.Join(s.backupRoot, serverID)
	entries, err := os.ReadDir(serverDir)
	if err != nil {
		// Directory may not exist (no backups ever created for this server).
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	var diskExtras []backup.Backup
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tar.gz") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".tar.gz")
		// Defensive: skip any on-disk entry whose stem is not a safe component.
		if !safeComponent(id) {
			continue
		}
		if _, ok := seen[id]; ok {
			continue // already covered by in-memory entry
		}
		fullPath := filepath.Join(serverDir, e.Name())
		info, statErr := e.Info()
		if statErr != nil {
			continue
		}
		extra := backup.Backup{
			ID:        id,
			ServerID:  serverID,
			CreatedAt: info.ModTime().UTC(),
			SizeBytes: info.Size(),
			Path:      fullPath,
		}
		if backup.IsSnapshotLabel(extra.CreatedAt) {
			extra.Kind = backup.KindPreop // the label says so; its time is lost
		}
		diskExtras = append(diskExtras, extra)
	}

	if len(diskExtras) == 0 {
		return out, nil
	}

	// Merge, then order the WHOLE list newest-first (bak-02, best-hosting
	// review 2026-09-22). In-memory entries used to go first on the theory
	// that anything created this session is newer than anything on disk — but
	// an archive a server move imported is on disk only (the import never
	// registers it in memory) and can be newer than a backup this session
	// took. Stable, so equal times keep the in-memory entry first.
	out = append(out, diskExtras...)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

// GetBackup retrieves a single backup by ID. If the ID is not found in memory
// (e.g. after an agent restart), the backupRoot directory tree is scanned for
// a file named <serverID>/<id>.tar.gz. Returns backup.ErrNotFound only when
// no in-memory entry and no matching file exist on disk.
func (s *agentBackupStore) GetBackup(_ context.Context, id string) (backup.Backup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Reject unsafe IDs before any filesystem access.
	if !safeComponent(id) {
		return backup.Backup{}, backup.ErrNotFound
	}

	if b, ok := s.byID[id]; ok {
		return b, nil
	}

	// Filesystem-scan fallback: walk serverID subdirectories under backupRoot.
	filename := id + ".tar.gz"
	topEntries, err := os.ReadDir(s.backupRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return backup.Backup{}, backup.ErrNotFound
		}
		return backup.Backup{}, err
	}
	for _, dirEntry := range topEntries {
		if !dirEntry.IsDir() {
			continue
		}
		// Defensive: skip directory entries that are not safe path components.
		if !safeComponent(dirEntry.Name()) {
			continue
		}
		candidate := filepath.Join(s.backupRoot, dirEntry.Name(), filename)
		info, statErr := os.Stat(candidate)
		if statErr != nil {
			continue // not found in this serverID dir
		}
		return backup.Backup{
			ID:        id,
			ServerID:  dirEntry.Name(),
			CreatedAt: info.ModTime().UTC(),
			SizeBytes: info.Size(),
			Path:      candidate,
		}, nil
	}
	return backup.Backup{}, backup.ErrNotFound
}

// DeleteBackup removes backup metadata from memory.
func (s *agentBackupStore) DeleteBackup(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.byID[id]
	if !ok {
		return backup.ErrNotFound
	}
	delete(s.byID, id)
	// Remove from server list.
	ids := s.byServer[b.ServerID]
	filtered := ids[:0:0]
	for _, existing := range ids {
		if existing != id {
			filtered = append(filtered, existing)
		}
	}
	if len(filtered) == 0 {
		delete(s.byServer, b.ServerID)
	} else {
		s.byServer[b.ServerID] = filtered
	}
	return nil
}

// RekeyServer moves every in-memory entry of oldID to newID (ADR-0083, final
// review I1): ServerID becomes newID and a Path under <backupRoot>/<oldID>/
// is rewritten under <backupRoot>/<newID>/ — where provision.Rename just
// moved the files. Without it a backup taken in this agent session stays
// indexed under the old id and old path, and Open/Restore/Delete by the new
// id find that stale entry first and fail "backup not found" (the disk-scan
// fallback only covers entries NOT in memory). Entries already under newID
// stay; the merged list is newest-first like InsertBackup keeps it.
func (s *agentBackupStore) RekeyServer(oldID, newID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	moved := s.byServer[oldID]
	if len(moved) == 0 {
		return
	}
	oldDir := filepath.Join(s.backupRoot, oldID)
	newDir := filepath.Join(s.backupRoot, newID)
	for _, id := range moved {
		b, ok := s.byID[id]
		if !ok {
			continue
		}
		b.ServerID = newID
		if b.Path != "" {
			if rel, err := filepath.Rel(oldDir, b.Path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				b.Path = filepath.Join(newDir, rel)
			}
		}
		s.byID[id] = b
	}
	merged := append(append([]string(nil), moved...), s.byServer[newID]...)
	sort.SliceStable(merged, func(i, j int) bool {
		return s.byID[merged[i]].CreatedAt.After(s.byID[merged[j]].CreatedAt)
	})
	s.byServer[newID] = merged
	delete(s.byServer, oldID)
}

// ForgetServer drops every in-memory entry of serverID (orphan-guard review,
// M-4). ListBackups used to keep listing them after the files were gone —
// deleted with the server, or moved aside to .orphans by a create of the same
// id — so the adoption sweep recorded a previous owner's backups as the new
// owner's. Files are not touched: an archive still on disk (the free-tier
// reaper keeps them for the offsite mirror) is found by the disk scan for as
// long as it stays.
func (s *agentBackupStore) ForgetServer(serverID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.byServer[serverID] {
		if b, ok := s.byID[id]; ok && b.ServerID == serverID {
			delete(s.byID, id)
		}
	}
	delete(s.byServer, serverID)
}

// ── backupManagerAdapter wraps backup.Manager as BackupOps ──────────────────

// backupManagerAdapter adapts *backup.Manager to clustersvc.BackupOps so it
// can be injected into NodeServer. store is the in-memory index under mgr,
// kept for RekeyServer (the Manager itself has no notion of a rename).
type backupManagerAdapter struct {
	mgr   *backup.Manager
	store *agentBackupStore
}

// RekeyServer re-keys the in-memory backup index after a rename moved the
// server's backup dir on this node (see agentBackupStore.RekeyServer).
func (a *backupManagerAdapter) RekeyServer(oldID, newID string) {
	if a.store != nil {
		a.store.RekeyServer(oldID, newID)
	}
}

// ForgetServer drops serverID from the in-memory backup index (see
// agentBackupStore.ForgetServer).
func (a *backupManagerAdapter) ForgetServer(serverID string) {
	if a.store != nil {
		a.store.ForgetServer(serverID)
	}
}

// Create snapshots serverID's data dir and records it in this node's in-memory
// index — and stops there: it does NOT prune (bak-02, best-hosting review
// 2026-09-22). Retention belongs to the control plane alone:
// api.CreateAndRecordBackup prunes the central rows by per-kind buckets
// (backup.DefaultRetention), and deletes
// each dropped archive through the owning node. This node's own prune ranked
// its list by file mtime, and an archive a server move imported carries the
// time of its import, not of its snapshot — a move imports newest-first, so
// the freshest pre-move backup had the OLDEST mtime and was the one this node
// deleted, while the central prune deleted the oldest on top: two restore
// points lost per backup, and a central row left pointing at nothing. The
// control node's own leg (cmd/controlplane clusterBackupManager.CreateBackup)
// never pruned; now neither does an agent.
func (a *backupManagerAdapter) Create(ctx context.Context, serverID, kind string) (BackupInfo, error) {
	b, err := a.mgr.CreateFileOfKind(ctx, serverID, kind)
	if err != nil {
		return BackupInfo{}, err
	}
	if a.store != nil {
		if err := a.store.InsertBackup(ctx, b); err != nil {
			_ = os.Remove(b.Path)
			return BackupInfo{}, err
		}
	}
	return BackupInfo{
		ID:        b.ID,
		ServerID:  b.ServerID,
		CreatedAt: b.CreatedAt,
		SizeBytes: b.SizeBytes,
	}, nil
}

// CreateFile snapshots serverID's data dir WITHOUT inserting a row into this
// node's own backup store and WITHOUT running its retention prune — see
// BackupOps.CreateFile's doc comment. backup.Manager's own CreateFile already
// has exactly this "snapshot only" contract, so this is a thin passthrough,
// not new logic.
func (a *backupManagerAdapter) CreateFile(ctx context.Context, serverID string) (BackupInfo, error) {
	b, err := a.mgr.CreateFile(ctx, serverID)
	if err != nil {
		return BackupInfo{}, err
	}
	return BackupInfo{
		ID:        b.ID,
		ServerID:  b.ServerID,
		CreatedAt: b.CreatedAt,
		SizeBytes: b.SizeBytes,
	}, nil
}

func (a *backupManagerAdapter) List(ctx context.Context, serverID string) ([]BackupInfo, error) {
	bs, err := a.mgr.List(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]BackupInfo, 0, len(bs))
	for _, b := range bs {
		out = append(out, BackupInfo{
			ID:        b.ID,
			ServerID:  b.ServerID,
			CreatedAt: b.CreatedAt,
			SizeBytes: b.SizeBytes,
			Kind:      b.Kind,
		})
	}
	return out, nil
}

func (a *backupManagerAdapter) Restore(ctx context.Context, serverID, backupID string) error {
	return a.mgr.Restore(ctx, serverID, backupID)
}

func (a *backupManagerAdapter) Delete(ctx context.Context, serverID, backupID string) error {
	return a.mgr.Delete(ctx, serverID, backupID)
}

func (a *backupManagerAdapter) Open(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error) {
	return a.mgr.Open(ctx, serverID, backupID)
}

func (a *backupManagerAdapter) ImportArchive(ctx context.Context, serverID, archivePath string) error {
	return a.mgr.ImportArchive(ctx, serverID, archivePath)
}
func (a *backupManagerAdapter) ImportNodeArchive(ctx context.Context, serverID, archivePath string) error {
	return a.mgr.ImportNodeArchive(ctx, serverID, archivePath)
}

func (a *backupManagerAdapter) StageArchive(ctx context.Context, serverID, archivePath string) error {
	return a.mgr.StageArchive(ctx, serverID, archivePath)
}

func (a *backupManagerAdapter) CommitStaged(ctx context.Context, serverID string) error {
	return a.mgr.CommitStaged(ctx, serverID)
}

func (a *backupManagerAdapter) DiscardStaged(ctx context.Context, serverID string) error {
	return a.mgr.DiscardStaged(ctx, serverID)
}

func (a *backupManagerAdapter) ImportBackupArchive(ctx context.Context, serverID, backupID, archivePath string) error {
	return a.mgr.ImportBackupArchive(ctx, serverID, backupID, archivePath)
}

func (a *backupManagerAdapter) ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	return a.mgr.ExtractArchive(ctx, serverID, archiveRel, destRel, capBytes, maxEntries)
}

// ── fileStoreAdapter wraps *files.FileStore as FileOps ───────────────────────
// (Defined in agentfile.go to avoid importing files here — we use a
// factory function in agent.go instead. This file just documents the pattern.)

// ── Compile-time assertions ──────────────────────────────────────────────────
var _ backup.BackupStore = (*agentBackupStore)(nil)
var _ BackupOps = (*backupManagerAdapter)(nil)
