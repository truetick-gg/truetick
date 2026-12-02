// Package cluster introduces the node abstraction (ADR-0027): control routes
// node-specific operations to a NodeClient resolved by servers.node_id. In
// Phase A there is one localNode (in-process) wrapping the lifecycle controller;
// Phase B adds a gRPC-backed remote node.
package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"mchost/internal/backup"
	"mchost/internal/diagnose"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// FileEntry is a neutral cluster-level directory entry. It mirrors
// files.FileEntry without importing that package (avoids a potential cycle if
// the files package ever imports cluster types). Mapped at the edges.
type FileEntry struct {
	Name    string
	IsDir   bool
	Size    int64
	ModTime time.Time // zero = the owning node did not report one
}

// StatResult mirrors files.StatResult without importing that package (cycle
// prevention, same reason as FileEntry). Truncated means the node's measurement
// is incomplete — its walk hit the entry bound, or some subdirectory could not
// be read — so the counts are a lower bound on the subtree, not a total, and
// which of the two reasons applied is not reported.
type StatResult struct {
	Files     int64
	Dirs      int64
	Bytes     int64
	Truncated bool
}

// BackupMeta is a neutral cluster-level backup descriptor. It mirrors the
// relevant fields of backup.Backup without importing that package.
//
// Path is populated only on the local (co-located) node's leg: the localNode
// adapter reads it straight off backup.Backup.Path. Remote nodes leave it
// empty — the cluster.v1 BackupMeta wire message carries no path field, and
// there is no need for one: RestoreBackup/DeleteBackup/DownloadBackup on a
// remote server route to an RPC on the OWNING agent, which resolves the
// archive through its own local backup.Manager/agentBackupStore (which has
// its own filesystem-scan fallback for exactly this case). Before this field
// existed, CreateAndRecordBackup (internal/api/backups.go) had no path to
// persist at all, so every central-DB row written for a local-node server
// (the nightly sweep's na-1 leg) came out path-less too — C1, cluster-aware
// backups review, 2026-07-26.
type BackupMeta struct {
	ID            string
	ServerID      string
	CreatedAtUnix int64
	SizeBytes     int64
	Path          string
	// Kind is what the node knows of the backup's kind (backup.Kind*), in a
	// listing: see the wire BackupMeta.kind. Empty when it does not know.
	Kind string
}

// ServerBuild is the server jar installed on a node's disk. Empty Build means
// nothing provably installed (never baked, version just changed, custom jar) —
// callers must then claim nothing about the build.
type ServerBuild struct {
	Build string
	Jar   string
}

