package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"sync"

	"mchost/internal/backup"
	"mchost/internal/diagnose"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// ErrUnknownNode means the server resolved to a node id with no registered
// NodeClient (misconfig or a node that hasn't connected).
var ErrUnknownNode = errors.New("unknown node")

// ErrStagedElsewhere is CommitWorldImport's answer when the server is no
// longer on the node its import was staged on — it moved during the upload.
// Nothing is changed on either node (R-N4 B7b review, M1).
var ErrStagedElsewhere = errors.New("the import was staged on another node")

// Router resolves a server to its owning node and delegates node operations
// there. nodeOf maps serverID → nodeID (backed by the registry cache).
// specOf resolves a serverID to its full store.Server (needed for spec-aware ops).
type Router struct {
	nodeOf func(serverID string) (string, bool)
	specOf func(serverID string) (store.Server, bool)
	mu     sync.RWMutex
	nodes  map[string]NodeClient

	// drainingCheck, if set, reports whether a node is cordoned/draining/terminated.
	// A wake to such a node is refused (prevents re-starting a server mid-drain).
	drainingCheck func(nodeID string) bool

	// movingCheck, if set, reports whether serverID currently has a
	// node-rebalance move in flight (servermove.Inflight.Moving). Consulted by
	// BeginInstall (task-6 review CRITICAL finding 1): a SETUP_ONLY install
	// writes into the server's data dir exactly like a live server would, and
	// doing so mid-move would write to the SOURCE node's copy after
	// servermove.Move has already snapshotted it for the target — the target
	// never sees that write (silent data loss), not merely staleness. Checked
	// HERE, in the Router, rather than only in the local installer's own admit
	// gate (cmd/controlplane/main.go's installer.SetAdmit): that gate only
	// covers servers on THIS process's own local node — BeginInstall for a
	// server on a remote agent node dials straight through to
	// clustersvc.NodeServer.BeginInstall, which calls the agent's OWN
	// installer with no admission check of any kind. Gating in the Router
	// closes both paths with one check, before either NodeClient is reached.
	movingCheck func(serverID string) bool

	// downCheck, if set, reports whether a node has stopped heartbeating.
	// CapacityForNode answers such a node as unknown without asking it — see
	// SetDownCheck. Guarded by mu: it is installed after background loops that
	// read capacity (capwatch, rebalance) may already be running.
	downCheck func(nodeID string) bool
}

// NewRouter constructs a Router.
//
// nodeOf maps serverID → nodeID (from registry cache).
// specOf maps serverID → store.Server (needed for StartAsync, Restart).
// nodes maps nodeID → NodeClient.
func NewRouter(
	nodeOf func(string) (string, bool),
	specOf func(string) (store.Server, bool),
	nodes map[string]NodeClient,
) *Router {
	return &Router{nodeOf: nodeOf, specOf: specOf, nodes: nodes}
}

// SetDrainingCheck installs the drain-vs-wake predicate (nil-safe; inert when unset).
func (r *Router) SetDrainingCheck(fn func(nodeID string) bool) { r.drainingCheck = fn }

// SetMovingCheck installs the node-rebalance in-flight predicate (nil-safe;
// inert when unset) that BeginInstall consults — see the movingCheck field
// doc comment.
func (r *Router) SetMovingCheck(fn func(serverID string) bool) { r.movingCheck = fn }

// SetDownCheck installs the liveness predicate CapacityForNode consults
// (nil-safe; inert when unset). A node it reports down reads as unknown
// capacity with no round-trip: nodereg keeps a down node wired so it can come
// back on its next heartbeat, and asking a black-holed agent would cost every
// caller the full CapacityTimeout. The in-process node is exempt — it is this
// process, has no heartbeat to miss, and a liveness registry never hears from
// it.
func (r *Router) SetDownCheck(fn func(nodeID string) bool) {
	r.mu.Lock()
	r.downCheck = fn
	r.mu.Unlock()
}

