package clustersvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	"mchost/internal/dbprov"
	"mchost/internal/diagnose"
	"mchost/internal/files"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// ── Narrow interfaces for B2a deps ──────────────────────────────────────────

// FileEntry is a directory listing entry (mirrors files.FileEntry without
// importing the files package into clustersvc). A zero ModTime means this node
// could not determine one; it goes on the wire as 0, never as a negative epoch.
type FileEntry struct {
	Name    string
	IsDir   bool
	Size    int64
	ModTime time.Time
}

// StatResult mirrors files.StatResult. Truncated means the node's walk stopped
// at its entry bound.
type StatResult struct {
	Files     int64
	Dirs      int64
	Bytes     int64
	Truncated bool
}

// FileOps is the narrow interface for file management operations.
type FileOps interface {
	List(serverID, path string) ([]FileEntry, error)
	Read(serverID, path string) ([]byte, bool, error)
	Write(serverID, path string, content []byte) error
	// Create writes content to a NEW file at path, refusing
	// (files.ErrDestinationExists) when anything already occupies it —
	// Write's exclusive-create twin.
	Create(serverID, path string, content []byte) error
	Delete(serverID, path string) error
	// Stat recursively measures path under the server's data dir, bounded by
	// the store's entry cap.
	Stat(serverID, path string) (StatResult, error)
	// WriteStream streams r into the server's data dir, enforcing capBytes.
	// expectedSize, when positive, is the declared upload size; a mismatch
	// against the bytes actually written is rejected (files.ErrIncompleteUpload).
	WriteStream(serverID, path string, r io.Reader, capBytes, expectedSize int64) (int64, error)
	// Open returns a streaming reader for a regular file under the jail plus its
	// size. The caller must Close the reader.
	Open(serverID, path string) (io.ReadCloser, int64, error)
	// Rename moves/renames a file or directory within the jail.
	Rename(serverID, from, to string) error
	// Mkdir creates a directory (and parents) within the jail.
	Mkdir(serverID, path string) error
	// Copy recursively copies from→to within the jail, bounded by maxBytes.
	// Returns the bytes copied.
	Copy(serverID, from, to string, maxBytes int64) (int64, error)
}

// ConsoleOp runs a single command against a server's RCON console.
type ConsoleOp interface {
	Run(ctx context.Context, gameAddr, command string) (string, error)
}

// ConsolePipeOp writes a command to a server's console-in pipe, keyed by
// CONTAINER NAME (unlike ConsoleOp, which is keyed by game addr because RCON
// needs a port). Satisfied by *lifecycle.dockerEngine. nil → this node has no
// pipe delivery and every command answers over RCON.
type ConsolePipeOp interface {
	SendToConsole(ctx context.Context, name, cmd string) error
}

// LogsOp returns container log lines (keyed by container name). Satisfied by *lifecycle.dockerEngine.
type LogsOp interface {
	TailLogs(ctx context.Context, name, since string, tail int) (lines []string, cursor string, missing bool, err error)
}

// BackupInfo carries backup metadata (mirrors backup.Backup without importing
// the backup package into clustersvc).
type BackupInfo struct {
	ID        string
	ServerID  string
	CreatedAt time.Time
	SizeBytes int64
	// Kind is what this node knows of the backup's kind (backup.Kind*): the
	// kind its Create carried while the node remembers it, or "preop" for an
	// archive found carrying the safety-snapshot label; empty otherwise.
	Kind string
}

// BackupOps is the narrow interface for backup management.
type BackupOps interface {
	// Create snapshots the server's data dir and records it in this node's
	// own index. It never prunes: retention belongs to the control plane
	// alone (bak-02 — see backupManagerAdapter.Create). kind is the kind the
	// control plane records (backup.Kind*): an operation's safety snapshot is
	// labelled for the offsite mirror (backup.SnapshotMtime).
	Create(ctx context.Context, serverID, kind string) (BackupInfo, error)
	// CreateFile snapshots the server's data dir WITHOUT persisting backup
	// metadata — unlike Create. Used for CreateTransferSnapshot
	// (node-rebalance): a server-move's transient world snapshot must never
	// persist as a customer-visible backup, nor count toward retention
	// (task-6 review IMPORTANT finding 4, from when Create still pruned on
	// agents and would have deleted the customer's OLDEST real backup to
	// make room for the ephemeral one).
	CreateFile(ctx context.Context, serverID string) (BackupInfo, error)
	List(ctx context.Context, serverID string) ([]BackupInfo, error)
	Restore(ctx context.Context, serverID, backupID string) error
	Delete(ctx context.Context, serverID, backupID string) error
	// Open returns a ReadCloser over the backup archive and its size in bytes.
	// Returns backup.ErrNotFound (or equivalent) when the backup does not exist.
	// ctx is propagated to the underlying store lookup.
	Open(ctx context.Context, serverID, backupID string) (io.ReadCloser, int64, error)
	// ImportArchive extracts a user-supplied zip/tar.gz archive into the server's
	// data directory (staging-then-swap). May return backup.ErrTooLarge or
	// backup.ErrBadArchive for client-attributable failures.
	ImportArchive(ctx context.Context, serverID, archivePath string) error
	// ImportNodeArchive is ImportArchive for an archive another of OUR OWN
	// nodes produced during a server move: same staging-then-swap, but exempt
	// from the customer-upload byte/entry caps (backup.nodeExtractCap). Only
	// ImportServerData may use it — ImportWorld carries a customer's file.
	ImportNodeArchive(ctx context.Context, serverID, archivePath string) error
	// StageArchive, CommitStaged and DiscardStaged are ImportArchive in two
	// phases, for StageWorldImport / CommitWorldImport / DiscardWorldImport
	// (R-N4 B7b): the archive is extracted beside the data dir first — same
	// caps, same jail, the same backup.ErrTooLarge / ErrBadArchive — and swapped
	// in only by CommitStaged, which answers backup.ErrNoStagedImport when
	// nothing is staged.
	StageArchive(ctx context.Context, serverID, archivePath string) error
	CommitStaged(ctx context.Context, serverID string) error
	DiscardStaged(ctx context.Context, serverID string) error
	// ImportBackupArchive places a backup archive (streamed in from another
	// node during a server move) at this node's canonical path for backupID
	// under serverID — <backupRoot>/<serverID>/<backupID>.tar.gz — without
	// extracting it. Used by ImportBackup so the archives follow the backups
	// DB rows (which already carry that path and survive the node change).
	ImportBackupArchive(ctx context.Context, serverID, backupID, archivePath string) error
	// ExtractArchive extracts an archive that already lives under the
	// server's data dir into destRel next to it, merging with what's already
	// there — unlike ImportArchive, which replaces the whole data dir. capBytes
	// and maxEntries are computed by the control plane and travel down as-is:
	// this node clamps them to its own ceiling but never invents its own
	// value (2026-09-06 incident — see the proto doc comment on
	// ExtractArchiveReq for the failure this avoids).
	ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error)
	// RekeyServer moves this node's backup index from oldID to newID after a
	// rename moved <backupRoot>/<oldID> to <backupRoot>/<newID> (ADR-0083,
	// final review I1). In-memory only; the files already moved.
	RekeyServer(oldID, newID string)
	// ForgetServer drops this node's in-memory backup index for serverID
	// (orphan-guard review, M-4). In-memory only, and it never touches a file:
	// it runs when the server is deprovisioned here — its archives deleted, or
	// kept for the offsite mirror by the free-tier reaper, where the disk scan
	// still finds them — and when a server is being created under the id,
	// which moves anything left there aside. An index that outlived its files
	// listed a previous owner's backups under the id, and the adoption sweep
	// recorded them as the new owner's.
	ForgetServer(serverID string)
}

// InstallOp starts an async modpack install.
type InstallOp interface {
	Begin(srv store.Server) bool
}

// DatabaseOps is the narrow interface for per-server database provisioning.
type DatabaseOps interface {
	// Create creates the database and user, returning the plugin-facing host
	// and port the server should connect on. A database or user that already
	// exists is refused (dbprov.ErrExists), never adopted (sec-02).
	Create(ctx context.Context, dbName, dbUser, password string) (host string, port int32, err error)
	// Drop removes the database and user.
	Drop(ctx context.Context, dbName, dbUser string) error
	// RotatePassword changes the password for the given user.
	RotatePassword(ctx context.Context, dbUser, password string) error
}

// ── Controller/Provisioner interfaces (unchanged from Task 1) ────────────────

// Controller is the narrow interface the NodeServer requires from the agent's
// lifecycle controller.
type Controller interface {
	StartAsync(ctx context.Context, id string) error
	Hibernate(ctx context.Context, id string) error
	HibernateAsync(ctx context.Context, id string) error
	RestartAsync(ctx context.Context, id string) error
	CapacitySnapshot() lifecycle.CapacitySnapshot
	// WithServerLock runs fn while holding the server's per-server lock
	// (ADR-0083's RenameServer holds it for both ids, in sorted order, so
	// reconcile — which TryLocks the same lock — stays off both ids for the
	// duration). Satisfied by the agent's *lifecycle.controller.
	WithServerLock(id string, fn func() error) error
}

// Provisioner is the narrow interface the NodeServer requires for container
// lifecycle management.
type Provisioner interface {
	Provision(ctx context.Context, srv store.Server, usedPorts []int) (string, error)
	// ProvisionFresh is Provision for a server that is being created — what
	// the Provision RPC calls when StartRequest.fresh is set. It moves a
	// leftover data/backup dir under the id aside first.
	ProvisionFresh(ctx context.Context, srv store.Server, usedPorts []int) (string, error)
	// ReleasePort frees the in-flight reservation Provision took for port once
	// the addr is recorded (it is then covered by UsedPorts).
	ReleasePort(port int)
	Deprovision(ctx context.Context, srv store.Server) error
	// DeprovisionKeepBackup removes the container + data dir like Deprovision
	// but preserves the backup directory (Task B5's free-tier reaper).
	DeprovisionKeepBackup(ctx context.Context, srv store.Server) error
	ResetWorld(ctx context.Context, srv store.Server) error
	// InstalledJar reports the jar on this node's disk for srv ("" = unknown).
	// Satisfied by *provision.Provisioner without importing that package.
	InstalledJar(srv store.Server) (build, jar string)
	// Rename moves a stopped server's container, data dir and backup dir from
	// oldID to newID on this node (ADR-0083). Satisfied by
	// *provision.Provisioner.
	Rename(ctx context.Context, oldID, newID string) error
}

// ── NodeServer ───────────────────────────────────────────────────────────────

// NodeServer implements clusterv1.NodeServiceServer. The control-plane calls
// these RPCs to drive the agent's local data-plane.
type NodeServer struct {
	clusterv1.UnimplementedNodeServiceServer

	ctrl  Controller
	prov  Provisioner
	store *AgentStore

	// B2a optional deps — nil means the RPC returns Unimplemented.
	files       FileOps
	console     ConsoleOp
	consolePipe ConsolePipeOp
	logs        LogsOp
	backups     BackupOps
	installer   InstallOp
	databases   DatabaseOps

	// tmpDir is used for spooling import/upload archives.
	// Defaults to os.TempDir() if not set.
	tmpDir string

	// dirSize measures <dataRoot>/<id> on this box. nil → DirSize returns
	// Unimplemented, which the control side reads as "unknown", not as 0 MB.
	dirSize func(serverID string) (mb int64, exists bool, err error)

	// containerStatus reads a container's state from this node's engine —
	// withDataDirLock's running check. nil → only the lock applies (tests;
	// cmd/controlplane/agent.go wires the engine's Status).
	containerStatus func(ctx context.Context, name string) (lifecycle.ContainerStatus, error)

	// diagnoseProbe collects a lag diagnosis for a server on this box. nil →
	// Diagnose returns Unimplemented — same contract as dirSize above, and
	// the exact gap Task 8b closes: before this field existed, EVERY agent
	// node answered Unimplemented for Diagnose unconditionally (no method at
	// all), which is worse than dirSize's pre-2026-07-26 state because there
	// was no way to wire it AT ALL, not just an unset default.
	diagnoseProbe func(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error)

	// renameTimeoutOverride, when nonzero, replaces renameNodeTimeout as the
	// per-step budget RenameServer's forward call and its rollback each get.
	// Set only via WithRenameNodeTimeout (test-only — production always runs
	// with the zero value and gets the real default).
	renameTimeoutOverride time.Duration
}