// NodeClient is the control→node operation surface. Phase B extends Phase A
// with spec-aware methods for provisioning and spec-driven lifecycle ops.
type NodeClient interface {
	// EnsureRunning blocks until the server is reachable; used by the proxy
	// wake path on the local node. Remote nodes return ErrRemoteEnsureUnsupported.
	EnsureRunning(ctx context.Context, id string) (addr string, err error)

	// StartAsyncSpec starts the server in the background using the full spec.
	StartAsyncSpec(ctx context.Context, spec store.Server) error

	// HibernateID stops the server identified by id.
	HibernateID(ctx context.Context, id string) error

	// RestartSpec hibernates then starts the server identified by spec.ID.
	RestartSpec(ctx context.Context, spec store.Server) error

	// HibernateAsyncID submits a stop and returns immediately (panel path).
	HibernateAsyncID(ctx context.Context, id string) error

	// RestartAsyncSpec submits stop-then-start and returns immediately (panel path).
	RestartAsyncSpec(ctx context.Context, spec store.Server) error

	// ProvisionSpec creates the server's container from the spec and returns
	// its addr, taking an existing data dir on the node as the server's own —
	// a re-provision, a move's target.
	ProvisionSpec(ctx context.Context, spec store.Server, usedPorts []int) (addr string, err error)

	// ProvisionFreshSpec is ProvisionSpec for a server that is being CREATED
	// (CreateServer, and nothing else): anything already at its data or backup
	// dir on the node belongs to someone else and is moved aside first
	// (provision.Provisioner.ProvisionFresh; on an agent, StartRequest.fresh).
	ProvisionFreshSpec(ctx context.Context, spec store.Server, usedPorts []int) (addr string, err error)

	// DeprovisionID removes the server identified by id.
	DeprovisionID(ctx context.Context, id string) error

	// DeprovisionKeepBackupID removes the server like DeprovisionID but
	// preserves its on-disk backup directory (Task B5's free-tier reaper:
	// backup-then-delete must not destroy the backup it just took before the
	// nightly offsite-mirror cron can copy it to R2).
	DeprovisionKeepBackupID(ctx context.Context, id string) error

	// ClearID removes everything under id on this node like DeprovisionID —
	// container, data dir with its .restore/.import siblings, backup dir — but
	// fails closed: it returns an error unless the data dir and every backup
	// archive are verifiably gone. DeprovisionID stays best effort for
	// DeleteServer and the free-tier reaper; ClearID is for a server move
	// clearing its target (servermove.Deps.ClearTarget), where a leftover is
	// copied next to and then adopted (orphan-guard review, M-3). On the
	// control node's own leg it also refuses while mc_<id> runs there.
	ClearID(ctx context.Context, id string) error

	// RenameServer re-keys a stopped server on this node (ADR-0083).
	RenameServer(ctx context.Context, oldID, newID string) error

	// CapacitySnapshot reads the node's current capacity. An error means the
	// node gave no answer — callers must treat it as unknown, never as a
	// machine with nothing free (Router.CapacityForNode maps it to ok=false).
	CapacitySnapshot(ctx context.Context) (lifecycle.CapacitySnapshot, error)

	// ListFiles returns the directory listing for path under the server's data dir.
	ListFiles(ctx context.Context, id, path string) ([]FileEntry, error)

	// StatPath measures a subtree on the node that owns the server. Routed
	// per-server like ListFiles: only the owning node can see the bytes.
	StatPath(ctx context.Context, id, path string) (StatResult, error)

	// GetServerBuild reports the jar installed on the owning node's disk. Only
	// that node can see it, so this routes per-server like the file RPCs.
	GetServerBuild(ctx context.Context, spec store.Server) (ServerBuild, error)

	// ReadFile reads a file under the server's data dir; truncated is true if the
	// file exceeds the inline read cap.
	ReadFile(ctx context.Context, id, path string) (content []byte, truncated bool, err error)

	// WriteFile writes content to path under the server's data dir.
	WriteFile(ctx context.Context, id, path string, content []byte) error

	// CreateFile is WriteFile's exclusive-create twin: it refuses (rather than
	// silently overwriting) when path is already occupied. See
	// files.FileStore.Create's doc comment for the exact refusal semantics.
	CreateFile(ctx context.Context, id, path string, content []byte) error

	// DeleteFile removes path (file or directory) under the server's data dir.
	DeleteFile(ctx context.Context, id, path string) error

	// RunCommand runs cmd on the server over RCON and returns the output.
	RunCommand(ctx context.Context, id, cmd string) (string, error)

	// RunConsoleCommand delivers cmd the way an owner typing in the panel
	// console expects: over the server's real console-in pipe when the
	// container has one, and over RCON otherwise. Returns the output (empty
	// on the console path — see localNode.RunConsoleCommand's doc comment)
	// and which delivery actually happened (DeliveryConsole/DeliveryRCON).
	RunConsoleCommand(ctx context.Context, id, cmd string) (out string, delivery string, err error)

	// ServerLogs returns the last log lines for the server, with cursor-based
	// pagination. cursor is an RFC3339Nano timestamp (empty = last tail lines).
	// missing is true when the container does not exist.
	ServerLogs(ctx context.Context, id, cursor string, tail int) (lines []string, newCursor string, missing bool, err error)

	// ResetWorld deletes the server's world directories so itzg regenerates them.
	// Takes the full spec, not just an id: which directories those ARE depends on
	// level-name, and passing only the id is what made the local path delete the
	// wrong world (audit 2026-08-27). Same shape as StartAsyncSpec/RestartSpec.
	// The spec is passed so implementations that need it (e.g. remoteNode) can
	// send the full desired-state.
	ResetWorld(ctx context.Context, spec store.Server) error

	// BeginInstall starts an async modpack pre-install pass for the server.
	// Returns true if the install was queued (false if already in flight).
	BeginInstall(ctx context.Context, spec store.Server) (bool, error)

	// DirSizeMB measures the server's data dir on the node that owns it.
	//
	// exists=false means this node holds no data dir for that server. Callers
	// MUST NOT record a !exists (or errored) result as usage: a 0 that only
	// means "not here" was exactly the 2026-07-26 bug, where the control node
	// measured its own filesystem for every server and wrote 0 MB for the 17
	// of 23 living on agent nodes.
	DirSizeMB(ctx context.Context, id string) (mb int64, exists bool, err error)

	// Diagnose collects one lag diagnosis for the server ON THE NODE THAT RUNS
	// IT — routed for the exact same reason as DirSizeMB and the file RPCs
	// just above: the instruments (container stats, the JVM exporter, RCON)
	// only exist where the container is. A diagnosis attempted from the wrong
	// node would not silently degrade to an approximation — it would answer
	// about a different box's platform entirely, or find no container at all.
	//
	// includeContent gates the RCON-driven content census (mob caps, entity
	// counts); the platform block (CPU throttling, JVM GC/heap) is always
	// attempted regardless.
	//
	// Error means "unknown": the caller must record NOTHING — never a
	// zero-value Snapshot standing in for "we didn't measure" (DirSizeMB's
	// doc comment above explains why a bare zero is dangerous here: the
	// 2026-07-26 bug recorded exactly that kind of "0 that only means not
	// here" as if it were a real reading).
	Diagnose(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error)

	// CreateBackup snapshots the server's data dir and persists the metadata.
	// kind is the kind the control plane records (backup.Kind*): the node
	// labels an operation's safety snapshot for the offsite mirror (ADR-0102
	// §6); "" for a copy with no kind.
	CreateBackup(ctx context.Context, id, kind string) (BackupMeta, error)

	// CreateTransferSnapshot snapshots the server's data dir WITHOUT
	// persisting backup metadata — unlike CreateBackup, which on an agent
	// records it in that node's own index. Used by servermove.Move
	// (node-rebalance) purely as a transport mechanism to copy the live world
	// onto a target node; the snapshot must never become a customer-visible
	// restore point, nor count toward retention (task-6 review IMPORTANT
	// finding 4, from when an agent's CreateBackup still pruned and could
	// delete the customer's oldest real backup to make room for it — bak-02
	// removed that prune).
	CreateTransferSnapshot(ctx context.Context, id string) (BackupMeta, error)

	// DeleteTransferSnapshot removes a snapshot created by
	// CreateTransferSnapshot — its delete-side counterpart, with the SAME
	// "no store row" contract. NEVER use plain DeleteBackup for this: on the
	// local/control leg, DeleteBackup's implementation requires a
	// successful store lookup BEFORE it will touch the filesystem, and a
	// transfer snapshot has no store row by construction — DeleteBackup
	// would be a guaranteed no-op there (task-7 review IMPORTANT finding 1).
	DeleteTransferSnapshot(ctx context.Context, id, backupID string) error

	// DownloadTransferSnapshot streams a snapshot created by
	// CreateTransferSnapshot to w — its read-side counterpart, completing the
	// store-free trio (create / download / delete). NEVER use plain
	// DownloadBackup for this, for exactly the reason DeleteTransferSnapshot
	// exists: the local/control leg resolves the archive through
	// store.GetBackup first, and a transfer snapshot has no row, so on the
	// control node it is a guaranteed ErrNotFound.
	//
	// This is the leg the create and delete legs got right and the download
	// leg did not, which is why the FIRST real migration in production
	// (2026-07-30, MigrateServer a11 na-1 -> na-2) died with "download:
	// backup not found" — na-1 being the control node. Third time this
	// asymmetry has bitten; the three legs are now symmetric.
	DownloadTransferSnapshot(ctx context.Context, id, backupID string, w io.Writer) error

	// ListBackups returns all backups for the server, newest-first.
	ListBackups(ctx context.Context, id string) ([]BackupMeta, error)

	// RestoreBackup restores backupID for the server (server must be stopped).
	RestoreBackup(ctx context.Context, id, backupID string) error

	// DeleteBackup removes backupID for the server.
	DeleteBackup(ctx context.Context, id, backupID string) error

	// DownloadBackup streams the backup archive for backupID to w.
	DownloadBackup(ctx context.Context, id, backupID string, w io.Writer) error

	// DownloadFile streams the regular file at path under the server's data dir to w.
	DownloadFile(ctx context.Context, id, path string, w io.Writer) error

	// RenamePath moves/renames a file or dir under the server's data dir.
	RenamePath(ctx context.Context, id, from, to string) error
	// Mkdir creates a directory (and parents) under the server's data dir.
	Mkdir(ctx context.Context, id, path string) error
	// CopyPath recursively copies from→to under the server's data dir, bounded
	// by maxBytes. Returns the bytes copied.
	CopyPath(ctx context.Context, id, from, to string, maxBytes int64) (int64, error)

	// ExtractArchive unpacks an archive that already lives under the server's
	// data dir into destRel, merging with whatever is already there (see
	// backup.Manager.ExtractArchive's doc comment for the exact merge/overwrite
	// semantics). capBytes and maxEntries are the caller's caps, enforced on
	// whichever node actually does the writing.
	ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error)

	// ImportWorld replaces the server's world with the archive read from r.
	// The server must be stopped; the caller owns the concurrency gate.
	ImportWorld(ctx context.Context, id string, r io.Reader) error

	// StageWorldImport, CommitWorldImport and DiscardWorldImport are a world
	// import in two phases (R-N4 B7b, ADR-0102). StageWorldImport extracts the
	// archive read from r beside the server's data dir — refusing it as
	// ImportWorld would — and leaves the data dir alone; CommitWorldImport then
	// swaps the staged files in (the server must be stopped; nothing staged →
	// backup.ErrNoStagedImport here, NotFound from an agent), and
	// DiscardWorldImport drops them when the import does not go ahead. The
	// caller owns the concurrency gate and snapshots the data dir between the
	// two phases.
	StageWorldImport(ctx context.Context, id string, r io.Reader) error
	CommitWorldImport(ctx context.Context, id string) error
	DiscardWorldImport(ctx context.Context, id string) error

	// ImportServerData replaces the server's entire data dir with the archive
	// read from r, extracting to <dataRoot>/<id> on this node. The server must
	// be stopped; the caller owns the concurrency gate.
	ImportServerData(ctx context.Context, id string, r io.Reader) error

	// ImportBackup places a single backup archive read from r at this node's
	// canonical path for backupID under id: <backupRoot>/<id>/<backupID>.tar.gz.
	// Unlike ImportServerData/ImportWorld, the archive is placed as-is, not
	// extracted. Used by a server move between nodes: the central backups DB
	// row (with path) survives the node change on its own, but the archive
	// bytes must follow it to the new node or the row has nothing to restore.
	ImportBackup(ctx context.Context, id, backupID string, r io.Reader) error

	// UploadMod streams r to relPath inside the server's data dir,
	// enforcing capBytes as a write cap. relPath is validated node-side.
	// expectedSize, when positive, is the declared upload size; a mismatch
	// against the bytes actually written is rejected (files.ErrIncompleteUpload).
	UploadMod(ctx context.Context, id, relPath string, r io.Reader, capBytes, expectedSize int64) error

	// CreateDatabase provisions a new MySQL/MariaDB database on the node.
	// Returns the host and port of the database server.
	CreateDatabase(ctx context.Context, serverID, dbName, dbUser, password string) (host string, port int32, err error)

	// DropDatabase removes the database and user created for the server.
	DropDatabase(ctx context.Context, serverID, dbName, dbUser string) error

	// RotateDatabasePassword updates the password for dbUser on the node.
	RotateDatabasePassword(ctx context.Context, serverID, dbUser, password string) error
}