// clientFor resolves a serverID to its owning NodeClient.
func (r *Router) clientFor(serverID string) (NodeClient, error) {
	nodeID, ok := r.nodeOf(serverID)
	if !ok {
		return nil, ErrUnknownNode
	}
	r.mu.RLock()
	nc, ok := r.nodes[nodeID]
	r.mu.RUnlock()
	if !ok {
		return nil, ErrUnknownNode
	}
	return nc, nil
}

// refuseIfDraining returns a non-nil error when the server's owning node is
// cordoned/draining/terminated (per the injected drainingCheck). It is applied
// to EVERY container-START path (EnsureRunning/StartAsync/Restart) so a wake
// cannot re-start a server on a node mid-drain — which would stale the in-flight
// world snapshot and destroy the box with a stale world (data loss).
//
// Deliberately NOT applied in clientFor: drain itself routes CreateBackup/
// DownloadBackup through clientFor to the draining SOURCE node, so guarding
// there would break the drain it is meant to protect.
func (r *Router) refuseIfDraining(serverID string) error {
	if r.drainingCheck == nil {
		return nil
	}
	if nodeID, ok := r.nodeOf(serverID); ok && r.drainingCheck(nodeID) {
		return fmt.Errorf("cluster: node %q draining, wake refused", nodeID)
	}
	return nil
}

// refuseIfMoving rejects an operation that would WRITE into serverID's data
// dir, DESTROY it (Deprovision), or record a central-DB row about its bytes,
// while a node move is in flight. Nil-safe: an unwired check is inert, exactly
// like drainingCheck.
//
// Every one of these methods routes by serverID -> registry cache -> the
// SOURCE node for the entire span between servermove's transfer snapshot and
// the node_id flip, and the source's data dir is deleted by the move's own
// cleanup right after. Without this gate the write is simply gone, with no
// error anywhere (whole-branch review, IMPORTANT 3). The move's own writes
// are unaffected: they go through the node-ADDRESSED methods
// (ImportServerDataToNode/ImportBackupToNode/DeprovisionOnNode) and through
// CreateTransferSnapshot, none of which resolve through this path.
//
// NOT covered here, and it cannot be: SFTP writes reach the node's filesystem
// directly, bypassing the control plane entirely. That window is documented
// in docs/ops/fleet.md rather than pretended away.
func (r *Router) refuseIfMoving(serverID, op string) error {
	if r.movingCheck != nil && r.movingCheck(serverID) {
		return fmt.Errorf("cluster: %s %s: %w", op, serverID, lifecycle.ErrServerMoving)
	}
	return nil
}

// EnsureRunning delegates to NodeClient.EnsureRunning on the owning node.
func (r *Router) EnsureRunning(ctx context.Context, serverID string) (string, error) {
	if err := r.refuseIfDraining(serverID); err != nil {
		return "", err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return "", err
	}
	return nc.EnsureRunning(ctx, serverID)
}

// StartAsync resolves the server spec and calls NodeClient.StartAsyncSpec on the owning node.
func (r *Router) StartAsync(ctx context.Context, serverID string) error {
	if err := r.refuseIfDraining(serverID); err != nil {
		return err
	}
	nodeID, ok := r.nodeOf(serverID)
	if !ok {
		return ErrUnknownNode
	}
	r.mu.RLock()
	nc, ncOK := r.nodes[nodeID]
	r.mu.RUnlock()
	if !ncOK {
		return ErrUnknownNode
	}
	spec, ok := r.specOf(serverID)
	if !ok {
		return ErrUnknownNode
	}
	return nc.StartAsyncSpec(ctx, spec)
}

// Hibernate calls NodeClient.HibernateID on the owning node.
func (r *Router) Hibernate(ctx context.Context, serverID string) error {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.HibernateID(ctx, serverID)
}

// Restart resolves the server spec and calls NodeClient.RestartSpec on the owning node.
func (r *Router) Restart(ctx context.Context, serverID string) error {
	if err := r.refuseIfDraining(serverID); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	spec, ok := r.specOf(serverID)
	if !ok {
		return ErrUnknownNode
	}
	return nc.RestartSpec(ctx, spec)
}

// HibernateAsync submits a non-blocking stop on the owning node.
func (r *Router) HibernateAsync(ctx context.Context, serverID string) error {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.HibernateAsyncID(ctx, serverID)
}

