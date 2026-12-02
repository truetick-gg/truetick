package clustersvc

import (
	"context"
	"io"

	"mchost/internal/backup"
	"mchost/internal/dbprov"
	"mchost/internal/files"
	"mchost/internal/lifecycle"
)

// ── fileStoreAdapter wraps *files.FileStore as FileOps ───────────────────────

// fileStoreAdapter adapts *files.FileStore to clustersvc.FileOps.
type fileStoreAdapter struct{ fs *files.FileStore }

// NewFileOpsAdapter wraps a *files.FileStore as a FileOps.
func NewFileOpsAdapter(fs *files.FileStore) FileOps {
	return &fileStoreAdapter{fs: fs}
}

func (a *fileStoreAdapter) List(serverID, path string) ([]FileEntry, error) {
	entries, err := a.fs.List(serverID, path)
	if err != nil {
		return nil, err
	}
	out := make([]FileEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, FileEntry{Name: e.Name, IsDir: e.IsDir, Size: e.Size, ModTime: e.ModTime})
	}
	return out, nil
}

func (a *fileStoreAdapter) Read(serverID, path string) ([]byte, bool, error) {
	return a.fs.Read(serverID, path)
}

func (a *fileStoreAdapter) Write(serverID, path string, content []byte) error {
	return a.fs.Write(serverID, path, content)
}

func (a *fileStoreAdapter) Create(serverID, path string, content []byte) error {
	return a.fs.Create(serverID, path, content)
}

func (a *fileStoreAdapter) Delete(serverID, path string) error {
	return a.fs.Delete(serverID, path)
}

func (a *fileStoreAdapter) Stat(serverID, path string) (StatResult, error) {
	r, err := a.fs.Stat(serverID, path, files.DefaultStatMaxEntries)
	if err != nil {
		return StatResult{}, err
	}
	return StatResult{Files: r.Files, Dirs: r.Dirs, Bytes: r.Bytes, Truncated: r.Truncated}, nil
}

func (a *fileStoreAdapter) WriteStream(serverID, path string, r io.Reader, capBytes, expectedSize int64) (int64, error) {
	return a.fs.WriteStream(serverID, path, r, capBytes, expectedSize)
}

func (a *fileStoreAdapter) Open(serverID, path string) (io.ReadCloser, int64, error) {
	return a.fs.Open(serverID, path)
}
func (a *fileStoreAdapter) Rename(serverID, from, to string) error {
	return a.fs.Rename(serverID, from, to)
}
func (a *fileStoreAdapter) Mkdir(serverID, path string) error {
	return a.fs.Mkdir(serverID, path)
}
func (a *fileStoreAdapter) Copy(serverID, from, to string, maxBytes int64) (int64, error) {
	return a.fs.Copy(serverID, from, to, maxBytes)
}

// ── agentInstallStates adapts AgentStore to install.States ──────────────────

// agentInstallStates implements install.States over the DB-less AgentStore.
// SetState writes runtime state to the in-memory AgentStore only; nothing is
// sent from here. The control node learns an install state from the agent's
// next heartbeat (up to cluster.HeartbeatInterval later): the heartbeat
// reports every AgentStore state, and ControlServer.Heartbeat writes one that
// differs from its cache. OnTransition → ReportState does not carry it — the
// lifecycle controller fires OnTransition only for RUNNING and HIBERNATED.
// Until that heartbeat lands the control plane still holds the older state,
// which is why a spec push must not carry state back to this node
// (registry.CacheEvent.SpecOnly, final review 2026-09-23). SetServerInstallError
// ships the failure text to the control node through report (ReportInstallError).
type agentInstallStates struct {
	store  *AgentStore
	report func(id, msg string)
}

func (s *agentInstallStates) SetState(id string, st lifecycle.State) {
	s.store.SetState(id, st)
}