// LocalProvisioner is the subset of *provision.Provisioner that localNode needs.
// Injected to avoid an api→provision import cycle.
type LocalProvisioner interface {
	Provision(ctx context.Context, srv store.Server, usedPorts []int) (string, error)
	// ProvisionFresh is Provision for a server that is being created: it
	// moves a leftover data/backup dir under the id aside first
	// (provision.Provisioner.ProvisionFresh).
	ProvisionFresh(ctx context.Context, srv store.Server, usedPorts []int) (string, error)
	Deprovision(ctx context.Context, srv store.Server) error
	// DeprovisionKeepBackup removes the container + data dir like Deprovision
	// but preserves the backup directory (Task B5's free-tier reaper).
	DeprovisionKeepBackup(ctx context.Context, srv store.Server) error
	// Clear is Deprovision that reports what it could not remove and refuses
	// a running container (provision.Provisioner.Clear) — localNode.ClearID.
	Clear(ctx context.Context, srv store.Server) error
	ResetWorld(ctx context.Context, srv store.Server) error
	// InstalledJar reports the jar on this node's disk for srv ("" = unknown).
	// Satisfied by *provision.Provisioner without importing that package.
	InstalledJar(srv store.Server) (build, jar string)
	// Rename moves a stopped server's container, data dir and backup dir from
	// oldID to newID on this node (ADR-0083).
	Rename(ctx context.Context, oldID, newID string) error
}