// Option is a functional option for NewNodeServer.
type Option func(*NodeServer)

// WithFileOps wires the file operations dep.
func WithFileOps(f FileOps) Option { return func(n *NodeServer) { n.files = f } }

// WithConsoleOp wires the RCON console dep.
func WithConsoleOp(c ConsoleOp) Option { return func(n *NodeServer) { n.console = c } }

// WithConsolePipeOp wires console-in pipe delivery (the server's real console).
func WithConsolePipeOp(p ConsolePipeOp) Option { return func(n *NodeServer) { n.consolePipe = p } }

// WithLogsOp wires the container log-tail dep.
func WithLogsOp(l LogsOp) Option { return func(n *NodeServer) { n.logs = l } }

// WithBackupOps wires the backup management dep.
func WithBackupOps(b BackupOps) Option { return func(n *NodeServer) { n.backups = b } }

// WithInstallOp wires the installer dep.
func WithInstallOp(i InstallOp) Option { return func(n *NodeServer) { n.installer = i } }

// WithDatabaseOps wires the database provisioning dep.
func WithDatabaseOps(d DatabaseOps) Option { return func(n *NodeServer) { n.databases = d } }

// WithDirSize wires the on-box disk measurer used by the DirSize RPC (in prod:
// provision.DirSizeMB over <dataRoot>/<id>).
func WithDirSize(fn func(serverID string) (int64, bool, error)) Option {
	return func(n *NodeServer) { n.dirSize = fn }
}

// WithDiagnoseProbe wires the on-box lag-diagnosis prober used by the
// Diagnose RPC (in prod: cmd/controlplane's newDiagnoseProbe, composing
// diagnose.PlatformProbe + diagnose.ContentProbe from this node's own
// container-stats/GC/heap/RCON readers — the same production wiring
// cluster.localNode.SetDiagnoseProbe uses on the control node's own
// co-located server). Optional, like WithDirSize; unset means Diagnose
// answers Unimplemented.
func WithDiagnoseProbe(fn func(ctx context.Context, id string, includeContent bool) (diagnose.Snapshot, error)) Option {
	return func(n *NodeServer) { n.diagnoseProbe = fn }
}

// WithContainerStatus wires the engine's container-state read that
// RestoreBackup, ResetWorld, ImportWorld and ImportServerData consult before
// touching /data (in prod: the agent's docker engine Status). See
// withDataDirLock.
func WithContainerStatus(fn func(ctx context.Context, name string) (lifecycle.ContainerStatus, error)) Option {
	return func(n *NodeServer) { n.containerStatus = fn }
}

// WithTmpDir sets the directory used for spooling world-import and mod-upload
// archives. Defaults to os.TempDir() when not set.
func WithTmpDir(dir string) Option { return func(n *NodeServer) { n.tmpDir = dir } }

// NewNodeServer constructs a NodeServer backed by the given controller,
// provisioner, and in-memory agent registry.
func NewNodeServer(ctrl Controller, prov Provisioner, store *AgentStore, opts ...Option) *NodeServer {
	n := &NodeServer{ctrl: ctrl, prov: prov, store: store}
	for _, o := range opts {
		o(n)
	}
	if n.tmpDir == "" {
		n.tmpDir = os.TempDir()
	}
	return n
}

// ── Task 1 RPCs (unchanged logic) ────────────────────────────────────────────

// Provision allocates a container for the given spec and returns its addr.
// The spec is upserted into the agent registry; on success the addr is stored.
//
// StartRequest.fresh — set by the control plane only when the server is being
// created — takes the provisioner's fresh path, which moves anything already
// at the server's data or backup dir aside before the container is created.
// Without it (a move's target, a control plane older than the field) the data
// dir is taken as the server's own. A fresh-path refusal (something that is
// not a plain directory at the path) stays Internal: it is an operator's
// problem, never the "not available in this region" FailedPrecondition below.
func (n *NodeServer) Provision(ctx context.Context, req *clusterv1.StartRequest) (*clusterv1.ServerAddr, error) {
	srv := cluster.StoreFromSpec(req.Spec)
	n.store.Put(srv)
	provisionFn := n.prov.Provision
	if req.GetFresh() {
		provisionFn = n.prov.ProvisionFresh
		// A server being created has no backups here: whatever the index
		// still lists under the id is a previous server's, and the fresh path
		// is about to move its files aside (BackupOps.ForgetServer).
		n.forgetBackups(srv.ID)
	}
	addr, err := provisionFn(ctx, srv, n.store.UsedPorts())
	if err != nil {
		// A missing CF_API_KEY on this node is a config gap, not an internal
		// fault — FailedPrecondition survives the cluster RPC so the control
		// plane can tell the user honestly instead of a generic 500.
		if errors.Is(err, provision.ErrCurseForgeDisabled) {
			return nil, status.Errorf(codes.FailedPrecondition, "provision %s: %v", srv.ID, err)
		}
		return nil, status.Errorf(codes.Internal, "provision %s: %v", srv.ID, err)
	}
	n.store.SetAddr(srv.ID, addr)
	// The reservation lives in THIS process's allocator; the control node's
	// ReleasePort after this RPC frees its own, not ours. Once SetAddr has run
	// the port is covered by UsedPorts, so hold it no longer — a leaked
	// reservation makes the first re-provision skip the server's own port.
	if port, perr := provision.HostPort(addr); perr == nil {
		n.prov.ReleasePort(port)
	}
	return &clusterv1.ServerAddr{Addr: addr}, nil
}

// Deprovision removes the container and evicts the server from the registry
// and from this node's backup index.
func (n *NodeServer) Deprovision(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	id := req.Id
	n.prov.Deprovision(ctx, store.Server{ID: id, Container: "mc_" + id}) //nolint:errcheck
	n.store.Remove(id)
	n.forgetBackups(id)
	return &clusterv1.Empty{}, nil
}

// forgetBackups drops id from this node's backup index (BackupOps.ForgetServer),
// when backups are wired at all.
func (n *NodeServer) forgetBackups(id string) {
	if n.backups != nil {
		n.backups.ForgetServer(id)
	}
}

// DeprovisionKeepBackup removes the container and evicts the server from the
// registry like Deprovision, but preserves the on-disk backup directory
// (Task B5's free-tier reaper: backup-then-delete must not destroy the
// backup it just took before the nightly offsite-mirror cron can copy it to
// R2 — see provision.Provisioner.DeprovisionKeepBackup), set aside on this
// node to <backupRoot>/.orphans/<id>-reaped-<stamp>. The backup INDEX is
// dropped all the same: the kept archives are no longer any server's restore
// points, and once set aside they are no longer under the id for the disk
// scan either.
func (n *NodeServer) DeprovisionKeepBackup(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	id := req.Id
	// The error goes back to control, whose reaper pages on it ("may still
	// be on its node"); the rest runs either way, as before.
	err := n.prov.DeprovisionKeepBackup(ctx, store.Server{ID: id, Container: "mc_" + id})
	n.store.Remove(id)
	n.forgetBackups(id)
	return &clusterv1.Empty{}, err
}

// renameNodeTimeout is the DEFAULT per-step budget RenameServer's forward
// provisioner call and its rollback (rollbackRename) each get their OWN
// fresh copy of (fix round 2, N1): long enough for a real container rename +
// directory move, short enough that a wedged dockerd cannot hold both server
// locks forever. Worst-case total lock hold is therefore 2 *
// renameNodeTimeout (forward budget + rollback's own fresh budget), not just
// one — see rollbackRename's doc comment for why reusing the forward call's
// budget (round 1's original approach) was wrong. Overridable per-NodeServer
// via WithRenameNodeTimeout — test-only.
const renameNodeTimeout = 2 * time.Minute

// RenameServer re-keys a stopped server on this node (ADR-0083): the
// provisioner renames container and dirs, then the agent entry moves with
// its runtime addr and the old id is tombstoned against late snapshot PUTs.
// Both per-server locks are held, in sorted order so a concurrent reverse
// rename cannot deadlock against this one, which also keeps reconcile —
// TryLock on the same locks — away from both ids for the duration.
//
// The locks end with the call; the freeze outlives it (Task 16 fix C1). When
// the forward step may have moved something and the in-handler rollback does
// not come back clean, both ids are frozen (AgentStore.FreezeRename) BEFORE
// the locks are released: the entry can still say old while mc_<old> is
// already mc_<new>, and the agent's reconciler — its ControllerConfig.Moving
// is the freeze — would otherwise reprovision old into an empty world on its
// next tick. The freeze is pair-scoped (Task 16b item 6): a later clean
// RenameServer of either id, in either direction, lifts both ids of the pair
// it was frozen with, and so does REMOVE of either id (AgentStore.Remove). A
// refusal the provisioner raises before touching anything — including the
// pre-check ErrRenameConflict — freezes nothing; the conflict it finds after
// a mutation is ErrRenameConflictMidway and does. The freeze is in memory: an
// agent restart clears it (accepted gap, spec §6).
func (n *NodeServer) RenameServer(ctx context.Context, req *clusterv1.RenameServerRequest) (*clusterv1.Empty, error) {
	oldID, newID := req.GetOldId(), req.GetNewId()
	if oldID == newID || !provision.ValidServerID(oldID) || !provision.ValidServerID(newID) {
		return nil, status.Error(codes.InvalidArgument, "old_id and new_id must differ and be valid server ids")
	}
	first, second := oldID, newID
	if second < first {
		first, second = second, first
	}
	err := n.ctrl.WithServerLock(first, func() error {
		return n.ctrl.WithServerLock(second, func() error {
			// Once both locks are held, a cancelled caller no longer gets to
			// abort anything (fix round 1, I1): sync.Mutex is not FIFO, so a
			// stale forward call can still win a lock after ITS OWN caller
			// gave up, while a legitimate reverse rename is waiting on the
			// same lock — mutating here for a caller that has already gone
			// would race that reverse.
			if cerr := ctx.Err(); cerr != nil {
				return status.FromContextError(cerr).Err()
			}
			// The forward node step runs on a context DETACHED from ctx,
			// with its own bounded timeout: the caller cannot abort a
			// rename half-way through by cancelling, and a wedged dockerd
			// cannot hold both server locks forever.
			opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), n.renameTimeout())
			defer cancel()
			if rerr := n.prov.Rename(opCtx, oldID, newID); rerr != nil {
				// ctx, NOT opCtx: rollbackRename builds its OWN fresh budget
				// from the ORIGINAL caller ctx — see its doc comment (N1).
				err, clean := n.rollbackRename(ctx, oldID, newID, rerr)
				if !clean && !renameRefusedUntouched(rerr) {
					n.freezeRename(oldID, newID)
				}
				return err
			}
			// The provisioner rename already moved everything on disk — a
			// Rekey failure here (both ids already live in the AgentStore)
			// must NOT read as a silent success: the agent entry would stay
			// under the old id with no tombstone, and the orchestrator
			// (api.RenameServer) needs to know to reverse rather than commit
			// a rename the agent never actually re-keyed.
			if !n.store.Rekey(oldID, newID) {
				err, clean := n.rollbackRename(ctx, oldID, newID, errors.New("agent store could not re-key"))
				if !clean {
					n.freezeRename(oldID, newID) // the provisioner DID move everything
				}
				return err
			}
			// The backup index follows the backup dir (final review I1). Only
			// here, after Rekey: a rollback below this point never happens, and
			// every rollback above it follows a failure before anything was
			// re-keyed — "reversing" there would move a LIVE newID's backups
			// onto oldID (Rekey refuses exactly when both ids are live). The
			// orchestrator's reverse is its own RenameServer call and re-keys
			// back through this same line.
			if n.backups != nil {
				n.backups.RekeyServer(oldID, newID)
			}
			// Clean, in whichever direction: this node's state for the pair is
			// known again.
			n.store.UnfreezeRename(oldID, newID)
			return nil
		})
	})
	if err == nil {
		return &clusterv1.Empty{}, nil
	}
	if st, ok := status.FromError(err); ok {
		// Already a real gRPC status — the ctx.Err() early-return above.
		// Pass its code through unchanged rather than remapping it below.
		return nil, st.Err()
	}
	switch {
	case errors.Is(err, lifecycle.ErrRenameNotFound):
		return nil, status.Errorf(codes.NotFound, "rename %s -> %s: %v", oldID, newID, err)
	case errors.Is(err, lifecycle.ErrRenameRunning):
		return nil, status.Errorf(codes.FailedPrecondition, "rename %s -> %s: %v", oldID, newID, err)
	case errors.Is(err, lifecycle.ErrRenameConflictMidway):
		// Its own code (Task 16b item 6): the control must not read a
		// possibly-split pair as the untouched pre-check conflict below.
		return nil, status.Errorf(codes.DataLoss, "rename %s -> %s: %v", oldID, newID, err)
	case errors.Is(err, lifecycle.ErrRenameConflict):
		return nil, status.Errorf(codes.AlreadyExists, "rename %s -> %s: %v", oldID, newID, err)
	case errors.Is(err, lifecycle.ErrRenameStaging):
		return nil, status.Errorf(codes.Aborted, "rename %s -> %s: %v", oldID, newID, err)
	default:
		return nil, status.Errorf(codes.Internal, "rename %s -> %s: %v", oldID, newID, err)
	}
}