// RestartAsync submits a non-blocking stop-then-start on the owning node.
//
// Drain-gated like every other path that can start a container. It was the
// only one that wasn't (audit 2026-08-27) — and the asymmetry pointed the
// wrong way: this is the PANEL's path (api.RestartServer routes here), while
// the gated blocking Restart is reached only by admin tooling. An owner could
// restart a server straight onto a node whose data was being copied away and
// which was about to be destroyed.
func (r *Router) RestartAsync(ctx context.Context, serverID string) error {
	if err := r.refuseIfDraining(serverID); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	spec, ok := r.specOf(serverID)
	if !ok {
		return ErrUnknownNode
	}
	return nc.RestartAsyncSpec(ctx, spec)
}

// Provision routes to the node indicated by srv.NodeID and calls NodeClient.ProvisionSpec.
func (r *Router) Provision(ctx context.Context, srv store.Server, usedPorts []int) (string, error) {
	r.mu.RLock()
	nc, ok := r.nodes[srv.NodeID]
	r.mu.RUnlock()
	if !ok {
		return "", ErrUnknownNode
	}
	return nc.ProvisionSpec(ctx, srv, usedPorts)
}

// ProvisionFresh is Provision for a server that is being CREATED — CreateServer
// is its one caller. It routes the same way (by srv.NodeID) onto the node's
// fresh path, which moves anything already under the id aside before the
// container is created (NodeClient.ProvisionFreshSpec). Re-provision and a
// move's target stay on Provision: there the data dir is the server's own.
func (r *Router) ProvisionFresh(ctx context.Context, srv store.Server, usedPorts []int) (string, error) {
	r.mu.RLock()
	nc, ok := r.nodes[srv.NodeID]
	r.mu.RUnlock()
	if !ok {
		return "", ErrUnknownNode
	}
	return nc.ProvisionFreshSpec(ctx, srv, usedPorts)
}

// Deprovision calls NodeClient.DeprovisionID on the owning node.
//
// Gated by refuseIfMoving — the destructive member of that list. Everything
// else it guards loses a WRITE when a move is in flight; this one removes the
// container and data dir the move is copying FROM, and servermove.Move takes
// no server lock, so nothing else stops the race. It became reachable by a
// customer with ADR-0073's owner-triggered move (final fix wave, IMPORTANT
// 5): the panel keeps Delete one click away in the overflow menu while
// telling them their server "is offline until this finishes".
//
// The move's own source cleanup is unaffected: it goes through the
// node-ADDRESSED DeprovisionOnNode, which does not resolve through this path.
func (r *Router) Deprovision(ctx context.Context, serverID string) error {
	if err := r.refuseIfMoving(serverID, "Deprovision"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.DeprovisionID(ctx, serverID)
}

// DeprovisionKeepBackup calls NodeClient.DeprovisionKeepBackupID on the
// owning node, preserving the server's on-disk backup directory (Task B5's
// free-tier reaper: backup-then-delete must not destroy the backup it just
// took before the nightly offsite-mirror cron can copy it to R2).
func (r *Router) DeprovisionKeepBackup(ctx context.Context, serverID string) error {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.DeprovisionKeepBackupID(ctx, serverID)
}

// CapacityForNode returns the capacity snapshot for the named node. ok=false
// means there is no reading: the node is not wired, the liveness check reports
// it down (SetDownCheck), or its read failed or ran past CapacityTimeout.
// Callers must treat that as unknown — never as a zero snapshot, which reads
// as "no cores usable" and turns an unreachable machine into a false "at
// capacity" claim.
func (r *Router) CapacityForNode(nodeID string) (lifecycle.CapacitySnapshot, bool) {
	r.mu.RLock()
	nc, ok := r.nodes[nodeID]
	down := r.downCheck
	r.mu.RUnlock()
	if !ok {
		return lifecycle.CapacitySnapshot{}, false
	}
	if _, inProcess := nc.(*localNode); !inProcess && down != nil && down(nodeID) {
		return lifecycle.CapacitySnapshot{}, false
	}
	snap, err := nc.CapacitySnapshot(context.Background())
	if err != nil {
		log.Printf("cluster: capacity read from node %s: %v", nodeID, err)
		return lifecycle.CapacitySnapshot{}, false
	}
	return snap, true
}

// AddNode registers (or replaces) a NodeClient under nodeID. Safe for
// concurrent use; intended for wiring remote nodes from main.go and for
// dynamic node registration (e.g. after a Heartbeat reconnects a node).
func (r *Router) AddNode(id string, nc NodeClient) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nodes[id] = nc
}