// LocalFileStore is the narrow file-operations interface localNode needs.
// Satisfied by *files.FileStore without importing that package into cluster.
type LocalFileStore interface {
	List(serverID, path string) ([]FileEntry, error)
	Read(serverID, path string) ([]byte, bool, error)
	Write(serverID, path string, content []byte) error
	// Create writes content to a NEW file at path, refusing (ErrDestinationExists,
	// via the files package's own sentinel) when anything already occupies it —
	// Write's exclusive-create twin. See files.FileStore.Create's doc comment
	// for exactly what it can and cannot tell apart about the occupant.
	Create(serverID, path string, content []byte) error
	Delete(serverID, path string) error
	// Stat recursively measures path under serverID's data dir, bounded by the
	// store's own entry cap (files.DefaultStatMaxEntries).
	Stat(serverID, path string) (StatResult, error)
	// WriteStream atomically writes r to path under serverID's data dir,
	// returning the bytes written. Errors if the write exceeds capBytes, or if
	// expectedSize is positive and doesn't match the bytes written.
	WriteStream(serverID, path string, r io.Reader, capBytes, expectedSize int64) (int64, error)
	// Open returns a streaming reader for a regular file under the jail plus its
	// size. The caller must Close the reader.
	Open(serverID, path string) (io.ReadCloser, int64, error)
	// Rename moves/renames a file or directory under the server's data dir.
	Rename(serverID, from, to string) error
	// Mkdir creates a directory (and parents) under the server's data dir.
	Mkdir(serverID, path string) error
	// Copy recursively copies from→to under the server's data dir, bounded
	// by maxBytes. Returns the bytes copied.
	Copy(serverID, from, to string, maxBytes int64) (int64, error)
}

// LocalBackupManager is the narrow backup interface localNode needs.
// Satisfied by *backup.Manager (via an adapter that maps backup.Backup →
// BackupMeta) without importing the backup package into cluster.
type LocalBackupManager interface {
	CreateBackup(ctx context.Context, serverID, kind string) (BackupMeta, error)
	ListBackups(ctx context.Context, serverID string) ([]BackupMeta, error)
	RestoreBackup(ctx context.Context, serverID, backupID string) error
	DeleteBackup(ctx context.Context, serverID, backupID string) error
	// DeleteFile removes a backup archive by its canonical path with NO
	// store interaction (backup.Manager.DeleteFile). Satisfies
	// NodeClient.DeleteTransferSnapshot's local leg — see that method's doc
	// comment.
	DeleteFile(ctx context.Context, serverID, backupID string) error
	// OpenFile returns a ReadCloser for the archive at the canonical path with
	// NO store interaction (backup.Manager.OpenFile). Satisfies
	// NodeClient.DownloadTransferSnapshot's local leg — the read-side twin of
	// DeleteFile above, for the same reason.
	OpenFile(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error)
	// Open returns a ReadCloser for the backup archive identified by backupID.
	// ctx is propagated to the underlying store lookup.
	Open(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error)
	// ImportArchive replaces the server's world with the archive at archivePath.
	ImportArchive(ctx context.Context, serverID, archivePath string) error
	// ImportNodeArchive is ImportArchive for a trusted node-to-node move
	// archive — exempt from the customer-upload caps. See backup.nodeExtractCap.
	ImportNodeArchive(ctx context.Context, serverID, archivePath string) error
	// StageArchive, CommitStaged and DiscardStaged are ImportArchive in two
	// phases (backup.Manager's; R-N4 B7b).
	StageArchive(ctx context.Context, serverID, archivePath string) error
	CommitStaged(ctx context.Context, serverID string) error
	DiscardStaged(ctx context.Context, serverID string) error
	// ImportBackupArchive places the archive at archivePath at this node's
	// canonical path for backupID under serverID, without extracting it.
	ImportBackupArchive(ctx context.Context, serverID, backupID, archivePath string) error
	// ExtractArchive unpacks an archive already under the server's data dir
	// into destRel. Satisfies NodeClient.ExtractArchive's local leg.
	ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error)
}

// LocalConsole runs a command on a running server by server id.
// Satisfied by an adapter in main that wraps rconConsole + addr resolution.
type LocalConsole interface {
	Run(ctx context.Context, id, cmd string) (string, error)
	// SendToConsole writes cmd to the server's console-in pipe. Returns
	// lifecycle.ErrConsoleUnsupported when that container has no pipe.
	SendToConsole(ctx context.Context, id, cmd string) error
}