// renameTimeout returns n.renameTimeoutOverride when set (WithRenameNodeTimeout,
// test-only), else the production default renameNodeTimeout.
func (n *NodeServer) renameTimeout() time.Duration {
	if n.renameTimeoutOverride > 0 {
		return n.renameTimeoutOverride
	}
	return renameNodeTimeout
}

// rollbackRename best-effort reverses a rename that failed after the
// provisioner may already have touched disk (a provisioner failure partway
// through its own idempotent steps, or a Rekey refusal after the provisioner
// fully succeeded — see RenameServer's doc comment). Runs under the SAME
// locks the forward attempt held.
//
// Builds its OWN fresh context — context.WithTimeout(context.WithoutCancel(ctx),
// n.renameTimeout()) off the ORIGINAL caller ctx — rather than reusing the
// forward call's opCtx (fix round 2, N1: round 1's ruling said to reuse
// opCtx, and that was wrong). When the forward call fails BECAUSE its own
// budget ran out — a wedged/slow dockerd, exactly the case the timeout
// exists for — opCtx is already expired; starting the rollback on that same
// context would fail its very first step (e.g. eng.Status) immediately, so
// nothing would ever actually be reverted. The orchestrator's own reverse
// call can't repair it either: its ~30s rpcCtx budget expires while waiting
// on these same two server locks, and the ctx-check above refuses it the
// moment it gets them. Worst-case total lock hold across a forward-then-
// rollback attempt is therefore 2 * renameNodeTimeout (see that const's doc
// comment), not just one.
//
// Rename is idempotent in both directions, so this is a no-op when nothing
// actually moved and a real reversal when it did. Runs on EVERY failure path
// unconditionally, including ones that look like a plain refusal (e.g. a
// conflict can surface from moveDir after the container was already
// renamed — ErrRenameConflictMidway — so "refused" does not mean "nothing
// moved").
//
// Wording (fix round 2, N2): every outcome is reported as "rollback
// attempted: ok" or "rollback attempted: refused: <err>" — never "rolled
// back", which reads as a guaranteed successful reversal even on Rename's
// idempotent no-op path (nothing needed reverting), and never "also failed",
// which reads as a second, independent failure rather than the ordinary
// refusal it usually is.
//
// Always returns origErr's chain (wrapped with %w), never a different error —
// errors.Is against the original sentinel must still work after a rollback,
// attempted successfully or refused. No AgentStore rollback: Rekey is the
// last step, so a provisioner failure means Rekey never ran, and a false
// Rekey mutated nothing. clean reports whether the rollback came back ok.
func (n *NodeServer) rollbackRename(ctx context.Context, oldID, newID string, origErr error) (err error, clean bool) {
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), n.renameTimeout())
	defer cancel()
	if rbErr := n.prov.Rename(rbCtx, newID, oldID); rbErr != nil {
		log.Printf("clustersvc: RenameServer %s -> %s failed (%v); rollback attempted: refused: %v", oldID, newID, origErr, rbErr)
		return fmt.Errorf("%w; rollback attempted: refused: %v", origErr, rbErr), false
	}
	log.Printf("clustersvc: RenameServer %s -> %s failed (%v); rollback attempted: ok", oldID, newID, origErr)
	return fmt.Errorf("%w; rollback attempted: ok", origErr), true
}

// renameRefusedUntouched reports whether a provisioner rename error is one
// provision.Rename raises only in its pre-checks, before touching anything:
// Running, Staging, NotFound and Conflict. Their rollback refuses the same way
// (the checks are symmetric), and that leaves the node exactly as it was — no
// freeze. ErrRenameConflictMidway is NOT one: moveDir raises it after the
// container may already have been renamed (Task 16b item 6 — before, the two
// were one sentinel and an untouched node froze both ids).
func renameRefusedUntouched(err error) bool {
	return errors.Is(err, lifecycle.ErrRenameRunning) ||
		errors.Is(err, lifecycle.ErrRenameStaging) ||
		errors.Is(err, lifecycle.ErrRenameNotFound) ||
		errors.Is(err, lifecycle.ErrRenameConflict)
}

// freezeRename freezes both ids (see RenameServer) and says so in the log —
// the operator's only trace on a DB-less agent.
func (n *NodeServer) freezeRename(oldID, newID string) {
	n.store.FreezeRename(oldID, newID)
	log.Printf("clustersvc: RenameServer %s -> %s: rollback did not come back clean — %s and %s FROZEN (reconcile and wakes skip them) until a clean rename or REMOVE of either", oldID, newID, oldID, newID)
}

// StartAsync upserts the spec and asks the controller to start the server
// asynchronously. Lifecycle errors are mapped to canonical gRPC codes.
//
// A refused start clears BuildUpdateRequestedAt from the LOCAL AgentStore copy
// of the spec (final whole-branch review, Fix 3, wake-offline-jar-boot): the
// control node clears the same marker in the DB on a router-refused start
// (internal/api Cache.ClearBuildUpdate), but that clear never reaches a
// DB-less agent node — PreStart's boot decision (provision.installedFor) reads
// n.store.Spec, not the DB. Without this, the marker would survive here for
// the rest of its 2-minute window, and a PLAYER's wake landing inside that
// window would wrongly take the networked install path — exactly what the
// control-node clear exists to prevent, and exactly the 2026-07-16 failure
// mode this whole branch removes.
//
// Gated on THIS request's own srv (from req.Spec, already captured above), not
// a fresh n.store.Spec(srv.ID) read: re-reading the store here would race a
// concurrent StartAsync/Restart for the same server that already overwrote the
// entry with a DIFFERENT marker (or none) — this call must only ever undo what
// it itself just put there.
func (n *NodeServer) StartAsync(ctx context.Context, req *clusterv1.StartRequest) (*clusterv1.Empty, error) {
	srv := cluster.StoreFromSpec(req.Spec)
	n.store.Put(srv)
	if err := n.ctrl.StartAsync(ctx, srv.ID); err != nil {
		if srv.BuildUpdateRequestedAt != nil {
			srv.BuildUpdateRequestedAt = nil
			n.store.Put(srv) // a refused start's window must not outlive it
		}
		return nil, mapStartErr(err)
	}
	return &clusterv1.Empty{}, nil
}

// Hibernate asks the controller to hibernate (stop) the given server.
//
// The stop is detached from the caller's deadline and cancellation, both of
// which gRPC carries into ctx. The control node's budget for the call used to
// be 30 s (cluster remoteNode.HibernateID), less than PreStop plus the SIGTERM
// grace: a slow stop — a big world's shutdown save, a core that ignores
// SIGTERM — was cut in half, and the controller then reset the server to
// RUNNING. The quota sweep's or a biller's stop did not happen, and a
// container that went down anyway was later reported as a crash (final review
// 2026-09-23, B10). A caller that stops waiting now gets its deadline error
// while the stop still completes here; the transition reaches the control
// node through OnTransition → ReportState, as for any stop.
//
// No budget is taken here, on the RPC's arrival: the controller first waits
// for the server's lifecycle lock, which a boot holds for minutes, and such a
// budget was spent on that wait (DELTA review 2026-09-23,
// hibernate-budget-consumed-by-lock-wait). This node's engine bounds the stop
// itself from the moment it starts (BoundStops, cluster.AgentStopBudget).
func (n *NodeServer) Hibernate(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	if err := n.ctrl.Hibernate(context.WithoutCancel(ctx), req.Id); err != nil {
		return nil, status.Errorf(codes.Internal, "hibernate %s: %v", req.Id, err)
	}
	return &clusterv1.Empty{}, nil
}

// Restart hibernates the server then starts it asynchronously. Mirrors
// StartAsync's local BuildUpdateRequestedAt clear on a refused start — see
// that method's doc for why (Fix 3, wake-offline-jar-boot).
//
// Both halves are detached from the caller's deadline and cancellation, like
// Hibernate's stop. The stop ran on the caller's 30 s (cluster
// remoteNode.RestartSpec), which PreStop plus the SIGTERM grace outlasts: a
// slow stop was cut, the controller wrote RUNNING back, the start found the
// server running and did nothing, and the RPC answered success — a RAM resize
// reported as applied that was not (DELTA review 2026-09-23,
// restart-rpc-stop-on-caller-deadline). The stop is bounded by this node's
// engine from its start (BoundStops); the start's synchronous half gets
// cluster.AgentStartBudget, the budget a StartAsync call has. A caller that
// stops waiting gets its deadline error while the restart completes here.
//
// A stop that fails leaves the server RUNNING (the controller writes it back)
// and is reported as the RPC's error: starting now would do nothing, and
// answering success would claim a restart that did not happen.
func (n *NodeServer) Restart(ctx context.Context, req *clusterv1.StartRequest) (*clusterv1.Empty, error) {
	srv := cluster.StoreFromSpec(req.Spec)
	n.store.Put(srv)
	detached := context.WithoutCancel(ctx)
	if err := n.ctrl.Hibernate(detached, srv.ID); err != nil {
		if rec, ok := n.store.Get(srv.ID); ok && rec.State == lifecycle.StateRunning {
			return nil, status.Errorf(codes.Internal, "restart %s: stop failed, server still running: %v", srv.ID, err)
		}
	}
	startCtx, cancel := context.WithTimeout(detached, cluster.AgentStartBudget)
	defer cancel()
	if err := n.ctrl.StartAsync(startCtx, srv.ID); err != nil {
		if srv.BuildUpdateRequestedAt != nil {
			srv.BuildUpdateRequestedAt = nil
			n.store.Put(srv) // a refused restart's window must not outlive it
		}
		return nil, mapStartErr(err)
	}
	return &clusterv1.Empty{}, nil
}

// HibernateAsync submits a non-blocking stop on this node (panel path).
func (n *NodeServer) HibernateAsync(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	if err := n.ctrl.HibernateAsync(ctx, req.Id); err != nil {
		return nil, status.Errorf(codes.Internal, "hibernate async %s: %v", req.Id, err)
	}
	return &clusterv1.Empty{}, nil
}

// RestartAsync stores the pushed spec (DB-less agent) and submits a
// non-blocking stop-then-start. Start-gate failures happen in the background
// and are surfaced via the existing ReportStartError path, not this RPC.
func (n *NodeServer) RestartAsync(ctx context.Context, req *clusterv1.StartRequest) (*clusterv1.Empty, error) {
	srv := cluster.StoreFromSpec(req.Spec)
	n.store.Put(srv)
	if err := n.ctrl.RestartAsync(ctx, srv.ID); err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "restart async %s: %v", srv.ID, err)
	}
	return &clusterv1.Empty{}, nil
}