// RemoveNode unregisters the NodeClient for id, if present. Safe for
// concurrent use; a no-op when id is unknown. The caller is responsible for
// closing any underlying transport — the Router holds only the NodeClient.
func (r *Router) RemoveNode(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.nodes, id)
}

// Nodes returns a shallow copy of the node map (nodeID → NodeClient).
// The copy is safe to read without holding the lock; mutations to it do
// NOT affect the Router's internal map.
func (r *Router) Nodes() map[string]NodeClient {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]NodeClient, len(r.nodes))
	for k, v := range r.nodes {
		out[k] = v
	}
	return out
}

// ListFiles returns the directory listing for path under the server's data dir.
func (r *Router) ListFiles(ctx context.Context, serverID, path string) ([]FileEntry, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return nil, err
	}
	return nc.ListFiles(ctx, serverID, path)
}

// StatPath measures a subtree on the node that owns serverID. Read-only, so it
// is NOT gated by refuseIfMoving (mirrors ListFiles).
func (r *Router) StatPath(ctx context.Context, serverID, path string) (StatResult, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return StatResult{}, err
	}
	return nc.StatPath(ctx, serverID, path)
}

// GetServerBuild reports the jar installed on the server's owning node.
func (r *Router) GetServerBuild(ctx context.Context, srv store.Server) (ServerBuild, error) {
	nc, err := r.clientFor(srv.ID)
	if err != nil {
		return ServerBuild{}, err
	}
	return nc.GetServerBuild(ctx, srv)
}

// ReadFile reads a file under the server's data dir.
func (r *Router) ReadFile(ctx context.Context, serverID, path string) ([]byte, bool, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return nil, false, err
	}
	return nc.ReadFile(ctx, serverID, path)
}

// WriteFile writes content to path under the server's data dir.
func (r *Router) WriteFile(ctx context.Context, serverID, path string, content []byte) error {
	if err := r.refuseIfMoving(serverID, "WriteFile"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.WriteFile(ctx, serverID, path, content)
}

// CreateFile writes content to a NEW path under the server's data dir,
// refusing if anything already occupies it — WriteFile's exclusive-create
// twin. Gated by refuseIfMoving like every other data-mutating file RPC: a
// create that lands on the move's source is deleted by the move's own
// cleanup.
func (r *Router) CreateFile(ctx context.Context, serverID, path string, content []byte) error {
	if err := r.refuseIfMoving(serverID, "CreateFile"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.CreateFile(ctx, serverID, path, content)
}

// DeleteFile removes path under the server's data dir.
func (r *Router) DeleteFile(ctx context.Context, serverID, path string) error {
	if err := r.refuseIfMoving(serverID, "DeleteFile"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.DeleteFile(ctx, serverID, path)
}

// RunCommand runs cmd on the server over RCON.
func (r *Router) RunCommand(ctx context.Context, serverID, cmd string) (string, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return "", err
	}
	return nc.RunCommand(ctx, serverID, cmd)
}

// RunConsoleCommand runs cmd the way an owner typing in the panel console
// expects: on the server's real console when that is possible, over RCON
// otherwise. Returns the output (empty on the console path) and which delivery
// actually happened.
func (r *Router) RunConsoleCommand(ctx context.Context, serverID, cmd string) (string, string, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return "", "", err
	}
	return nc.RunConsoleCommand(ctx, serverID, cmd)
}

// ServerLogs returns log lines for the server, with cursor-based pagination.
func (r *Router) ServerLogs(ctx context.Context, serverID, cursor string, tail int) ([]string, string, bool, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return nil, cursor, false, err
	}
	return nc.ServerLogs(ctx, serverID, cursor, tail)
}