// LocalLogs returns container log lines for a server (keyed by serverID; the
// adapter resolves the container name). Mirrors LocalConsole's id-keyed shape.
type LocalLogs interface {
	TailLogs(ctx context.Context, serverID, since string, tail int) (lines []string, cursor string, missing bool, err error)
}

// LocalInstaller starts async modpack installs.
// Satisfied by *install.Installer.
type LocalInstaller interface {
	Begin(srv store.Server) bool
}

// LocalDatabaseOps is the narrow database-provisioning interface localNode needs.
// Satisfied by the db package once wired; injected via SetDatabaseOps so that
// NewLocalNode's signature stays stable (DB ops are config-gated/optional).
type LocalDatabaseOps interface {
	Create(ctx context.Context, dbName, dbUser, password string) (host string, port int32, err error)
	Drop(ctx context.Context, dbName, dbUser string) error
	RotatePassword(ctx context.Context, dbUser, password string) error
}

// localNode delegates to an in-process lifecycle controller (the co-located
// NA node). No network hop.
type localNode struct {
	ctrl      lifecycle.Controller
	prov      LocalProvisioner
	files     LocalFileStore
	backups   LocalBackupManager
	console   LocalConsole
	logs      LocalLogs
	installer LocalInstaller
	databases LocalDatabaseOps // optional; set via SetDatabaseOps
	tmpDir    string           // directory for streaming temp spools (world-import)

	// dirSize measures <dataRoot>/<id> on this box; optional, set via SetDirSize.
	// Unset means "this node cannot measure" — DirSizeMB errors rather than
	// reporting a zero, so an unwired node can never be mistaken for an empty one.
	dirSize func(id string) (mb int64, exists bool, err error)

	// diagnoseProbe collects a lag diagnosis on this box; optional, set via
	// SetDiagnoseProbe. Unset means "this node cannot measure" — Diagnose
	// errors rather than returning an empty Snapshot, exactly like dirSize
	// above: an unwired node must never be mistaken for a clean diagnosis.
	diagnoseProbe func(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error)
}

// NewLocalNode returns a NodeClient backed by the in-process controller and
// provisioner. tmpDir is used as a spool directory for ImportWorld.
func NewLocalNode(ctrl lifecycle.Controller, prov LocalProvisioner, files LocalFileStore, backups LocalBackupManager, console LocalConsole, logs LocalLogs, installer LocalInstaller, tmpDir string) *localNode {
	return &localNode{ctrl: ctrl, prov: prov, files: files, backups: backups, console: console, logs: logs, installer: installer, tmpDir: tmpDir}
}

func (n *localNode) EnsureRunning(ctx context.Context, id string) (string, error) {
	return n.ctrl.EnsureRunning(ctx, id)
}

func (n *localNode) StartAsyncSpec(ctx context.Context, spec store.Server) error {
	return n.ctrl.StartAsync(ctx, spec.ID)
}

func (n *localNode) HibernateID(ctx context.Context, id string) error {
	return n.ctrl.Hibernate(ctx, id)
}

func (n *localNode) RestartSpec(ctx context.Context, spec store.Server) error {
	if err := n.ctrl.Hibernate(ctx, spec.ID); err != nil {
		return err
	}
	return n.ctrl.StartAsync(ctx, spec.ID)
}

func (n *localNode) HibernateAsyncID(ctx context.Context, id string) error {
	return n.ctrl.HibernateAsync(ctx, id)
}

func (n *localNode) RestartAsyncSpec(ctx context.Context, spec store.Server) error {
	return n.ctrl.RestartAsync(ctx, spec.ID)
}

func (n *localNode) ProvisionSpec(ctx context.Context, spec store.Server, usedPorts []int) (string, error) {
	return n.prov.Provision(ctx, spec, usedPorts)
}

func (n *localNode) ProvisionFreshSpec(ctx context.Context, spec store.Server, usedPorts []int) (string, error) {
	return n.prov.ProvisionFresh(ctx, spec, usedPorts)
}

func (n *localNode) DeprovisionID(ctx context.Context, id string) error {
	// Предполагает стандартное имя контейнера mc_<id>: подпись принимает только id,
	// поэтому нестандартное имя (raw API) не поддерживается — контейнер осиротеет.
	// Phase C может пробросить реальное имя через specOf. Панель всегда использует mc_<id>.
	return n.prov.Deprovision(ctx, store.Server{ID: id, Container: "mc_" + id})
}

// DeprovisionKeepBackupID mirrors DeprovisionID but routes to
// prov.DeprovisionKeepBackup, preserving the backup directory (Task B5).
func (n *localNode) DeprovisionKeepBackupID(ctx context.Context, id string) error {
	return n.prov.DeprovisionKeepBackup(ctx, store.Server{ID: id, Container: "mc_" + id})
}

// ClearID on the control node's own leg is in process, so it is strict at the
// source: the provisioner's Clear returns every removal it could not do and
// refuses while mc_<id> runs — no after-the-fact check needed.
func (n *localNode) ClearID(ctx context.Context, id string) error {
	return n.prov.Clear(ctx, store.Server{ID: id, Container: "mc_" + id})
}

// RenameServer on the control node's own servers: the provisioner only.
// It takes NO controller locks — the orchestrator (api.RenameServer) holds
// both ids' locks for the whole operation and they are non-reentrant. There
// is no agent store here: the registry cache IS this node's store, and the
// orchestrator re-keys it after its commit.
func (n *localNode) RenameServer(ctx context.Context, oldID, newID string) error {
	return n.prov.Rename(ctx, oldID, newID)
}