func (s *agentInstallStates) SetServerInstallError(_ context.Context, id, msg string) error {
	// The agent has no DB: the text goes to the control node, which persists
	// it. Until 2026-09-25 this was a no-op and an agent node's install
	// failure reached the panel as a bare install_failed with no reason — the
	// cause sat only in the agent log (atm-10 on na-3). The state transition
	// (StateInstallFailed) still travels separately, with the next heartbeat.
	// Best-effort like RecordStartError: report logs its own failure, and the
	// installer ignores this error anyway.
	if s.report != nil {
		s.report(id, msg)
	}
	return nil
}

// ── NewAgentDatabaseOps builds a DatabaseOps for the agent ──────────────────

// agentDatabaseOps adapts a *dbprov.Provisioner to DatabaseOps, returning the
// node's plugin-facing host (the docker-bridge gateway IP, discovered at
// wiring) and port on successful Create.
type agentDatabaseOps struct {
	p    *dbprov.Provisioner
	host string
	port int32
}

// NewAgentDatabaseOps adapts a dbprov.Provisioner to DatabaseOps, supplying
// the node's plugin-facing host and port. host is the docker-bridge gateway IP
// discovered at wiring time (e.g. "172.17.0.1"); port is the MariaDB port.
func NewAgentDatabaseOps(p *dbprov.Provisioner, host string, port int32) DatabaseOps {
	return &agentDatabaseOps{p: p, host: host, port: port}
}

func (a *agentDatabaseOps) Create(ctx context.Context, dbName, dbUser, password string) (string, int32, error) {
	if err := a.p.Create(ctx, dbName, dbUser, password); err != nil {
		return "", 0, err
	}
	return a.host, a.port, nil
}

func (a *agentDatabaseOps) Drop(ctx context.Context, dbName, dbUser string) error {
	return a.p.Drop(ctx, dbName, dbUser)
}

func (a *agentDatabaseOps) RotatePassword(ctx context.Context, dbUser, password string) error {
	return a.p.RotatePassword(ctx, dbUser, password)
}

// ── NewAgentBackupOps builds a BackupOps for the agent ──────────────────────

// NewAgentBackupOps constructs a backup.Manager with the in-memory
// agentBackupStore shim and returns it as a BackupOps for injection into
// NodeServer. The caller supplies the data and backup root directories and
// the retention count — which the Manager keeps, but which no agent path
// prunes by any more (bak-02): the control plane's CreateAndRecordBackup is
// the only retention authority. quiesce (may be nil) pauses world saves and
// flushes chunks before the archive is written — the agent had no quiescer at
// all until 2026-07-26, so every snapshot taken on an agent node was taken
// mid-write.
func NewAgentBackupOps(dataRoot, backupRoot string, retention int, quiesce backup.Quiescer) BackupOps {
	return NewGuardedAgentBackupOps(dataRoot, backupRoot, retention, quiesce, backup.DiskGuard{})
}

// NewGuardedAgentBackupOps is NewAgentBackupOps with the node's free-disk
// check on backups, move snapshots and restores (backup.DiskGuard) — what a
// real agent runs; the zero guard is NewAgentBackupOps.
func NewGuardedAgentBackupOps(dataRoot, backupRoot string, retention int, quiesce backup.Quiescer, disk backup.DiskGuard) BackupOps {
	store := newAgentBackupStore(backupRoot)
	mgr := backup.New(dataRoot, backupRoot, store, retention)
	if quiesce != nil {
		mgr.SetQuiescer(quiesce)
	}
	mgr.SetDiskGuard(disk)
	return &backupManagerAdapter{mgr: mgr, store: store}
}

// ── NewAgentInstallStates builds an install.States for the agent ────────────

// NewAgentInstallStates returns an install.States implementation backed by the
// given AgentStore. report ships SetServerInstallError's text to the control
// node (ReportInstallError); nil drops it. The state itself travels with the
// heartbeat.
func NewAgentInstallStates(store *AgentStore, report func(id, msg string)) *agentInstallStates {
	return &agentInstallStates{store: store, report: report}
}