// ResetWorld deletes the server's world directories.
func (r *Router) ResetWorld(ctx context.Context, serverID string) error {
	if err := r.refuseIfMoving(serverID, "ResetWorld"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	// Resolve the spec (like BeginInstall): which directories a world IS depends
	// on level-name, and passing only the id is what let the local path delete
	// the wrong world while leaving the active one intact (audit 2026-08-27).
	spec, ok := r.specOf(serverID)
	if !ok {
		return ErrUnknownNode
	}
	return nc.ResetWorld(ctx, spec)
}

// BeginInstall starts an async modpack pre-install pass for the server.
// Resolves the server spec (like StartAsync) because the installer needs it.
func (r *Router) BeginInstall(ctx context.Context, serverID string) (bool, error) {
	if r.movingCheck != nil && r.movingCheck(serverID) {
		return false, fmt.Errorf("cluster: BeginInstall %s: %w", serverID, lifecycle.ErrServerMoving)
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return false, err
	}
	spec, ok := r.specOf(serverID)
	if !ok {
		return false, ErrUnknownNode
	}
	return nc.BeginInstall(ctx, spec)
}

// DirSizeMB measures the server's data dir on the node that owns it.
//
// The disk-quota sweep runs on the control node, but a server's bytes live on
// whichever node runs it — so this MUST be routed, exactly like the file and
// backup RPCs. Measuring the control node's own filesystem instead was the
// 2026-07-26 bug: 17 of 23 prod servers recorded 0 MB, which both disabled
// quota enforcement for them and showed a fabricated "0 GB" in the panel.
//
// exists=false, or any error, means "no measurement" — the caller must record
// nothing rather than zero.
func (r *Router) DirSizeMB(ctx context.Context, serverID string) (int64, bool, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return 0, false, err
	}
	return nc.DirSizeMB(ctx, serverID)
}

// Diagnose collects one lag diagnosis for serverID on the node that runs it.
//
// A server's instruments — container stats, JVM exporter, RCON — live on
// whichever node runs it, exactly like its bytes do for DirSizeMB above, so
// this MUST be routed rather than measured wherever the caller happens to
// be running. Measuring the wrong node here would not merely be imprecise —
// it would answer with that OTHER box's own platform, or find no container
// to ask at all, which is worse than the 2026-07-26 DirSizeMB bug: that one
// at least failed toward an honest (if wrong) zero, this would fail toward a
// plausible-looking but entirely fabricated answer.
//
// includeContent is always true here: the callers this slice wires up (the
// manual "Diagnose now" RPC and the dip-triggered auto-snapshot, both
// consuming this exact serverID-only signature) always want the full
// picture. A caller that only needs the cheap platform block can still go
// through the routed NodeClient.Diagnose directly.
//
// Error means "unknown": the caller must record NOTHING — never a
// zero-value Snapshot standing in for "we didn't measure" (same contract as
// NodeClient.Diagnose and DirSizeMB above).
func (r *Router) Diagnose(ctx context.Context, serverID string) (diagnose.Snapshot, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return diagnose.Snapshot{}, err
	}
	return nc.Diagnose(ctx, serverID, true)
}

// CreateBackup snapshots the server's data dir.
func (r *Router) CreateBackup(ctx context.Context, serverID, kind string) (BackupMeta, error) {
	if err := r.refuseIfMoving(serverID, "CreateBackup"); err != nil {
		return BackupMeta{}, err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return BackupMeta{}, err
	}
	return nc.CreateBackup(ctx, serverID, kind)
}

// CreateTransferSnapshot snapshots serverID's CURRENT data dir into an
// archive WITHOUT persisting backup metadata and WITHOUT running retention
// pruning — see NodeClient.CreateTransferSnapshot's doc comment. Used by
// servermove.Move to copy a server's live world onto a new node; NEVER use
// Router.CreateBackup for this: on a remote node it persists a row into that
// node's own backup store — and until bak-02 stopped agent-side pruning it
// also pruned retention, which could delete the customer's oldest real
// backup to make room for the ephemeral transfer snapshot (task-6 review
// IMPORTANT finding 4).
func (r *Router) CreateTransferSnapshot(ctx context.Context, serverID string) (BackupMeta, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return BackupMeta{}, err
	}
	return nc.CreateTransferSnapshot(ctx, serverID)
}