// CapacitySnapshot on the in-process node cannot fail: there is no transport
// between the caller and the controller.
func (n *localNode) CapacitySnapshot(context.Context) (lifecycle.CapacitySnapshot, error) {
	return n.ctrl.CapacitySnapshot(), nil
}

func (n *localNode) ListFiles(ctx context.Context, id, path string) ([]FileEntry, error) {
	return n.files.List(id, path)
}

func (n *localNode) StatPath(_ context.Context, id, path string) (StatResult, error) {
	return n.files.Stat(id, path)
}

func (n *localNode) ReadFile(ctx context.Context, id, path string) ([]byte, bool, error) {
	return n.files.Read(id, path)
}

func (n *localNode) GetServerBuild(_ context.Context, spec store.Server) (ServerBuild, error) {
	build, jar := n.prov.InstalledJar(spec)
	return ServerBuild{Build: build, Jar: jar}, nil
}

func (n *localNode) WriteFile(ctx context.Context, id, path string, content []byte) error {
	return n.files.Write(id, path, content)
}

func (n *localNode) CreateFile(ctx context.Context, id, path string, content []byte) error {
	return n.files.Create(id, path, content)
}

func (n *localNode) DeleteFile(ctx context.Context, id, path string) error {
	return n.files.Delete(id, path)
}

func (n *localNode) RunCommand(ctx context.Context, id, cmd string) (string, error) {
	return n.console.Run(ctx, id, cmd)
}

// Delivery values reported by RunConsoleCommand. An EMPTY delivery on the wire
// means an agent older than the field and MUST be read as DeliveryRCON.
const (
	DeliveryConsole = "console"
	DeliveryRCON    = "rcon"
)

// RunConsoleCommand delivers cmd to the server's real console when the
// container has a console-in pipe, and falls back to RCON when it does not.
// The console path returns no output on purpose: everything the command
// prints — including a plugin's asynchronous reply, which the RCON sender
// drops — goes to the container log, which the panel already tails.
func (n *localNode) RunConsoleCommand(ctx context.Context, id, cmd string) (string, string, error) {
	err := n.console.SendToConsole(ctx, id, cmd)
	if err == nil {
		return "", DeliveryConsole, nil
	}
	if !errors.Is(err, lifecycle.ErrConsoleUnsupported) {
		return "", "", err
	}
	out, err := n.console.Run(ctx, id, cmd)
	if err != nil {
		return "", "", err
	}
	return out, DeliveryRCON, nil
}

func (n *localNode) ServerLogs(ctx context.Context, id, cursor string, tail int) ([]string, string, bool, error) {
	if n.logs == nil {
		return nil, cursor, true, nil
	}
	return n.logs.TailLogs(ctx, id, cursor, tail)
}

func (n *localNode) ResetWorld(ctx context.Context, spec store.Server) error {
	return n.prov.ResetWorld(ctx, spec)
}

func (n *localNode) BeginInstall(ctx context.Context, spec store.Server) (bool, error) {
	return n.installer.Begin(spec), nil
}

// SetDirSize wires the on-box measurer for this node's data root (in prod:
// provision.DirSizeMB over <dataRoot>/<id>). Optional, like SetDatabaseOps, so
// NewLocalNode's signature stays stable.
func (n *localNode) SetDirSize(fn func(id string) (int64, bool, error)) {
	n.dirSize = fn
}

func (n *localNode) DirSizeMB(_ context.Context, id string) (int64, bool, error) {
	if n.dirSize == nil {
		return 0, false, errors.New("cluster: local node has no disk measurer wired")
	}
	return n.dirSize(id)
}

// SetDiagnoseProbe wires the on-box lag-diagnosis prober for this node.
// Optional, like SetDirSize/SetDatabaseOps, so NewLocalNode's signature stays
// stable.
//
// In prod, fn composes diagnose.PlatformProbe (container stats + the JVM
// exporter) and, when includeContent is true, diagnose.ContentProbe (RCON
// census) into one diagnose.Snapshot for id.
//
// ContentProbe.Measure's fourth argument, levelName, is load-bearing and
// fn is responsible for it: an empty levelName makes ContentProbe refuse
// outright (Absent, zero RCON calls) rather than guess "world" — this
// project already lost a customer's live world once to exactly that
// hardcoded guess (world-import-inert-level-name). fn's own source for
// levelName should be <dataRoot>/<id>/server.properties's level-name key
// read fresh off this box's disk, NOT a possibly-stale desired-state copy:
// a remote agent node is DB-less (ServerSpec doc comment, cluster.proto) and
// GetServerBuild's doc comment already documents its AgentStore spec copy as
// potentially days-old, for the same reason ResetWorld/hardcore.go
// (provision.go:513, hardcore.go:38) read srv.Properties["level-name"] from
// the spec they were handed rather than trusting a cache. If
// server.properties cannot be read or carries no level-name line, fn must
// pass "" through unchanged and let ContentProbe's own refusal produce the
// Absent reason — never substitute a guessed default here, even the itzg
// default of "world" that ResetWorld safely falls back to for a DIFFERENT
// operation (deleting world dirs, where "world" not existing is a no-op; an
// RCON command aimed at the wrong world is not).
func (n *localNode) SetDiagnoseProbe(fn func(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error)) {
	n.diagnoseProbe = fn
}