// GetCapacity returns the node-wide capacity snapshot from the controller.
func (n *NodeServer) GetCapacity(_ context.Context, _ *clusterv1.Empty) (*clusterv1.CapacitySnapshot, error) {
	snap := n.ctrl.CapacitySnapshot()
	return &clusterv1.CapacitySnapshot{
		CoresUsable:      snap.CoresUsable,
		CoresUsed:        snap.CoresUsed,
		RamUsableMb:      int32(snap.RAMUsableMB),
		RamUsedMb:        int32(snap.RAMUsedMB),
		ActiveServers:    int32(snap.ActiveServers),
		CpusPerServer:    snap.CpusPerServer,
		FreeWakeAttempts: snap.FreeWakeAttempts,
		FreeWakeBusy:     snap.FreeWakeBusy,
		PaidWakeAttempts: snap.PaidWakeAttempts,
		PaidWakeBusy:     snap.PaidWakeBusy,
		PaidCoresUsed:    snap.PaidCoresUsed,
		FreeCoresUsed:    snap.FreeCoresUsed,
		FreePoolCores:    snap.FreePoolCores,
		// The identity behind paid_wake_busy. Without it the control node can
		// only ever say "something paid was refused on this node" — nothing
		// else on an agent carries the server id, because the refusal happens
		// entirely agent-side (edge join -> this node's EdgeService -> its own
		// lifecycle.admit) and never returns through the control plane.
		RecentPaidRefusals: toWirePaidRefusals(snap.RecentPaidRefusals),
		// The contention reading (spec 2026-09-09 §3.1.3): measured usage next
		// to the reserved figures above. MaxThrottlePct goes out verbatim —
		// including -1, which means "CPU measured, no container reported a
		// throttle" and is NOT the same statement as 0% throttled.
		// ContentionAt rides unixModTime for the same reason file mod times
		// do: a zero instant means NO READING and must arrive as 0, not as a
		// year-1 second the control node would take for a real, ancient scrape.
		BusyCores:        snap.BusyCores,
		MaxThrottlePct:   snap.MaxThrottlePct,
		ContentionAtUnix: unixModTime(snap.ContentionAt),
		// CurseForgeEnabled (ADR-0079): whether THIS node can provision a
		// CurseForge spec at all (CF_API_KEY set). Sent verbatim, and the
		// fourth touch point of the field's one contract: an agent predating
		// it sends nothing, so the control node reads the proto3 zero as
		// "not confirmed" and must refuse on it, never take it for
		// permission.
		CurseforgeEnabled: snap.CurseForgeEnabled,
	}, nil
}

// toWirePaidRefusals converts the controller's refusal tail onto the wire.
// Timestamps go through unixModTime for the same reason file mod times do:
// both ends must agree that "<= 0 means unknown", so a zero/unset instant
// never arrives on the control node as a year-1 date in an operator alert.
func toWirePaidRefusals(in []lifecycle.PaidRefusal) []*clusterv1.PaidRefusal {
	if len(in) == 0 {
		return nil
	}
	out := make([]*clusterv1.PaidRefusal, 0, len(in))
	for _, r := range in {
		out = append(out, &clusterv1.PaidRefusal{
			Seq:      r.Seq,
			ServerId: r.ServerID,
			Plan:     r.Plan,
			RamMb:    int32(r.RamMB),
			Cpus:     r.CPUs,
			Reason:   r.Reason,
			AtUnix:   unixModTime(r.At),
		})
	}
	return out
}

// ── B2a RPCs: Files ──────────────────────────────────────────────────────────

// ListFiles lists entries in a server's data directory. Errors go through
// fileOpStatus: a folder that does not exist yet (mods/ on a server that never
// started) must reach internal/api as NotFound, the way the control node's own
// os.ErrNotExist does, not as the Internal it used to be wrapped in — which
// would have made the catalog's dependency gate refuse, on such a server,
// every add that brings a dependency (internal/api also reads the old shape
// correctly, for agents still on a build before this one).
func (n *NodeServer) ListFiles(_ context.Context, req *clusterv1.FilesListRequest) (*clusterv1.FilesListResponse, error) {
	if n.files == nil {
		return nil, status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	entries, err := n.files.List(req.ServerId, req.Path)
	if err != nil {
		return nil, fileOpStatus("list files", req.ServerId, err)
	}
	out := make([]*clusterv1.FileEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, &clusterv1.FileEntry{
			Name:    e.Name,
			IsDir:   e.IsDir,
			Size:    e.Size,
			ModTime: unixModTime(e.ModTime),
		})
	}
	return &clusterv1.FilesListResponse{Entries: out}, nil
}

// unixModTime renders a mod time for the wire, where the contract is "0 means
// unknown, anything else is a positive instant". The domain test is t.Unix() <= 0,
// not t.IsZero(): the zero Time is only the commonest unknown (its Unix() is
// -62135596800, which a client would display as year 1), and cluster.timeFromUnix
// on the receiving side already reads EVERY sec <= 0 as unknown. Both ends must
// agree, or a pre-1970 stamp means "unknown" over the cluster hop and a real
// date on the control node.
func unixModTime(t time.Time) int64 {
	if sec := t.Unix(); sec > 0 {
		return sec
	}
	return 0
}

// ReadFile reads a file from a server's data directory. Returns the raw bytes
// and a truncated flag if the file exceeds the read cap.
func (n *NodeServer) ReadFile(_ context.Context, req *clusterv1.FileRefRequest) (*clusterv1.ReadFileResponse, error) {
	if n.files == nil {
		return nil, status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	content, truncated, err := n.files.Read(req.ServerId, req.Path)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read file %s %s: %v", req.ServerId, req.Path, err)
	}
	return &clusterv1.ReadFileResponse{Content: content, Truncated: truncated}, nil
}