// DeleteTransferSnapshotOnNode removes a snapshot created by
// CreateTransferSnapshot — its delete-side counterpart — from the EXPLICITLY
// NAMED node: the one CreateTransferSnapshot resolved when it took it. NOT
// resolved by id: its one caller (servermove's cleanup after a failed move)
// runs after a flip that may have moved the routing to the target although it
// reported an error, and resolved by id the delete then went to the target,
// where the control-node leg takes a missing file as success — the snapshot
// stayed on the source, unlogged (orphan-guard review 2). NEVER use plain
// Router.DeleteBackup for this either: on the local/control leg it requires a
// successful store lookup before touching the filesystem, and a transfer
// snapshot has no store row — DeleteBackup is a guaranteed no-op there
// (task-7 review IMPORTANT finding 1; see NodeClient.DeleteTransferSnapshot's
// doc comment).
func (r *Router) DeleteTransferSnapshotOnNode(ctx context.Context, nodeID, serverID, backupID string) error {
	r.mu.RLock()
	nc, ok := r.nodes[nodeID]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("cluster: DeleteTransferSnapshotOnNode: %w %q", ErrUnknownNode, nodeID)
	}
	return nc.DeleteTransferSnapshot(ctx, serverID, backupID)
}

// DownloadTransferSnapshot streams a snapshot created by
// CreateTransferSnapshot to w, resolving the CURRENT owning node the same way
// its create/delete siblings do. NEVER use plain Router.DownloadBackup for
// this: on the local/control leg that resolves the archive through
// store.GetBackup, and a transfer snapshot has no store row — against central
// Postgres it is a guaranteed ErrNotFound, which is exactly how the first
// real production migration failed (2026-07-30, "download: backup not
// found"). See NodeClient.DownloadTransferSnapshot's doc comment.
//
// Router.DownloadBackup stays as it is and stays in use for CUSTOMER backup
// archives (servermove's streamBackups, the panel's download): those DO have
// central rows, and their store lookup is a real ownership check worth
// keeping.
func (r *Router) DownloadTransferSnapshot(ctx context.Context, serverID, backupID string, w io.Writer) error {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.DownloadTransferSnapshot(ctx, serverID, backupID, w)
}

// ListBackups returns all backups for the server, newest-first.
func (r *Router) ListBackups(ctx context.Context, serverID string) ([]BackupMeta, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return nil, err
	}
	return nc.ListBackups(ctx, serverID)
}