func (n *localNode) Diagnose(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error) {
	if n.diagnoseProbe == nil {
		return diagnose.Snapshot{}, errors.New("cluster: local node has no diagnose prober wired")
	}
	return n.diagnoseProbe(ctx, id, includeContent)
}

func (n *localNode) CreateBackup(ctx context.Context, id, kind string) (BackupMeta, error) {
	return n.backups.CreateBackup(ctx, id, kind)
}

// CreateTransferSnapshot delegates to the SAME LocalBackupManager.CreateBackup
// as CreateBackup above — the local (co-located) leg is already safe: main.go's
// clusterBackupManager.CreateBackup calls backup.Manager.CreateFile, which
// neither persists a central-DB row nor prunes retention (see NodeClient's
// CreateTransferSnapshot doc comment). Unlike the remote leg (remoteNode),
// there is no separate unsafe primitive to avoid here.
func (n *localNode) CreateTransferSnapshot(ctx context.Context, id string) (BackupMeta, error) {
	return n.backups.CreateBackup(ctx, id, "")
}

// DeleteTransferSnapshot delegates to LocalBackupManager.DeleteFile — unlike
// CreateTransferSnapshot, the local leg's existing DeleteBackup is NOT safe
// to reuse here: it requires a successful store.GetBackup first, and a
// transfer snapshot has no store row (task-7 review IMPORTANT finding 1).
// DeleteFile (backup.Manager.DeleteFile) removes the archive by its known
// canonical path with no store round-trip at all.
func (n *localNode) DeleteTransferSnapshot(ctx context.Context, id, backupID string) error {
	return n.backups.DeleteFile(ctx, id, backupID)
}

// DownloadTransferSnapshot delegates to LocalBackupManager.OpenFile — the same
// reasoning as DeleteTransferSnapshot above, applied to the read leg: the
// local node's DownloadBackup goes through LocalBackupManager.Open
// (backup.Manager.Open), which calls store.GetBackup FIRST and returns
// ErrNotFound before opening anything when there is no row. A transfer
// snapshot never has one (CreateFile does not insert), and on the CONTROL
// node that store is central Postgres with no filesystem-scan fallback — so
// DownloadBackup here is a guaranteed failure, which is precisely what
// 2026-07-30's first production migration hit. OpenFile
// (backup.Manager.OpenFile) reads the archive at its known canonical path
// with no store round-trip at all.
func (n *localNode) DownloadTransferSnapshot(ctx context.Context, id, backupID string, w io.Writer) error {
	rc, _, err := n.backups.OpenFile(ctx, id, backupID)
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = io.Copy(w, rc)
	return err
}

func (n *localNode) ListBackups(ctx context.Context, id string) ([]BackupMeta, error) {
	return n.backups.ListBackups(ctx, id)
}

func (n *localNode) RestoreBackup(ctx context.Context, id, backupID string) error {
	return n.backups.RestoreBackup(ctx, id, backupID)
}

func (n *localNode) DeleteBackup(ctx context.Context, id, backupID string) error {
	return n.backups.DeleteBackup(ctx, id, backupID)
}

// importWorldCap is the maximum spool size for an ImportWorld call on a local
// node (512 MiB). It mirrors the cap enforced by the remote NodeServer handler
// in clustersvc so the local path is not a disk-fill vector. ImportWorld is a
// USER-supplied world upload — abuse surface — so it stays small and is
// untouched by nodeTransferCap below.
const importWorldCap = 512 << 20

// nodeTransferCap bounds ImportServerData and ImportBackup: INTERNAL
// transfers between OUR OWN nodes during a server move, not user uploads. A
// move's own plan caps a server at maxMoveMB = 20480 MiB (20 GiB) — at the old
// importWorldCap value (512 MiB, shared with the user-upload path before this
// change), moving any server bigger than that was impossible outright: the
// receiving node's spool loop rejected the stream partway through. 20 GiB is
// not below that 20480 MiB ceiling, so a full-size move can actually complete
// (Task 3 review, node-rebalance 2026-07-28).
const nodeTransferCap = 20 << 30 // 20 GiB

// DownloadBackup opens the backup archive and copies it to w.
func (n *localNode) DownloadBackup(ctx context.Context, id, backupID string, w io.Writer) error {
	rc, _, err := n.backups.Open(ctx, id, backupID)
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = io.Copy(w, rc)
	return err
}

// DownloadFile opens the jailed file and copies it to w.
func (n *localNode) DownloadFile(ctx context.Context, id, path string, w io.Writer) error {
	rc, _, err := n.files.Open(id, path)
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = io.Copy(w, rc)
	return err
}

// ImportWorld spools r to a temp file under tmpDir, then calls
// backups.ImportArchive. The spool is capped at importWorldCap (512 MiB) —
// one byte past the cap is read as a sentinel; if it is reached the spool is
// abandoned and an error is returned (matching the remote NodeServer path).
// The temp file is always removed after the call.
func (n *localNode) ImportWorld(ctx context.Context, id string, r io.Reader) error {
	tmpPath, err := spoolToTempFile(r, n.tmpDir, "world-import-*", importWorldCap)
	if tmpPath != "" {
		defer os.Remove(tmpPath)
	}
	if err != nil {
		if errors.Is(err, errSpoolTooLarge) {
			return fmt.Errorf("cluster: ImportWorld: archive exceeds %d MiB cap", importWorldCap>>20)
		}
		return fmt.Errorf("cluster: ImportWorld: %w", err)
	}
	return n.backups.ImportArchive(ctx, id, tmpPath)
}