// WriteFile writes content to a file in a server's data directory.
func (n *NodeServer) WriteFile(_ context.Context, req *clusterv1.WriteFileRequest) (*clusterv1.Empty, error) {
	if n.files == nil {
		return nil, status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	if err := n.files.Write(req.ServerId, req.Path, req.Content); err != nil {
		return nil, status.Errorf(codes.Internal, "write file %s %s: %v", req.ServerId, req.Path, err)
	}
	return &clusterv1.Empty{}, nil
}

// CreateFile writes content to a NEW file in a server's data directory,
// refusing (files.ErrDestinationExists, mapped to AlreadyExists by
// fileOpStatus) when path is already occupied — WriteFile's exclusive-create
// twin. Unlike WriteFile above, this goes through fileOpStatus rather than a
// bare Internal wrap: ErrDestinationExists is an ordinary, expected outcome
// here (a stale panel listing, or a direct API caller racing another
// client), not an internal failure.
func (n *NodeServer) CreateFile(_ context.Context, req *clusterv1.CreateFileRequest) (*clusterv1.Empty, error) {
	if n.files == nil {
		return nil, status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	if err := n.files.Create(req.ServerId, req.Path, req.Content); err != nil {
		return nil, fileOpStatus("create file", req.ServerId, err)
	}
	return &clusterv1.Empty{}, nil
}

// DeleteFile deletes a file or directory from a server's data directory.
func (n *NodeServer) DeleteFile(_ context.Context, req *clusterv1.FileRefRequest) (*clusterv1.Empty, error) {
	if n.files == nil {
		return nil, status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	if err := n.files.Delete(req.ServerId, req.Path); err != nil {
		return nil, status.Errorf(codes.Internal, "delete file %s %s: %v", req.ServerId, req.Path, err)
	}
	return &clusterv1.Empty{}, nil
}

// fileOpStatus maps a files-package error to a gRPC status for the file handlers.
// Every handler that can surface a caller mistake must go through it: the same
// REST call has to answer the same way whether the server sits on the control
// node (where the error reaches internal/api unwrapped) or on an agent node
// (where it crosses this boundary first).
func fileOpStatus(op, id string, err error) error {
	switch {
	case errors.Is(err, files.ErrInvalidPath):
		return status.Errorf(codes.InvalidArgument, "%s %s: invalid path", op, id)
	case errors.Is(err, files.ErrTooLarge):
		return status.Errorf(codes.FailedPrecondition, "%s %s: exceeds disk quota", op, id)
	case errors.Is(err, files.ErrDestinationExists):
		return status.Errorf(codes.AlreadyExists, "%s %s: destination exists and can't be replaced this way", op, id)
	case errors.Is(err, os.ErrNotExist):
		return status.Errorf(codes.NotFound, "%s %s: not found", op, id)
	default:
		return status.Errorf(codes.Internal, "%s %s: %v", op, id, err)
	}
}

// StatPath measures a subtree under the server's data dir on this node.
func (n *NodeServer) StatPath(_ context.Context, req *clusterv1.FileRefRequest) (*clusterv1.StatPathResponse, error) {
	if n.files == nil {
		return nil, status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	res, err := n.files.Stat(req.ServerId, req.Path)
	if err != nil {
		return nil, fileOpStatus("stat path", req.ServerId, err)
	}
	return &clusterv1.StatPathResponse{
		Files:     res.Files,
		Dirs:      res.Dirs,
		Bytes:     res.Bytes,
		Truncated: res.Truncated,
	}, nil
}

// ── B2c RPCs: File mutation helpers ─────────────────────────────────────────

// RenameFile moves/renames a file or directory within the server's data dir.
func (n *NodeServer) RenameFile(_ context.Context, req *clusterv1.RenameRequest) (*clusterv1.Empty, error) {
	if n.files == nil {
		return nil, status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	if err := n.files.Rename(req.ServerId, req.From, req.To); err != nil {
		return nil, fileOpStatus("rename", req.ServerId, err)
	}
	return &clusterv1.Empty{}, nil
}

// Mkdir creates a directory (and any missing parents) within the server's data dir.
func (n *NodeServer) Mkdir(_ context.Context, req *clusterv1.FileRefRequest) (*clusterv1.Empty, error) {
	if n.files == nil {
		return nil, status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	if err := n.files.Mkdir(req.ServerId, req.Path); err != nil {
		return nil, fileOpStatus("mkdir", req.ServerId, err)
	}
	return &clusterv1.Empty{}, nil
}

// CopyFile recursively copies from→to within the server's data dir, bounded by MaxBytes.
func (n *NodeServer) CopyFile(_ context.Context, req *clusterv1.CopyRequest) (*clusterv1.CopyResponse, error) {
	if n.files == nil {
		return nil, status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	copied, err := n.files.Copy(req.ServerId, req.From, req.To, req.MaxBytes)
	if err != nil {
		return nil, fileOpStatus("copy", req.ServerId, err)
	}
	return &clusterv1.CopyResponse{Copied: copied}, nil
}

// ExtractArchive lays out an archive already sitting under the server's data
// dir into a folder next to it (merging with what's there). cap_bytes and
// max_entries come from the control plane, which computes them from account
// state this node has no view of — this handler forwards them unchanged and
// leaves clamping to backup.Manager, which owns the ceiling (see BackupOps.
// ExtractArchive's doc comment for the incident this discipline avoids).
func (n *NodeServer) ExtractArchive(ctx context.Context, req *clusterv1.ExtractArchiveReq) (*clusterv1.ExtractArchiveResp, error) {
	if n.backups == nil {
		return nil, status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	if req.GetServerId() == "" {
		return nil, status.Error(codes.InvalidArgument, "server_id must not be empty")
	}
	if req.GetArchivePath() == "" {
		return nil, status.Error(codes.InvalidArgument, "archive_path must not be empty")
	}
	res, err := n.backups.ExtractArchive(ctx, req.GetServerId(), req.GetArchivePath(), req.GetDestDir(), req.GetCapBytes(), int(req.GetMaxEntries()))
	if err != nil {
		return nil, extractArchiveStatus(req.GetServerId(), err, res)
	}
	return &clusterv1.ExtractArchiveResp{Files: res.Files, Dirs: res.Dirs, Bytes: res.Bytes}, nil
}

// extractArchiveStatus maps a backup.ExtractArchive error to a gRPC status,
// following fileOpStatus's contract: a sentinel-matched branch names what
// went wrong WITHOUT echoing err via %v. That restriction is deliberate here,
// not just style — internal/backup's own error strings can embed the
// archive's absolute host path (e.g. backup.go's rootMkdirAllReporting and
// extract.go's lexical escape guard both fmt.Errorf a filesystem path built
// from dataRoot+serverID), and — the finding that matters most here —
// ARCHIVE-CONTROLLED TEXT: backup.go's "entry escapes data dir" and
// "unsupported ... entry type" branches wrap the archive's own entry name
// verbatim into ErrBadArchive (backup.go:956,1034,1076,1149), so whoever
// built the upload controls substrings of err.Error(). Only the unmatched
// default branch (Internal — operator-facing, not something a customer is
// expected to read verbatim) keeps the raw error text; every other branch
// below builds its own fixed, sentinel-derived message.
//
// res is what was ACTUALLY written before err aborted the extraction —
// ExtractArchive writes in place with no rollback (internal/backup/extract.go's
// own doc comment), so a failure partway through still leaves some of the
// customer's files replaced. It travels back as a TYPED gRPC status detail
// (clusterv1.ExtractArchiveResp via status.WithDetails), attached on every
// branch — never as text. Review round 3 (2026-09-07) reverted an earlier
// text-based channel (a "partial_files=N ..." marker appended to the
// message) after the reviewer demonstrated it could be forged: an archive
// entry NAMED to look like the marker got parsed back out as a genuine
// partial-write count by internal/api, reaching a customer message and an
// AUDIT ROW with fabricated numbers. A protobuf field on a status detail has
// no such surface — nothing about the archive's content ever reaches the
// detail's wire encoding, which is built here from res, a value this
// function receives as a Go struct, not from any string.
func extractArchiveStatus(serverID string, err error, res backup.Extracted) error {
	switch {
	case errors.Is(err, backup.ErrBadArchive):
		return extractArchiveStatusErr(codes.InvalidArgument, fmt.Sprintf("extract archive on %s: bad archive", serverID), res)
	// The everyday merge collision: the archive brings a folder where the
	// destination already holds a plain file. FailedPrecondition, not
	// InvalidArgument — nothing about the request or the archive is wrong,
	// the destination just isn't in a state that lets this entry land. Before
	// this case existed it fell through to the default (Internal), and the
	// control plane duly told the owner "internal error" (whole-branch
	// review, 2026-09-07). Like every branch here the message is fixed text:
	// backup's own error names the colliding path, which comes from the
	// archive.
	case errors.Is(err, backup.ErrPathConflict):
		return extractArchiveStatusErr(codes.FailedPrecondition, fmt.Sprintf("extract archive on %s: path conflict", serverID), res)
	case errors.Is(err, files.ErrInvalidPath):
		return extractArchiveStatusErr(codes.InvalidArgument, fmt.Sprintf("extract archive on %s: invalid path", serverID), res)
	case errors.Is(err, backup.ErrInvalidID):
		return extractArchiveStatusErr(codes.InvalidArgument, fmt.Sprintf("extract archive on %s: invalid server id", serverID), res)
	case errors.Is(err, backup.ErrTooLarge):
		// backup.ErrTooLarge has two producers this one sentinel conflates: the
		// fixed 200_000-entry ceiling (untargzLimitedFromReader/
		// unzipLimitedFromReader wrap it with "archive has too many entries"
		// before returning) and the decompressed-byte cap enforced by
		// copyCapped (returns the bare sentinel, no extra wrapping). Checking
		// for that fixed, package-written substring is safe (it never embeds
		// archive-controlled text, unlike ErrBadArchive above) — review
		// Critical 2 needs the API layer to tell these apart, since an entry
		// count has nothing to do with disk quota.
		if strings.Contains(err.Error(), "too many entries") {
			return extractArchiveStatusErr(codes.ResourceExhausted, fmt.Sprintf("extract archive on %s: too many entries", serverID), res)
		}
		return extractArchiveStatusErr(codes.ResourceExhausted, fmt.Sprintf("extract archive on %s: exceeds cap", serverID), res)
	case errors.Is(err, os.ErrNotExist):
		return extractArchiveStatusErr(codes.NotFound, fmt.Sprintf("extract archive on %s: archive or destination not found", serverID), res)
	default:
		return extractArchiveStatusErr(codes.Internal, fmt.Sprintf("extract archive on %s: %v", serverID, err), res)
	}
}

// extractArchiveStatusErr builds the final status for extractArchiveStatus's
// switch: msg is always a fixed, sentinel-derived string (never archive-
// controlled), and res — genuinely accumulated progress, zero for every
// branch that fails before backup.Manager opens the archive — always rides
// along as a typed detail. Attaching it unconditionally (rather than only on
// branches where it can be nonzero) means internal/api's recovery code never
// has to special-case "which branch sent one" — it just reads the detail.
func extractArchiveStatusErr(code codes.Code, msg string, res backup.Extracted) error {
	st := status.New(code, msg)
	withDetail, detailErr := st.WithDetails(&clusterv1.ExtractArchiveResp{Files: res.Files, Dirs: res.Dirs, Bytes: res.Bytes})
	if detailErr != nil {
		// Marshaling our own well-formed message type should never fail; if it
		// somehow does, degrade to the plain status rather than losing the
		// response entirely.
		log.Printf("extractArchiveStatusErr: WithDetails: %v", detailErr)
		return st.Err()
	}
	return withDetail.Err()
}

// ── B2a RPCs: Console ────────────────────────────────────────────────────────

// RunCommand executes a command against the server, preferring the
// container's real console-in pipe when the caller sets PreferConsole and
// this node has one wired — falling back to RCON otherwise. The response
// always carries Delivery ("console" or "rcon") so the caller (the control
// node's remote leg, cluster/remote.go) knows which path actually answered.
//
// Machine callers (player-count `list`, the Discord bot's whitelist, op/
// kick/ban, the scheduler) never set PreferConsole, so they keep their exact
// prior behaviour: a synchronous RCON round-trip with Output populated. The
// console path deliberately returns no Output — everything the command
// prints, including a plugin's asynchronous reply that the RCON sender would
// drop, goes to the container log instead (see cluster.localNode.
// RunConsoleCommand, the control-node twin of this method).
func (n *NodeServer) RunCommand(ctx context.Context, req *clusterv1.RunCommandReq) (*clusterv1.RunCommandResp, error) {
	if n.console == nil {
		return nil, status.Error(codes.Unimplemented, "console not configured on this node")
	}
	rec, ok := n.store.Get(req.ServerId)
	if !ok {
		return nil, status.Errorf(codes.NotFound, "server %s not found", req.ServerId)
	}
	if rec.Addr == "" {
		return nil, status.Errorf(codes.FailedPrecondition, "server %s has no addr (not running)", req.ServerId)
	}
	if req.PreferConsole && n.consolePipe != nil {
		name := rec.Container
		if name == "" {
			name = "mc_" + req.ServerId
		}
		err := n.consolePipe.SendToConsole(ctx, name, req.Command)
		if err == nil {
			return &clusterv1.RunCommandResp{Delivery: cluster.DeliveryConsole}, nil
		}
		if !errors.Is(err, lifecycle.ErrConsoleUnsupported) {
			return nil, status.Errorf(codes.Internal, "send to console on %s: %v", req.ServerId, err)
		}
		// no pipe on this container → fall through to RCON
	}
	out, err := n.console.Run(ctx, rec.Addr, req.Command)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "run command on %s: %v", req.ServerId, err)
	}
	return &clusterv1.RunCommandResp{Output: out, Delivery: cluster.DeliveryRCON}, nil
}

// ServerLogs returns log lines for the server's container.
// The cursor is an RFC3339Nano timestamp (empty = last tail lines).
func (n *NodeServer) ServerLogs(ctx context.Context, req *clusterv1.ServerLogsReq) (*clusterv1.ServerLogsResp, error) {
	if n.logs == nil {
		return nil, status.Error(codes.Unimplemented, "logs not available on this node")
	}
	rec, ok := n.store.Get(req.ServerId)
	if !ok {
		return nil, status.Errorf(codes.NotFound, "server %q not found", req.ServerId)
	}
	name := rec.Container
	if name == "" {
		name = "mc_" + req.ServerId
	}
	lines, cursor, missing, err := n.logs.TailLogs(ctx, name, req.Cursor, int(req.Tail))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "logs: %v", err)
	}
	return &clusterv1.ServerLogsResp{Lines: lines, Cursor: cursor, ContainerMissing: missing}, nil
}

// ── B2a RPCs: World ──────────────────────────────────────────────────────────

// containerName is the engine name of server id's container on this node: the
// spec's, or — when this node holds no spec for id, as on a server move's
// target before Provision — the mc_<id> every container here is created as.
func (n *NodeServer) containerName(id string) string {
	if srv, ok := n.store.Spec(id); ok && srv.Container != "" {
		return srv.Container
	}
	return "mc_" + id
}

// withDataDirLock runs fn — a step that replaces server id's /data or deletes
// part of it — under this node's per-server lifecycle lock, and only while the
// server's container is not running (bak-01, best-hosting review 2026-09-22).
// RestoreBackup, ResetWorld, ImportWorld and ImportServerData go through it;
// op names the operation in a refusal.
//
// The lock is the agent controller's own (Controller.WithServerLock): the one
// EnsureRunning takes for a player's join (cmd/controlplane/agent.go's edge
// waker) and StartAsync for a panel Start. The control plane's per-server lock
// lives in the control-plane process and never reached this node, so a server
// woken mid-restore booted on the old /data, and the restore then deleted that
// directory under the live process — the whole session went into a directory
// that no longer existed. Now a start that comes second waits for fn and boots
// the new /data; a start that came first finishes booting before fn is looked
// at, and fn is then refused, because the container runs.
//
// "Runs" is the engine's answer, not the AgentStore's state: only the engine
// sees a container running behind the controller's back — drift, or a modpack
// install's SETUP_ONLY container, which does not take this lock. An engine that
// cannot answer refuses (Unavailable): unknown is not stopped. With no engine
// wired (containerStatus nil — tests), only the lock applies.
//
// A caller that gave up while fn waited for the lock is dropped, as
// RenameServer drops one: sync.Mutex is not FIFO, and by the time the lock
// frees, the control plane has already told the owner the operation failed —
// they may have started the server or retried since.
//
// The id is checked first (InvalidArgument), as RenameServer checks its own:
// a malformed id must not reach the engine, whose error for it would read as
// "container state unknown".
func (n *NodeServer) withDataDirLock(ctx context.Context, op, id string, fn func() error) error {
	if !provision.ValidServerID(id) {
		return status.Errorf(codes.InvalidArgument, "%s: invalid server id %q", op, id)
	}
	return n.ctrl.WithServerLock(id, func() error {
		if err := ctx.Err(); err != nil {
			return status.FromContextError(err).Err()
		}
		if n.containerStatus == nil {
			return fn()
		}
		name := n.containerName(id)
		st, err := n.containerStatus(ctx, name)
		if err != nil {
			return status.Errorf(codes.Unavailable, "%s %s: cannot tell whether container %s is running: %v", op, id, name, err)
		}
		if st == lifecycle.ContainerRunning {
			log.Printf("clustersvc: %s %s refused: container %s is running", op, id, name)
			return status.Errorf(codes.FailedPrecondition, "%s %s: container %s is running — stop the server first", op, id, name)
		}
		return fn()
	})
}

// ResetWorld deletes the server's world directories so itzg regenerates them
// on next start. The server must be stopped: the deletion runs under this
// node's per-server lock and is refused while the container runs (see
// withDataDirLock).
func (n *NodeServer) ResetWorld(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	srv, ok := n.store.Spec(req.Id)
	if !ok {
		return nil, status.Errorf(codes.NotFound, "server %s not found", req.Id)
	}
	err := n.withDataDirLock(ctx, "reset world", req.Id, func() error {
		if err := n.prov.ResetWorld(ctx, srv); err != nil {
			return status.Errorf(codes.Internal, "reset world %s: %v", req.Id, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &clusterv1.Empty{}, nil
}

// ── Task 5: GetServerBuild ───────────────────────────────────────────────────

// GetServerBuild reads the jar installed on THIS node's disk. The control node
// cannot answer it: the disk is here.
//
// The spec is taken from the request, not re-resolved via n.store.Spec: the
// agent's AgentStore copy is written only by Provision/StartAsync/Restart/
// BeginInstall, and UpdateServerVersion (a pure DB write) never pushes one —
// so on a stopped server the AgentStore entry can lag the DB's current
// version for days. Validating the on-disk manifest against that stale
// version defeats the version-match safety check entirely (Task 5 review
// Finding 1). Mirrors StartAsync/Restart/BeginInstall, which all take the full
// spec on the wire for the same reason.
func (n *NodeServer) GetServerBuild(_ context.Context, req *clusterv1.StartRequest) (*clusterv1.ServerBuildInfo, error) {
	srv := cluster.StoreFromSpec(req.Spec)
	build, jar := n.prov.InstalledJar(srv)
	return &clusterv1.ServerBuildInfo{Build: build, Jar: jar}, nil
}

// ── B2a RPCs: Install ────────────────────────────────────────────────────────

// BeginInstall upserts the server spec and begins an async modpack install.
// Returns started=true if the install was queued, false if already in flight.
func (n *NodeServer) BeginInstall(_ context.Context, req *clusterv1.StartRequest) (*clusterv1.BeginInstallResp, error) {
	if n.installer == nil {
		return nil, status.Error(codes.Unimplemented, "installer not configured on this node")
	}
	srv := cluster.StoreFromSpec(req.Spec)
	n.store.Put(srv)
	// Build on the port this agent bound (Put keeps it), not the wire's DB addr.
	if cur, ok := n.store.Spec(srv.ID); ok {
		srv.Addr = cur.Addr
	}
	started := n.installer.Begin(srv)
	return &clusterv1.BeginInstallResp{Started: started}, nil
}

// DirSize measures the server's data dir on THIS node for the control node's
// disk-quota sweep. Routed per-server because only the owning node can see the
// bytes: before 2026-07-26 the sweep walked the control node's own filesystem
// for every server, recording 0 MB for the 17 of 23 that live on agent nodes.
//
// exists=false ("no data dir here") is a normal answer, not an error — but it
// is NOT a measurement, and the control side must record nothing for it.
func (n *NodeServer) DirSize(_ context.Context, req *clusterv1.IdRequest) (*clusterv1.DirSizeResp, error) {
	if n.dirSize == nil {
		return nil, status.Error(codes.Unimplemented, "disk measurement not configured on this node")
	}
	mb, exists, err := n.dirSize(req.Id)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "measure %s: %v", req.Id, err)
	}
	return &clusterv1.DirSizeResp{UsedMb: mb, Exists: exists}, nil
}

// Diagnose collects one lag diagnosis for the server on THIS node — the
// agent-side leg of NodeClient.Diagnose (cluster/node.go's doc comment on
// why this MUST be routed rather than measured wherever the caller happens
// to run). Task 8b: before this method existed, NodeServer only embedded
// UnimplementedNodeServiceServer, so every call from a real control node
// answered Unimplemented — the routing built in cluster/{node,remote,router}.go
// was wired end to end except for this one leg, unreachable for the ~80% of
// the fleet that lives on an agent node.
//
// nil diagnoseProbe (never wired via WithDiagnoseProbe) answers Unimplemented,
// exactly like DirSize above: the control side reads that as "unknown",
// never as a clean diagnosis.
func (n *NodeServer) Diagnose(ctx context.Context, req *clusterv1.DiagnoseReq) (*clusterv1.DiagnosticSnapshot, error) {
	if n.diagnoseProbe == nil {
		return nil, status.Error(codes.Unimplemented, "diagnose not configured on this node")
	}
	snap, err := n.diagnoseProbe(ctx, req.Id, req.IncludeContent)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "diagnose %s: %v", req.Id, err)
	}
	return diagnosticSnapshotToWire(snap), nil
}

// diagnosticSnapshotToWire converts a domain diagnose.Snapshot into the wire
// DiagnosticSnapshot — the domain->wire mirror of remote.go's mapDiagnostic
// (wire->domain), on the OTHER end of the same RPC. The two must stay
// symmetric, including the rule mapDiagnostic itself documents: absence
// stays absence, never collapses to a zero — a block that Measured()==false
// must cross the wire with a non-empty *Absent string and every optional
// numeric/repeated field left unset, or the control node would read a
// fabricated "0% throttled"/"nothing ticking" for a server this box never
// actually measured.
func diagnosticSnapshotToWire(snap diagnose.Snapshot) *clusterv1.DiagnosticSnapshot {
	resp := &clusterv1.DiagnosticSnapshot{
		NodeId:    snap.NodeID,
		CoreType:  snap.CoreType,
		McVersion: snap.MCVersion,
	}

	plat := snap.Platform
	if !plat.Measured() {
		resp.PlatformAbsent = plat.Absent
		if resp.PlatformAbsent == "" {
			// Defensive: a Platform can be unmeasured (zero MeasuredAt) with
			// an empty Absent too (diagnose.Block.Measured's own doc
			// comment) — never let that read as "" on the wire, which
			// mapDiagnostic treats as "measured."
			resp.PlatformAbsent = "platform block not measured"
		}
	} else {
		resp.WindowSeconds = plat.WindowSeconds
		if pct, ok := plat.ThrottledPct(); ok {
			resp.ThrottledPct = &pct
		}
		if pct, ok := plat.GCWallPct(); ok {
			resp.GcWallPct = &pct
		}
		if used, max, ok := plat.Heap(); ok {
			resp.HeapUsedBytes = &used
			resp.HeapMaxBytes = &max
		}
		// CPUQuotaCores has no ok-gate — it comes from provisioning config,
		// not a reading, and is known whenever the block measured at all
		// (diagnose.NewMeasuredPlatform's doc comment, R23/Task 8c). Set it
		// unconditionally here, unlike the three fields above.
		quota := plat.CPUQuotaCores
		resp.CpuQuotaCores = &quota
	}

	content := snap.Content
	if !content.Measured() {
		resp.ContentAbsent = content.Absent
		if resp.ContentAbsent == "" {
			resp.ContentAbsent = "content block not measured"
		}
	} else {
		// ticking_entities is gated on top_entities, NOT on content.Measured()
		// — diagnose.Content's own contract, restated on this wire field's
		// proto comment: the two travel as one pair with no separate liveness
		// bit, so an empty TopEntities IS "the entity census did not answer"
		// for TickingEntities too. Measured() is true as soon as EITHER census
		// command answers, so a Paper world where `paper mobcaps` came back
		// and `paper entity list` hit execCensus's truncation guard would
		// otherwise put a fabricated 0 on the wire under a measured banner.
		// SnapshotToStore (internal/api) holds the same gate downstream; this
		// invariant is not left standing on one gate in one package.
		if len(content.TopEntities) > 0 {
			ticking := int32(content.TickingEntities)
			resp.TickingEntities = &ticking
		}
		for _, m := range content.MobCaps {
			resp.MobCaps = append(resp.MobCaps, &clusterv1.MobCap{
				Category: m.Category, Current: int32(m.Current), Cap: int32(m.Cap),
			})
		}
		for _, e := range content.TopEntities {
			resp.TopEntities = append(resp.TopEntities, &clusterv1.EntityCount{
				Type: e.Type, Count: int32(e.Count),
			})
		}
	}

	return resp
}

// ── B2a RPCs: Backups ────────────────────────────────────────────────────────

// lowDiskStatus is a backup.ErrLowDisk refusal on the wire: ResourceExhausted
// with the refusal's own text, which starts with ErrLowDisk's — the control
// plane matches the two (api.isLowDisk). Not FailedPrecondition: a restore's
// caller reads that code as "the server is running".
func lowDiskStatus(err error) error {
	return status.Error(codes.ResourceExhausted, err.Error())
}

// CreateBackup snapshots the server's data directory and returns metadata.
func (n *NodeServer) CreateBackup(ctx context.Context, req *clusterv1.CreateBackupRequest) (*clusterv1.BackupMeta, error) {
	if n.backups == nil {
		return nil, status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	b, err := n.backups.Create(ctx, req.Id, req.Kind)
	if err != nil {
		if errors.Is(err, backup.ErrNoData) {
			// Exactly this text: api.snapshotHasNoData matches it on the
			// control plane, where a restore goes ahead without a safety
			// snapshot when there is nothing to save.
			return nil, status.Error(codes.FailedPrecondition, backup.ErrNoData.Error())
		}
		if errors.Is(err, backup.ErrLowDisk) {
			return nil, lowDiskStatus(err)
		}
		if errors.Is(err, backup.ErrUnchanged) {
			// Exactly this text, like ErrNoData's: api.IsBackupUnchanged
			// matches it (ADR-0107).
			return nil, status.Error(codes.FailedPrecondition, backup.ErrUnchanged.Error())
		}
		return nil, status.Errorf(codes.Internal, "create backup %s: %v", req.Id, err)
	}
	return &clusterv1.BackupMeta{
		Id:            b.ID,
		ServerId:      b.ServerID,
		CreatedAtUnix: b.CreatedAt.Unix(),
		SizeBytes:     b.SizeBytes,
	}, nil
}

// CreateTransferSnapshot snapshots the server's data dir to an archive
// WITHOUT persisting backup metadata or running retention pruning — see
// BackupOps.CreateFile's doc comment for why this must be a separate
// primitive from CreateBackup. Used by servermove.Move purely as a transport
// mechanism to copy the LIVE world onto a target node during a node-rebalance
// move; the resulting snapshot is never a customer-visible restore point.
func (n *NodeServer) CreateTransferSnapshot(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.BackupMeta, error) {
	if n.backups == nil {
		return nil, status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	b, err := n.backups.CreateFile(ctx, req.Id)
	if err != nil {
		if errors.Is(err, backup.ErrLowDisk) {
			return nil, lowDiskStatus(err)
		}
		return nil, status.Errorf(codes.Internal, "create transfer snapshot %s: %v", req.Id, err)
	}
	return &clusterv1.BackupMeta{
		Id:            b.ID,
		ServerId:      b.ServerID,
		CreatedAtUnix: b.CreatedAt.Unix(),
		SizeBytes:     b.SizeBytes,
	}, nil
}

// ListBackups returns all backups for a server, newest first.
func (n *NodeServer) ListBackups(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.BackupList, error) {
	if n.backups == nil {
		return nil, status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	bs, err := n.backups.List(ctx, req.Id)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list backups %s: %v", req.Id, err)
	}
	out := make([]*clusterv1.BackupMeta, 0, len(bs))
	for _, b := range bs {
		out = append(out, &clusterv1.BackupMeta{
			Id:            b.ID,
			ServerId:      b.ServerID,
			CreatedAtUnix: b.CreatedAt.Unix(),
			SizeBytes:     b.SizeBytes,
			Kind:          b.Kind,
		})
	}
	return &clusterv1.BackupList{Backups: out}, nil
}

// RestoreBackup restores the server's data directory from a backup.
// The server must be stopped: the restore runs under this node's per-server
// lock — a player's join waits for it and boots the restored world — and is
// refused while the container runs (bak-01; see withDataDirLock).
func (n *NodeServer) RestoreBackup(ctx context.Context, req *clusterv1.BackupRefRequest) (*clusterv1.Empty, error) {
	if n.backups == nil {
		return nil, status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	err := n.withDataDirLock(ctx, "restore backup", req.ServerId, func() error {
		if err := n.backups.Restore(ctx, req.ServerId, req.BackupId); err != nil {
			// No archive for the row — the phantom a pre-bak-02 move left —
			// is NotFound, as DeleteBackup and DownloadBackup below answer:
			// the control plane then says "backup not found", not "internal
			// error".
			if errors.Is(err, backup.ErrNotFound) {
				return status.Errorf(codes.NotFound, "restore backup %s/%s: %v", req.ServerId, req.BackupId, err)
			}
			if errors.Is(err, backup.ErrLowDisk) {
				return lowDiskStatus(err)
			}
			return status.Errorf(codes.Internal, "restore backup %s/%s: %v", req.ServerId, req.BackupId, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &clusterv1.Empty{}, nil
}

// DeleteBackup removes a backup archive and its metadata.
func (n *NodeServer) DeleteBackup(ctx context.Context, req *clusterv1.BackupRefRequest) (*clusterv1.Empty, error) {
	if n.backups == nil {
		return nil, status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	if err := n.backups.Delete(ctx, req.ServerId, req.BackupId); err != nil {
		// "Already gone" is not an internal failure, and the control side has
		// to be able to tell the two apart: retention pruning
		// (api.CreateAndRecordBackup) drops the central-DB row when the archive
		// is gone and KEEPS it when the node merely failed. Flattening both into
		// Internal made a row whose archive had vanished immortal — retried and
		// re-logged on every backup, and still offered to the owner as a restore
		// point that cannot restore (prod slatesmp, eu-4: eleven such rows,
		// 2026-09-06). Same sentinel and same mapping as DownloadBackup below.
		if errors.Is(err, backup.ErrNotFound) {
			return nil, status.Errorf(codes.NotFound, "delete backup %s/%s: %v", req.ServerId, req.BackupId, err)
		}
		return nil, status.Errorf(codes.Internal, "delete backup %s/%s: %v", req.ServerId, req.BackupId, err)
	}
	return &clusterv1.Empty{}, nil
}

// ── B2b RPCs: Streaming binary transfer ──────────────────────────────────────

// DownloadBackup streams a backup archive to the caller in 256 KiB chunks.
// Returns NotFound when the backup or server does not exist, Internal on I/O
// errors opening the archive.
func (n *NodeServer) DownloadBackup(req *clusterv1.BackupRefRequest, stream clusterv1.NodeService_DownloadBackupServer) error {
	if n.backups == nil {
		return status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	rc, _, err := n.backups.Open(stream.Context(), req.ServerId, req.BackupId)
	if err != nil {
		if errors.Is(err, backup.ErrNotFound) {
			return status.Errorf(codes.NotFound, "backup %s/%s not found", req.ServerId, req.BackupId)
		}
		return status.Errorf(codes.Internal, "open backup %s/%s: %v", req.ServerId, req.BackupId, err)
	}
	defer rc.Close()

	buf := make([]byte, 256<<10) // 256 KiB chunks
	for {
		n2, err := rc.Read(buf)
		if n2 > 0 {
			if sendErr := stream.Send(&clusterv1.FileChunk{Data: buf[:n2]}); sendErr != nil {
				return sendErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return status.Errorf(codes.Internal, "read backup: %v", err)
		}
	}
}

// DownloadFile streams a regular file under the server's data dir in chunks.
func (n *NodeServer) DownloadFile(req *clusterv1.FileRefRequest, stream clusterv1.NodeService_DownloadFileServer) error {
	if n.files == nil {
		return status.Error(codes.Unimplemented, "file operations not configured on this node")
	}
	rc, _, err := n.files.Open(req.ServerId, req.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return status.Errorf(codes.NotFound, "file %s/%s not found", req.ServerId, req.Path)
		}
		if errors.Is(err, files.ErrInvalidPath) {
			return status.Errorf(codes.InvalidArgument, "invalid path %s", req.Path)
		}
		return status.Errorf(codes.Internal, "open file %s/%s: %v", req.ServerId, req.Path, err)
	}
	defer rc.Close()
	buf := make([]byte, 256<<10) // 256 KiB chunks (matches DownloadBackup)
	for {
		nr, rerr := rc.Read(buf)
		if nr > 0 {
			if serr := stream.Send(&clusterv1.FileChunk{Data: buf[:nr]}); serr != nil {
				return serr
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return status.Errorf(codes.Internal, "read file: %v", rerr)
		}
	}
}

const (
	// importWorldCap bounds ImportWorld: a USER-supplied world upload. This is
	// abuse surface — an untrusted customer archive — so it stays small and
	// is untouched by the node-transfer cap below.
	importWorldCap = 512 << 20 // 512 MiB node-side spool cap for world imports

	// nodeTransferCap bounds ImportServerData and ImportBackup: INTERNAL
	// transfers between OUR OWN nodes during a server move, not user uploads.
	// A move's own plan caps a server at maxMoveMB = 20480 MiB (20 GiB) — at
	// the old 512 MiB value (this constant used to be two separate consts,
	// both copied from importWorldCap), moving any server bigger than that
	// was impossible outright: the receiving node's spool loop rejected the
	// stream partway through. 20 GiB is not below that 20480 MiB ceiling, so a
	// full-size move can actually complete (Task 3 review, node-rebalance
	// 2026-07-28).
	nodeTransferCap = 20 << 30 // 20 GiB

	// uploadModCap is the fallback for an upload whose header carries no cap —
	// i.e. a control plane older than UploadHeader.cap_bytes. It stays at the
	// mods limit because that is the smaller of the two callers and a fallback
	// must not silently widen anything.
	uploadModCap = 100 << 20 // 100 MiB node-side spool default for uploads
	// uploadHardCap ceilings whatever the control plane asks for: the header is
	// a request, not an authority. The spool is a real file on this node's disk
	// and every tenant shares it, so the node keeps the last word — a header may
	// only lower the limit. 512 MiB matches importWorldCap, the largest single
	// user-supplied artefact this node already accepts.
	uploadHardCap = 512 << 20
)

// ImportArchiveRefusal starts the message of every ImportWorld refusal that is
// the archive's own fault — backup.ErrTooLarge or backup.ErrBadArchive, sent as
// codes.InvalidArgument — and the reason follows it. The control plane's
// world-import route shows the owner that reason and treats any other
// InvalidArgument (a malformed stream, a bad id) as its own fault
// (cmd/controlplane worldImportError). Agents have sent this wording since
// before it was a constant.
const ImportArchiveRefusal = "import archive: "

// ImportWorld receives a client-streamed world archive (first frame = header,
// subsequent frames = data), spools it to a temp file, then calls
// backups.ImportArchive. Node-side cap of 512 MiB enforced before forwarding
// to the backup layer.
func (n *NodeServer) ImportWorld(stream clusterv1.NodeService_ImportWorldServer) error {
	if n.backups == nil {
		return status.Error(codes.Unimplemented, "backups not configured on this node")
	}

	// ── first frame: must be a header ──
	first, err := stream.Recv()
	if err != nil {
		return status.Errorf(codes.Internal, "recv header: %v", err)
	}
	hdr, ok := first.Msg.(*clusterv1.WorldChunk_Header)
	if !ok || hdr == nil {
		return status.Error(codes.InvalidArgument, "first frame must be a WorldImportHeader")
	}
	serverID := hdr.Header.GetServerId()
	if serverID == "" {
		return status.Error(codes.InvalidArgument, "server_id must not be empty")
	}

	// ── spool data chunks to a temp file ──
	if err := os.MkdirAll(n.tmpDir, 0o755); err != nil {
		return status.Errorf(codes.Internal, "create tmp dir: %v", err)
	}
	tmp, err := os.CreateTemp(n.tmpDir, "world-import-*")
	if err != nil {
		return status.Errorf(codes.Internal, "create temp file: %v", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	var written int64
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = tmp.Close()
			return status.Errorf(codes.Internal, "recv data: %v", err)
		}
		data, ok := chunk.Msg.(*clusterv1.WorldChunk_Data)
		if !ok || data == nil {
			_ = tmp.Close()
			return status.Error(codes.InvalidArgument, "expected data frame after header")
		}
		written += int64(len(data.Data))
		if written > importWorldCap {
			_ = tmp.Close()
			return status.Errorf(codes.ResourceExhausted, "world archive exceeds %d MiB node-side cap", importWorldCap>>20)
		}
		if _, werr := tmp.Write(data.Data); werr != nil {
			_ = tmp.Close()
			return status.Errorf(codes.Internal, "write temp: %v", werr)
		}
	}
	if err := tmp.Close(); err != nil {
		return status.Errorf(codes.Internal, "close temp: %v", err)
	}

	// ── delegate to backup.Manager.ImportArchive ──
	// Only the swap is under the lock, not the spool above: an upload the
	// owner is still sending must not hold a join (bak-01; withDataDirLock).
	ctx := stream.Context()
	err = n.withDataDirLock(ctx, "import world", serverID, func() error {
		if impErr := n.backups.ImportArchive(ctx, serverID, tmpPath); impErr != nil {
			if errors.Is(impErr, backup.ErrTooLarge) || errors.Is(impErr, backup.ErrBadArchive) {
				return status.Errorf(codes.InvalidArgument, ImportArchiveRefusal+"%v", impErr)
			}
			return status.Errorf(codes.Internal, "import archive: %v", impErr)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return stream.SendAndClose(&clusterv1.Empty{})
}

// StageWorldImport is the first phase of a world import (R-N4 B7b, ADR-0102):
// it receives the client-streamed archive like ImportWorld — same header, same
// 512 MiB cap, same refusals of the archive — and extracts it beside the
// server's data dir, which it leaves alone: the control plane snapshots the
// data dir next, then commits or discards the staged files. The extraction
// runs under the server's lock, like every step of an import here, so it
// never overlaps a commit or a discard of the same server; not the spool — an
// upload the owner is still sending must not hold a join (bak-01). The
// container may run meanwhile: nothing it uses is touched until the commit,
// which refuses a running container.
func (n *NodeServer) StageWorldImport(stream clusterv1.NodeService_StageWorldImportServer) error {
	if n.backups == nil {
		return status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	first, err := stream.Recv()
	if err != nil {
		return status.Errorf(codes.Internal, "recv header: %v", err)
	}
	hdr, ok := first.Msg.(*clusterv1.WorldChunk_Header)
	if !ok || hdr == nil {
		return status.Error(codes.InvalidArgument, "first frame must be a WorldImportHeader")
	}
	serverID := hdr.Header.GetServerId()
	if !provision.ValidServerID(serverID) {
		return status.Errorf(codes.InvalidArgument, "stage world import: invalid server id %q", serverID)
	}
	rdr := &streamChunkReader[*clusterv1.WorldChunk]{
		recv: stream.Recv,
		toData: func(c *clusterv1.WorldChunk) ([]byte, bool) {
			d, ok := c.Msg.(*clusterv1.WorldChunk_Data)
			if !ok || d == nil {
				return nil, false
			}
			return d.Data, true
		},
	}
	tmpPath, spoolErr := spoolToTempFile(rdr, n.tmpDir, "world-import-*", importWorldCap)
	if tmpPath != "" {
		defer os.Remove(tmpPath)
	}
	if spoolErr != nil {
		return classifySpoolErr(spoolErr, importWorldCap, "world archive")
	}
	ctx := stream.Context()
	err = n.ctrl.WithServerLock(serverID, func() error {
		if err := ctx.Err(); err != nil {
			return status.FromContextError(err).Err()
		}
		if stErr := n.backups.StageArchive(ctx, serverID, tmpPath); stErr != nil {
			if errors.Is(stErr, backup.ErrTooLarge) || errors.Is(stErr, backup.ErrBadArchive) {
				return status.Errorf(codes.InvalidArgument, ImportArchiveRefusal+"%v", stErr)
			}
			return status.Errorf(codes.Internal, "stage world import: %v", stErr)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return stream.SendAndClose(&clusterv1.Empty{})
}

// CommitWorldImport replaces the server's data dir with the import
// StageWorldImport staged — refused while the container runs, and NotFound
// when nothing is staged (never staged here, or discarded). Under the
// server's lock like the other RPCs that replace /data (withDataDirLock).
// DataLoss when the old data dir was removed but the staged files could not
// take its place (backup.ErrSwapIncomplete): they are left where they are.
func (n *NodeServer) CommitWorldImport(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	if n.backups == nil {
		return nil, status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	err := n.withDataDirLock(ctx, "commit world import", req.GetId(), func() error {
		if cErr := n.backups.CommitStaged(ctx, req.GetId()); cErr != nil {
			if errors.Is(cErr, backup.ErrNoStagedImport) {
				return status.Errorf(codes.NotFound, "commit world import: %v", cErr)
			}
			if errors.Is(cErr, backup.ErrSwapIncomplete) {
				return status.Errorf(codes.DataLoss, "commit world import: %v", cErr)
			}
			return status.Errorf(codes.Internal, "commit world import: %v", cErr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &clusterv1.Empty{}, nil
}

// DiscardWorldImport removes the server's staged import, if there is one.
// Under the server's lock, so it never removes the staged files from under a
// commit still running for a caller that stopped waiting for it; a running
// container does not matter — nothing it uses is touched.
func (n *NodeServer) DiscardWorldImport(ctx context.Context, req *clusterv1.IdRequest) (*clusterv1.Empty, error) {
	if n.backups == nil {
		return nil, status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	id := req.GetId()
	if !provision.ValidServerID(id) {
		return nil, status.Errorf(codes.InvalidArgument, "discard world import: invalid server id %q", id)
	}
	err := n.ctrl.WithServerLock(id, func() error {
		// A caller that gave up waiting for the lock is not answered by
		// removing staged files later — by then they may be a newer import's.
		if err := ctx.Err(); err != nil {
			return status.FromContextError(err).Err()
		}
		if dErr := n.backups.DiscardStaged(ctx, id); dErr != nil {
			return status.Errorf(codes.Internal, "discard world import: %v", dErr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &clusterv1.Empty{}, nil
}

// ImportServerData receives a client-streamed data-dir archive (first frame =
// header, subsequent frames = data), spools it to a temp file, then extracts it
// to <dataRoot>/<serverID> via backup.ImportArchive. This is a node-to-node
// transfer (server move), not a user upload — capped at nodeTransferCap (20
// GiB), not importWorldCap.
func (n *NodeServer) ImportServerData(stream clusterv1.NodeService_ImportServerDataServer) error {
	if n.backups == nil {
		return status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	first, err := stream.Recv()
	if err != nil {
		return status.Errorf(codes.Internal, "recv header: %v", err)
	}
	hdr, ok := first.Msg.(*clusterv1.DataDirChunk_Header)
	if !ok || hdr == nil {
		return status.Error(codes.InvalidArgument, "first frame must be a DataDirImportHeader")
	}
	serverID := hdr.Header.GetServerId()
	if serverID == "" {
		return status.Error(codes.InvalidArgument, "server_id must not be empty")
	}

	rdr := &streamChunkReader[*clusterv1.DataDirChunk]{
		recv: stream.Recv,
		toData: func(c *clusterv1.DataDirChunk) ([]byte, bool) {
			d, ok := c.Msg.(*clusterv1.DataDirChunk_Data)
			if !ok || d == nil {
				return nil, false
			}
			return d.Data, true
		},
	}
	tmpPath, spoolErr := spoolToTempFile(rdr, n.tmpDir, "data-import-*", nodeTransferCap)
	if tmpPath != "" {
		defer os.Remove(tmpPath)
	}
	if spoolErr != nil {
		return classifySpoolErr(spoolErr, nodeTransferCap, "data archive")
	}

	ctx := stream.Context()
	// Under the per-server lock, refused while the container runs (bak-01;
	// withDataDirLock) — like the spool-then-lock order of ImportWorld above.
	// On a move's target the container does not exist yet, which is "not
	// running".
	err = n.withDataDirLock(ctx, "import server data", serverID, func() error {
		// ImportNodeArchive, NOT ImportArchive: this archive came from one of
		// our own nodes, so the customer-upload caps must not apply to it
		// (2026-09-20 — they did, and every server over 2 GiB failed to move
		// after a full transfer). See backup.nodeExtractCap.
		if impErr := n.backups.ImportNodeArchive(ctx, serverID, tmpPath); impErr != nil {
			// backup.ErrInvalidID (Task 3b, node-rebalance review 2026-07-29):
			// Manager.ImportArchive now rejects a path-traversal serverID
			// before touching the filesystem — that's a client-attributable
			// bad request, same class as ErrTooLarge/ErrBadArchive, not a
			// server-side Internal.
			if errors.Is(impErr, backup.ErrTooLarge) || errors.Is(impErr, backup.ErrBadArchive) || errors.Is(impErr, backup.ErrInvalidID) {
				return status.Errorf(codes.InvalidArgument, "import archive: %v", impErr)
			}
			return status.Errorf(codes.Internal, "import archive: %v", impErr)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return stream.SendAndClose(&clusterv1.Empty{})
}

// ImportBackup receives a single client-streamed backup archive (first frame =
// header with server_id + backup_id, subsequent frames = data), spools it to a
// temp file, then delegates to backups.ImportBackupArchive to place it at
// <backupRoot>/<serverID>/<backupID>.tar.gz. Mirrors ImportServerData, but the
// archive is placed as-is (not extracted): a server move must carry the
// archives themselves, since the central backups DB row (with path) survives
// the node change on its own and otherwise has nothing left to point at. This
// is a node-to-node transfer, not a user upload — capped at nodeTransferCap
// (20 GiB), not importWorldCap.
func (n *NodeServer) ImportBackup(stream clusterv1.NodeService_ImportBackupServer) error {
	if n.backups == nil {
		return status.Error(codes.Unimplemented, "backups not configured on this node")
	}
	first, err := stream.Recv()
	if err != nil {
		if err == io.EOF {
			// A completely empty stream never carried a header at all — the
			// same InvalidArgument as a stream whose first frame is the wrong
			// shape, not Internal (a client-attributable empty request is not
			// a server bug).
			return status.Error(codes.InvalidArgument, "first frame must be a BackupImportHeader")
		}
		return status.Errorf(codes.Internal, "recv header: %v", err)
	}
	hdr, ok := first.Msg.(*clusterv1.BackupChunk_Header)
	if !ok || hdr == nil {
		return status.Error(codes.InvalidArgument, "first frame must be a BackupImportHeader")
	}
	serverID := hdr.Header.GetServerId()
	backupID := hdr.Header.GetBackupId()
	if serverID == "" {
		return status.Error(codes.InvalidArgument, "server_id must not be empty")
	}
	if backupID == "" {
		return status.Error(codes.InvalidArgument, "backup_id must not be empty")
	}

	rdr := &streamChunkReader[*clusterv1.BackupChunk]{
		recv: stream.Recv,
		toData: func(c *clusterv1.BackupChunk) ([]byte, bool) {
			d, ok := c.Msg.(*clusterv1.BackupChunk_Data)
			if !ok || d == nil {
				return nil, false
			}
			return d.Data, true
		},
	}
	tmpPath, spoolErr := spoolToTempFile(rdr, n.tmpDir, "backup-import-*", nodeTransferCap)
	if tmpPath != "" {
		defer os.Remove(tmpPath)
	}
	if spoolErr != nil {
		return classifySpoolErr(spoolErr, nodeTransferCap, "backup archive")
	}

	ctx := stream.Context()
	if impErr := n.backups.ImportBackupArchive(ctx, serverID, backupID, tmpPath); impErr != nil {
		if errors.Is(impErr, backup.ErrInvalidID) {
			return status.Errorf(codes.InvalidArgument, "import backup archive: %v", impErr)
		}
		return status.Errorf(codes.Internal, "import backup archive: %v", impErr)
	}
	return stream.SendAndClose(&clusterv1.Empty{})
}

// UploadMod receives a client-streamed mod/plugin file (first frame = header
// with server_id and path, subsequent frames = data), spools it to a temp file,
// then delegates to fileStore.WriteStream for atomic placement into the jail.
// The cap enforced before calling WriteStream is the one the header carries
// (clamped to uploadHardCap), falling back to uploadModCap when it is absent.
func (n *NodeServer) UploadMod(stream clusterv1.NodeService_UploadModServer) error {
	if n.files == nil {
		return status.Error(codes.Unimplemented, "file operations not configured on this node")
	}

	// ── first frame: must be a header ──
	first, err := stream.Recv()
	if err != nil {
		return status.Errorf(codes.Internal, "recv header: %v", err)
	}
	hdr, ok := first.Msg.(*clusterv1.UploadChunk_Header)
	if !ok || hdr == nil {
		return status.Error(codes.InvalidArgument, "first frame must be an UploadHeader")
	}
	serverID := hdr.Header.GetServerId()
	path := hdr.Header.GetPath()
	expectedSize := hdr.Header.GetExpectedSize()
	// The cap the control plane enforced for this upload — 512 MB for a file
	// manager upload, 100 MB for a mod — so an agent node answers exactly like a
	// control node, which passes the same number straight into files.WriteStream.
	// Before this the node applied uploadModCap to both, and the panel refused on
	// EU what it accepted on NA (prod 2026-09-06, beechsmp/eu-4).
	capBytes := hdr.Header.GetCapBytes()
	if capBytes <= 0 {
		capBytes = uploadModCap
	}
	if capBytes > uploadHardCap {
		capBytes = uploadHardCap
	}
	if serverID == "" {
		return status.Error(codes.InvalidArgument, "server_id must not be empty")
	}
	if path == "" {
		return status.Error(codes.InvalidArgument, "path must not be empty")
	}

	// ── spool data chunks to a temp file ──
	if err := os.MkdirAll(n.tmpDir, 0o755); err != nil {
		return status.Errorf(codes.Internal, "create tmp dir: %v", err)
	}
	tmp, err := os.CreateTemp(n.tmpDir, "mod-upload-*")
	if err != nil {
		return status.Errorf(codes.Internal, "create temp file: %v", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	var written int64
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = tmp.Close()
			return status.Errorf(codes.Internal, "recv data: %v", err)
		}
		data, ok := chunk.Msg.(*clusterv1.UploadChunk_Data)
		if !ok || data == nil {
			_ = tmp.Close()
			return status.Error(codes.InvalidArgument, "expected data frame after header")
		}
		written += int64(len(data.Data))
		if written > capBytes {
			_ = tmp.Close()
			return status.Errorf(codes.ResourceExhausted, "upload exceeds %d MiB cap", capBytes>>20)
		}
		if _, werr := tmp.Write(data.Data); werr != nil {
			_ = tmp.Close()
			return status.Errorf(codes.Internal, "write temp: %v", werr)
		}
	}
	if err := tmp.Close(); err != nil {
		return status.Errorf(codes.Internal, "close temp: %v", err)
	}

	// ── delegate to FileOps.WriteStream via temp file reader ──
	f, err := os.Open(tmpPath)
	if err != nil {
		return status.Errorf(codes.Internal, "open temp for write: %v", err)
	}
	defer f.Close()

	if _, wsErr := n.files.WriteStream(serverID, path, f, capBytes, expectedSize); wsErr != nil {
		if errors.Is(wsErr, files.ErrTooLarge) {
			return status.Errorf(codes.ResourceExhausted, "upload exceeds size cap: %v", wsErr)
		}
		if errors.Is(wsErr, files.ErrInvalidPath) {
			return status.Errorf(codes.InvalidArgument, "invalid path: %v", wsErr)
		}
		if errors.Is(wsErr, files.ErrIncompleteUpload) {
			return status.Errorf(codes.DataLoss, "incomplete upload: %v", wsErr)
		}
		return status.Errorf(codes.Internal, "write stream: %v", wsErr)
	}
	return stream.SendAndClose(&clusterv1.Empty{})
}

// ── B2a RPCs: Databases ───────────────────────────────────────────────────────

// dbOpStatus maps a dbprov error to a gRPC status for database handlers.
func dbOpStatus(op, id string, err error) error {
	if errors.Is(err, dbprov.ErrInvalidIdent) {
		return status.Errorf(codes.InvalidArgument, "%s %s: invalid identifier", op, id)
	}
	return status.Errorf(codes.Internal, "%s %s: %v", op, id, err)
}

// CreateDatabase provisions a database and user for the server, returning the
// host and port the plugin should connect on. A name already taken on this
// node is refused, never adopted (dbprov.Create, sec-02).
func (n *NodeServer) CreateDatabase(ctx context.Context, req *clusterv1.CreateDatabaseReq) (*clusterv1.CreateDatabaseResp, error) {
	if n.databases == nil {
		return nil, status.Error(codes.Unimplemented, "database ops not configured on this node")
	}
	host, port, err := n.databases.Create(ctx, req.DbName, req.DbUser, req.Password)
	if err != nil {
		return nil, dbOpStatus("create database", req.ServerId, err)
	}
	return &clusterv1.CreateDatabaseResp{Host: host, Port: port}, nil
}

// DropDatabase removes the database and user for the server.
func (n *NodeServer) DropDatabase(ctx context.Context, req *clusterv1.DropDatabaseReq) (*clusterv1.Empty, error) {
	if n.databases == nil {
		return nil, status.Error(codes.Unimplemented, "database ops not configured on this node")
	}
	if err := n.databases.Drop(ctx, req.DbName, req.DbUser); err != nil {
		return nil, dbOpStatus("drop database", req.ServerId, err)
	}
	return &clusterv1.Empty{}, nil
}

// RotateDatabasePassword changes the password for the server's database user.
func (n *NodeServer) RotateDatabasePassword(ctx context.Context, req *clusterv1.RotateDatabasePasswordReq) (*clusterv1.Empty, error) {
	if n.databases == nil {
		return nil, status.Error(codes.Unimplemented, "database ops not configured on this node")
	}
	if err := n.databases.RotatePassword(ctx, req.DbUser, req.Password); err != nil {
		return nil, dbOpStatus("rotate database password", req.ServerId, err)
	}
	return &clusterv1.Empty{}, nil
}

// ── helpers ──────────────────────────────────────────────────────────────────

// mapStartErr translates well-known lifecycle errors to the appropriate gRPC
// status code, falling back to Internal for unknown errors.
func mapStartErr(err error) error {
	switch {
	case errors.Is(err, lifecycle.ErrNodeAtCapacity),
		errors.Is(err, lifecycle.ErrNodeLowOnDisk),
		errors.Is(err, lifecycle.ErrFreePoolBusy):
		return status.Error(codes.ResourceExhausted, err.Error())
	case errors.Is(err, lifecycle.ErrOverQuota),
		errors.Is(err, lifecycle.ErrInsufficientBalance),
		errors.Is(err, lifecycle.ErrEmailNotVerified),
		errors.Is(err, lifecycle.ErrFreeGrantExhausted),
		errors.Is(err, lifecycle.ErrSpendCapReached),
		errors.Is(err, lifecycle.ErrServerMoving):
		// ErrServerMoving (task 5 review finding 1): most of the fleet is on
		// agent nodes — without this case, a wake refused mid-rebalance fell
		// into default: Internal and the control node's errors.Is cascade
		// (service.go) never matched.
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, lifecycle.ErrAuthorizeWakeUnavailable):
		return status.Error(codes.Unavailable, err.Error())
	default:
		return status.Error(codes.Internal, err.Error())
	}
}