// RestoreBackup restores backupID for the server.
func (r *Router) RestoreBackup(ctx context.Context, serverID, backupID string) error {
	if err := r.refuseIfMoving(serverID, "RestoreBackup"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.RestoreBackup(ctx, serverID, backupID)
}

// DeleteBackup removes backupID for the server.
func (r *Router) DeleteBackup(ctx context.Context, serverID, backupID string) error {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.DeleteBackup(ctx, serverID, backupID)
}

// DownloadBackup streams the backup archive for backupID to w.
func (r *Router) DownloadBackup(ctx context.Context, serverID, backupID string, w io.Writer) error {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.DownloadBackup(ctx, serverID, backupID, w)
}

// DownloadFile streams the file at path under the server's data dir to w.
func (r *Router) DownloadFile(ctx context.Context, serverID, path string, w io.Writer) error {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.DownloadFile(ctx, serverID, path, w)
}

// ImportWorld replaces the server's world with the archive read from rd.
func (r *Router) ImportWorld(ctx context.Context, serverID string, rd io.Reader) error {
	if err := r.refuseIfMoving(serverID, "ImportWorld"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.ImportWorld(ctx, serverID, rd)
}

// StageWorldImport stages a world import from rd on the server's node (R-N4
// B7b): extracted beside its data dir, which is left alone. It answers the
// node it staged on — even with an error, once one was resolved — and the
// rest of the import goes to that node by name: the server may be deleted or
// moved while the upload runs, and the staged files stay where they landed.
func (r *Router) StageWorldImport(ctx context.Context, serverID string, rd io.Reader) (string, error) {
	if err := r.refuseIfMoving(serverID, "StageWorldImport"); err != nil {
		return "", err
	}
	nodeID, ok := r.nodeOf(serverID)
	if !ok {
		return "", ErrUnknownNode
	}
	nc, ok := r.node(nodeID)
	if !ok {
		return "", ErrUnknownNode
	}
	return nodeID, nc.StageWorldImport(ctx, serverID, rd)
}

// CommitWorldImport replaces the server's data dir with the import staged on
// nodeID — only while that is still the server's node: a server that moved
// during the upload answers ErrStagedElsewhere, and nothing changes.
func (r *Router) CommitWorldImport(ctx context.Context, nodeID, serverID string) error {
	if err := r.refuseIfMoving(serverID, "CommitWorldImport"); err != nil {
		return err
	}
	cur, ok := r.nodeOf(serverID)
	if !ok {
		return ErrUnknownNode
	}
	if cur != nodeID {
		return fmt.Errorf("cluster: CommitWorldImport %s: staged on %s, the server is on %s: %w", serverID, nodeID, cur, ErrStagedElsewhere)
	}
	nc, ok := r.node(nodeID)
	if !ok {
		return ErrUnknownNode
	}
	return nc.CommitWorldImport(ctx, serverID)
}

// DiscardWorldImport drops the import staged on nodeID. Addressed by node,
// not resolved by id, and not refused during a move: the server may have been
// deleted or moved since the upload, and its staged files must not be
// stranded on the node they landed on.
func (r *Router) DiscardWorldImport(ctx context.Context, nodeID, serverID string) error {
	nc, ok := r.node(nodeID)
	if !ok {
		return fmt.Errorf("cluster: DiscardWorldImport: node %q: %w", nodeID, ErrUnknownNode)
	}
	return nc.DiscardWorldImport(ctx, serverID)
}

// node is the client for nodeID, if it is registered.
func (r *Router) node(nodeID string) (NodeClient, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	nc, ok := r.nodes[nodeID]
	return nc, ok
}

// ImportServerDataToNode dials the specific nodeID (NOT the server's currently
// assigned node) and streams the data-dir archive to it. Used by drain to place
// a server's world on its NEW node before reassignment.
func (r *Router) ImportServerDataToNode(ctx context.Context, nodeID, serverID string, rd io.Reader) error {
	r.mu.RLock()
	nc, ok := r.nodes[nodeID]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("cluster: ImportServerDataToNode: unknown node %q", nodeID)
	}
	return nc.ImportServerData(ctx, serverID, rd)
}

// ImportBackupToNode streams a single backup archive to the EXPLICITLY NAMED
// node (not the server's currently assigned/owning node) — a server move
// copies its backup history onto the destination before the server's node_id
// flips, so the archive must reach the target even while ownership still
// points at the source.
func (r *Router) ImportBackupToNode(ctx context.Context, nodeID, serverID, backupID string, rd io.Reader) error {
	r.mu.RLock()
	nc, ok := r.nodes[nodeID]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("cluster: ImportBackupToNode: unknown node %q", nodeID)
	}
	return nc.ImportBackup(ctx, serverID, backupID, rd)
}

// DeprovisionOnNode calls DeprovisionID on the EXPLICITLY NAMED node, not on
// the one the server currently belongs to. This is used to clean up the source
// node after a server has been moved to a new node: at that point, the server's
// node_id already points to the target, and calling the regular Deprovision
// would delete the freshly migrated data instead of cleaning up the source.
func (r *Router) DeprovisionOnNode(ctx context.Context, nodeID, serverID string) error {
	r.mu.RLock()
	nc, ok := r.nodes[nodeID]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("cluster: DeprovisionOnNode: unknown node %q", nodeID)
	}
	return nc.DeprovisionID(ctx, serverID)
}