// StageWorldImport spools r like ImportWorld — same cap, same answer past it —
// then stages it with backups.StageArchive: extracted beside the data dir,
// which stays as it is. Nothing here takes a lock: on this node the caller's
// guard keeps a server's imports apart, and its commit runs to the end under
// the lifecycle lock before the guard is let go.
func (n *localNode) StageWorldImport(ctx context.Context, id string, r io.Reader) error {
	tmpPath, err := spoolToTempFile(r, n.tmpDir, "world-import-*", importWorldCap)
	if tmpPath != "" {
		defer os.Remove(tmpPath)
	}
	if err != nil {
		if errors.Is(err, errSpoolTooLarge) {
			return fmt.Errorf("cluster: StageWorldImport: archive exceeds %d MiB cap", importWorldCap>>20)
		}
		return fmt.Errorf("cluster: StageWorldImport: %w", err)
	}
	return n.backups.StageArchive(ctx, id, tmpPath)
}

// CommitWorldImport swaps the staged import in (backups.CommitStaged).
func (n *localNode) CommitWorldImport(ctx context.Context, id string) error {
	return n.backups.CommitStaged(ctx, id)
}

// DiscardWorldImport drops the staged import (backups.DiscardStaged).
func (n *localNode) DiscardWorldImport(ctx context.Context, id string) error {
	return n.backups.DiscardStaged(ctx, id)
}

// ImportServerData spools r to a temp file under tmpDir (capped at
// nodeTransferCap — this is a node-to-node transfer, not a user upload), then
// calls backups.ImportArchive, which extracts to <dataRoot>/<id>. Mirrors
// ImportWorld.
func (n *localNode) ImportServerData(ctx context.Context, id string, r io.Reader) error {
	tmpPath, err := spoolToTempFile(r, n.tmpDir, "data-import-*", nodeTransferCap)
	if tmpPath != "" {
		defer os.Remove(tmpPath)
	}
	if err != nil {
		if errors.Is(err, errSpoolTooLarge) {
			return fmt.Errorf("cluster: ImportServerData: archive exceeds %d MiB cap", nodeTransferCap>>20)
		}
		return fmt.Errorf("cluster: ImportServerData: %w", err)
	}
	// Trusted path: the archive is ours, not a customer upload (2026-09-20).
	return n.backups.ImportNodeArchive(ctx, id, tmpPath)
}

// ImportBackup spools r to a temp file under tmpDir (capped at
// nodeTransferCap — this is a node-to-node transfer, not a user upload), then
// calls backups.ImportBackupArchive, which places it at
// <backupRoot>/<id>/<backupID>.tar.gz without extracting it. Mirrors
// ImportServerData/ImportWorld.
func (n *localNode) ImportBackup(ctx context.Context, id, backupID string, r io.Reader) error {
	tmpPath, err := spoolToTempFile(r, n.tmpDir, "backup-import-*", nodeTransferCap)
	if tmpPath != "" {
		defer os.Remove(tmpPath)
	}
	if err != nil {
		if errors.Is(err, errSpoolTooLarge) {
			return fmt.Errorf("cluster: ImportBackup: archive exceeds %d MiB cap", nodeTransferCap>>20)
		}
		return fmt.Errorf("cluster: ImportBackup: %w", err)
	}
	return n.backups.ImportBackupArchive(ctx, id, backupID, tmpPath)
}

// UploadMod streams r to relPath inside the server's data dir.
func (n *localNode) UploadMod(_ context.Context, id, relPath string, r io.Reader, capBytes, expectedSize int64) error {
	_, err := n.files.WriteStream(id, relPath, r, capBytes, expectedSize)
	return err
}

func (n *localNode) RenamePath(_ context.Context, id, from, to string) error {
	return n.files.Rename(id, from, to)
}
func (n *localNode) Mkdir(_ context.Context, id, path string) error {
	return n.files.Mkdir(id, path)
}
func (n *localNode) CopyPath(_ context.Context, id, from, to string, maxBytes int64) (int64, error) {
	return n.files.Copy(id, from, to, maxBytes)
}

// ExtractArchive delegates to the backup manager, which owns the jailed
// extraction (os.Root) and the cap/entry enforcement.
func (n *localNode) ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	return n.backups.ExtractArchive(ctx, serverID, archiveRel, destRel, capBytes, maxEntries)
}

// SetDatabaseOps wires optional database-provisioning capabilities into the
// local node. Call this after construction when the MySQL feature is enabled;
// the node is functional without it (all DB methods return an error).
func (n *localNode) SetDatabaseOps(d LocalDatabaseOps) {
	n.databases = d
}

func (n *localNode) CreateDatabase(ctx context.Context, _ /*serverID*/, dbName, dbUser, password string) (string, int32, error) {
	if n.databases == nil {
		return "", 0, fmt.Errorf("database ops not configured on this node")
	}
	return n.databases.Create(ctx, dbName, dbUser, password)
}

func (n *localNode) DropDatabase(ctx context.Context, _ /*serverID*/, dbName, dbUser string) error {
	if n.databases == nil {
		return fmt.Errorf("database ops not configured on this node")
	}
	return n.databases.Drop(ctx, dbName, dbUser)
}

func (n *localNode) RotateDatabasePassword(ctx context.Context, _ /*serverID*/, dbUser, password string) error {
	if n.databases == nil {
		return fmt.Errorf("database ops not configured on this node")
	}
	return n.databases.RotatePassword(ctx, dbUser, password)
}