// RenameServerOnNode renames on the EXPLICITLY NAMED node. Addressed by node,
// not resolved by id, because mid-rename the id resolves to nothing stable.
// An unregistered node is ErrUnknownNode: nothing was called, which the
// orchestrator (api.RenameServer) needs to tell apart from a failed call.
func (r *Router) RenameServerOnNode(ctx context.Context, nodeID, oldID, newID string) error {
	r.mu.RLock()
	nc, ok := r.nodes[nodeID]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("cluster: RenameServerOnNode: %w %q", ErrUnknownNode, nodeID)
	}
	return nc.RenameServer(ctx, oldID, newID)
}

// ClearOnNode clears everything under serverID on the EXPLICITLY NAMED node
// and fails unless it verifiably went (NodeClient.ClearID): the fail-closed
// twin of DeprovisionOnNode, for a server move clearing its target
// (servermove.Deps.ClearTarget). Addressed by node for the same reason as
// DeprovisionOnNode — the registry still resolves the server to its source.
// The source cleanup stays on DeprovisionOnNode: after the flip, a directory
// left on the old node is a disk leak, not a reason to fail a finished move.
func (r *Router) ClearOnNode(ctx context.Context, nodeID, serverID string) error {
	r.mu.RLock()
	nc, ok := r.nodes[nodeID]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("cluster: ClearOnNode: %w %q", ErrUnknownNode, nodeID)
	}
	return nc.ClearID(ctx, serverID)
}

// UploadMod streams rd to relPath inside the server's data dir.
func (r *Router) UploadMod(ctx context.Context, serverID, relPath string, rd io.Reader, capBytes, expectedSize int64) error {
	if err := r.refuseIfMoving(serverID, "UploadMod"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.UploadMod(ctx, serverID, relPath, rd, capBytes, expectedSize)
}

// RenamePath moves/renames a path under the server's data dir.
func (r *Router) RenamePath(ctx context.Context, serverID, from, to string) error {
	if err := r.refuseIfMoving(serverID, "RenamePath"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.RenamePath(ctx, serverID, from, to)
}

// Mkdir creates a directory under the server's data dir.
func (r *Router) Mkdir(ctx context.Context, serverID, path string) error {
	if err := r.refuseIfMoving(serverID, "Mkdir"); err != nil {
		return err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.Mkdir(ctx, serverID, path)
}

// CopyPath recursively copies from→to under the server's data dir (bounded by maxBytes).
func (r *Router) CopyPath(ctx context.Context, serverID, from, to string, maxBytes int64) (int64, error) {
	if err := r.refuseIfMoving(serverID, "CopyPath"); err != nil {
		return 0, err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return 0, err
	}
	return nc.CopyPath(ctx, serverID, from, to, maxBytes)
}

// ExtractArchive unpacks an archive already under the server's data dir into
// destRel, on the node that owns the server. Gated by refuseIfMoving like
// every other data-mutating file RPC: a write that lands on the move's
// source is deleted by the move's own cleanup.
func (r *Router) ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error) {
	if err := r.refuseIfMoving(serverID, "ExtractArchive"); err != nil {
		return backup.Extracted{}, err
	}
	nc, err := r.clientFor(serverID)
	if err != nil {
		return backup.Extracted{}, err
	}
	return nc.ExtractArchive(ctx, serverID, archiveRel, destRel, capBytes, maxEntries)
}

// CreateDatabase provisions a new MySQL/MariaDB database on the node that owns the server.
func (r *Router) CreateDatabase(ctx context.Context, serverID, dbName, dbUser, password string) (string, int32, error) {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return "", 0, err
	}
	return nc.CreateDatabase(ctx, serverID, dbName, dbUser, password)
}

// DropDatabase removes the database and user on the node that owns the server.
func (r *Router) DropDatabase(ctx context.Context, serverID, dbName, dbUser string) error {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.DropDatabase(ctx, serverID, dbName, dbUser)
}

// RotateDatabasePassword updates the password for dbUser on the node that owns the server.
func (r *Router) RotateDatabasePassword(ctx context.Context, serverID, dbUser, password string) error {
	nc, err := r.clientFor(serverID)
	if err != nil {
		return err
	}
	return nc.RotateDatabasePassword(ctx, serverID, dbUser, password)
}
