package servermove

import (
	"context"
	"fmt"
	"io"
	"sort"
	"time"

	"mchost/internal/backup"
	"mchost/internal/rebalance"
)

// cleanupTimeout bounds the best-effort transfer-snapshot delete
// (cleanupTransferSnapshot). It runs on a context detached from the
// pipeline's own ctx (see that function's doc comment), so it needs its own
// budget rather than inheriting one; 30s mirrors cluster.remoteNode's
// default per-RPC timeout (rpcCtx) — this is a small metadata-plus-one-file
// delete, not a multi-GB transfer, so it does not need backupCreateTimeout's
// 30-minute budget.
//
// cleanupTarget uses the same budget for its node calls. There it bounds how
// long the move waits, not the delete: remoteNode.ClearID's Deprovision gets
// the same 30s rpcCtx anyway, and the node's directory removal does not stop
// when the caller gives up, so a big copy may still be going away after the
// move has logged the cleanup as failed — its verification calls then time
// out, and the failure is logged, never silently passed.
const cleanupTimeout = 30 * time.Second

// flipTimeout bounds the node flip (Deps.SetServerNode), which runs on a
// context detached from the caller's (Mover.flip) and so needs a bound of its
// own. The production binding, registry.Cache.SetServerNode, is one
// single-row UPDATE and one single-row SELECT on the control plane's own
// Postgres, plus — only after a failed write — a re-read with its own 10s
// bound (registry's nodeFlipRecheckTimeout). 30s is cleanupTimeout's budget;
// a flip that needs longer means the database is in trouble, and a statement
// cut off by this deadline is the ambiguous outcome the registry's re-read and
// Deps.NodeOf's agreement check exist for — no longer one any caller who
// gives up can cause.
const flipTimeout = 30 * time.Second

// dnsRepointTimeout bounds the post-flip DNS repoint (Deps.RepointDNS), which
// like cleanupTransferSnapshot runs on a context detached from the caller's —
// see the call site for why — and therefore needs a budget of its own.
//
// Derived from what the production binding actually does, not picked for
// roundness: clouddns.Cloudflare caps every HTTP attempt at 15s (its
// http.Client.Timeout) and retries a call up to 3 times on transport/5xx
// errors, and the binding issues at most three such calls in the delete
// direction (list the zone to check ownership, then DeleteA's own lookup plus
// the delete). Three minutes is the first whole minute above that worst case
// (3 × 3 × 15s = 135s). It is a ceiling for a Cloudflare outage, not an
// expected duration — the happy path is two calls answering in well under a
// second.
const dnsRepointTimeout = 3 * time.Minute

// postFlipTimeout bounds the steps that complete a move once its flip has
// landed — Provision on the target, SetAddr, DeprovisionOn of the source,
// MarkMoved — which run on a context detached from the caller's (see Move) and
// so need a bound of their own. It is generous on purpose: running out of it
// during Provision stops the move before the DNS repoint, the half-move this
// detaching exists to prevent. An agent's Provision and Deprovision RPCs bound
// themselves at 30s each (cluster's rpcCtx), and SetAddr and MarkMoved are
// single-row writes, but on the control node Provision creates the container
// on this context, and lifecycle's dockerEngine.Create pulls the image first
// when the node does not have it — a download with no bound of its own. The
// DNS repoint's detached run, up to dnsRepointTimeout, passes on the same
// clock. Thirty minutes is a ceiling for a registry, a node or a database in
// trouble, not an expected duration.
//
// It only widens the control node's leg. On an agent, Provision is one RPC
// under rpcCtx's 30s, and the agent's handler hands that deadline on to
// dockerEngine.Create — the image pull included; the tag depends on the Java
// version the server needs. So a move onto an agent that never ran that tag
// can still fail after the flip, at 30s, before the DNS repoint (orphan-guard
// review 5, M-6; pulling on the target before the flip is in the backlog).
const postFlipTimeout = 30 * time.Minute

// Deps is the move pipeline's dependency surface: every step is a bare
// function, not a concrete *cluster.Router/*registry.Cache/*store.Store —
// this package must be unit-testable with no live cluster, no Postgres, and
// no Docker (see task-6-brief resolution #1). Production wiring (a later
// task) binds these to the real registry.Cache.SetServerNode,
// cluster.Router.{ImportServerDataToNode,ImportBackupToNode,DeprovisionOnNode},
// and store.Store.MarkServerNodeMoved.
type Deps struct {
	// State reports serverID's CURRENT lifecycle state, read fresh from the
	// source of truth (the registry cache / DB), NEVER from a snapshot the
	// caller took earlier. Move re-reads it immediately AFTER Inflight.Begin
	// — the first instant further wakes are refused — and aborts if the
	// server is awake (spec §6 step 1, whole-branch review IMPORTANT 4).
	//
	// A caller's own check is not enough and cannot be: MigrateServer
	// verifies "hibernated" BEFORE Begin, and the rebalance loop's snapshot is
	// several RPCs old by the time it calls Move (per-server blockers, then a
	// live DirSizeMB that walks the whole world tree). A player joining inside
	// that window gets a running server force-hibernated by an automatic
	// rebalance — which spec §1 puts explicitly out of scope.
	//
	// Required: a nil State makes Move refuse (fail closed), the same way a
	// nil *Inflight does. Both are the gate itself, not an optional extra.
	State func(ctx context.Context, serverID string) (state string, err error)
	// Hibernate stops the server on its current (source) node so its data dir
	// is quiescent before it is snapshotted.
	Hibernate func(ctx context.Context, serverID string) error
	// CreateBackup snapshots the server's CURRENT data dir (wherever it lives
	// right now — the source, since the node hasn't flipped yet) and returns
	// an ephemeral backupID used purely as a data-transfer vehicle.
	//
	// MUST be bound to cluster.Router.CreateTransferSnapshot — NEVER to
	// Router.CreateBackup. This is not a style preference: Router.CreateBackup
	// maps (on a remote agent node) to BackupOps.Create, which inserts a row
	// into that node's OWN backup store — and, until bak-02 stopped agent-side
	// pruning, then pruned anything beyond retention. On a server already at
	// its retention limit, that prune deleted the customer's OLDEST REAL
	// backup to make room for this throwaway transfer snapshot — a genuine,
	// silent, unrecoverable data-loss bug (task-6-brief review IMPORTANT
	// finding 4). CreateTransferSnapshot
	// (NodeClient/Router method, backed by BackupOps.CreateFile /
	// backup.Manager.CreateFile) is the primitive proven NOT to persist or
	// prune on either the local or the remote leg — see its doc comment.
	CreateBackup func(ctx context.Context, serverID string) (backupID string, err error)
	// DownloadSnapshot streams the EPHEMERAL TRANSFER SNAPSHOT (CreateBackup's
	// result) from wherever the server currently lives. Deliberately a
	// separate hook from DownloadBackup below — the two legs carry different
	// archives with different metadata contracts, and collapsing them is the
	// bug this field exists to prevent.
	//
	// MUST be bound to cluster.Router.DownloadTransferSnapshot — NEVER to
	// plain Router.DownloadBackup. Same asymmetry, same reason as
	// DeleteBackup below: DownloadBackup's local/control-node leg
	// (backup.Manager.Open) calls store.GetBackup FIRST and returns its error
	// BEFORE opening any file. A transfer snapshot has no store row by
	// construction (CreateTransferSnapshot goes through
	// backup.Manager.CreateFile, which never inserts one — that is exactly
	// what keeps it out of the customer's backup list and out of retention
	// pruning), and the control node's store is central Postgres with no
	// filesystem-scan fallback, so the lookup returns ErrNotFound and the
	// stream never starts. That is not hypothetical: it is how the FIRST real
	// production migration failed, minutes after the feature shipped
	// (2026-07-30, MigrateServer a11 na-1 -> na-2 -> HTTP 500, "servermove:
	// stream data a11 -> na-2: download: backup not found"). na-1 is the
	// control node and the default node for most of the fleet, so this broke
	// the majority of moves while looking fine on agent-sourced ones, whose
	// agentBackupStore.GetBackup does have that fallback.
	//
	// Required: a nil DownloadSnapshot makes Move refuse rather than panic
	// mid-pipeline (the server is already hibernated and snapshotted by then).
	DownloadSnapshot func(ctx context.Context, serverID, backupID string, w io.Writer) error
	// DownloadBackup streams one CUSTOMER-VISIBLE backup archive (an entry
	// ListBackups returned) from wherever the server currently lives.
	//
	// This one stays bound to plain cluster.Router.DownloadBackup, and that is
	// correct: every id it is called with came from the central backups table,
	// so the store lookup resolves — and its ownership check (the row's
	// server_id must match) is a real guard worth keeping on customer data.
	// The transfer snapshot is the odd one out, not this.
	DownloadBackup func(ctx context.Context, serverID, backupID string, w io.Writer) error
	// ImportData extracts an archive as the new /data dir on the EXPLICITLY
	// NAMED node (not the server's currently assigned node) — places the
	// live world on the target before the node_id flip.
	ImportData func(ctx context.Context, nodeID, serverID string, r io.Reader) error
	// ListBackups returns the customer-visible backup history for serverID —
	// each backup's id, kind and time, in any order: streamBackups orders the
	// copy itself (see streamOrder).
	ListBackups func(ctx context.Context, serverID string) ([]BackupRef, error)
	// ImportBackup places a single backup archive as-is (not extracted) on
	// the EXPLICITLY NAMED node, preserving the customer's restore history
	// across the move.
	ImportBackup func(ctx context.Context, nodeID, serverID, backupID string, r io.Reader) error
	// DetachNetworkMember detaches serverID from any server-network it is
	// CURRENTLY a member of — network_id, public_join_disabled and
	// network_port are all cleared — and records an audit entry an owner can
	// see (task 14, ADR-0050). A no-op (nil error) when the server is not
	// currently a member.
	//
	// MUST run before SetServerNode, with nothing else in between (see
	// Move's step-order doc comment): a server must never exist, even for one
	// write, as "new node, old network_port" — after task 11 network_port
	// lives on a (node_id, network_port) unique index, so a still-attached
	// member's port can collide with a backend that already exists on toNode,
	// turning what used to be silent route corruption (the proxy staying
	// behind on fromNode while routing kept believing the member) into a
	// drain that stalls mid-evacuation on 23505. Detaching first turns both
	// failure modes into one honest, audited outcome: the backend leaves the
	// network, and the owner's audit log says why. Re-attaching it to
	// whatever proxy (if any) exists for this network on toNode is
	// deliberately NOT attempted here — see task-14-brief: a node move must
	// never silently repoint a route live players are using, and toNode may
	// not run this network's proxy at all.
	//
	// Required: a nil DetachNetworkMember makes Move refuse before anything
	// is touched, the same as State/DownloadSnapshot/RepointDNS — a move that
	// cannot honestly detach a network member is a move that must not reach
	// the flip this step exists to protect.
	DetachNetworkMember func(ctx context.Context, serverID, toNode string) error
	// SetServerNode is the write-through node reassignment (registry.Cache,
	// NOT the raw store method) — the flip. Safe to call only once the data
	// exists on both nodes AND, per DetachNetworkMember above, the server is
	// no longer a network member with a node-local port that could collide
	// on toNode. Move calls it on a context detached from its caller's, under
	// flipTimeout, and only while the caller is still there (see the call
	// site).
	SetServerNode func(ctx context.Context, serverID, nodeID string) error
	// Provision starts the server on its (now current, post-flip) node and
	// returns its reachable address.
	Provision func(ctx context.Context, serverID string) (addr string, err error)
	// SetAddr persists the freshly provisioned address.
	SetAddr func(ctx context.Context, serverID, addr string) error
	// RepointDNS makes the server's PUBLIC address resolve to the node it now
	// lives on, addressed EXPLICITLY by nodeID for the same reason
	// DeprovisionOn is — an id-addressed binding would re-resolve through
	// whatever the registry happens to say at that instant, and this call must
	// be about ONE named node, not about "wherever the server is now".
	//
	// A server's public name is a Cloudflare A-record pointing at its node's
	// IP (ADR-0046, internal/clouddns), and until this hook existed nothing in
	// this pipeline touched it. The first real production migration (a11,
	// na-1 -> na-2, 2026-07-30) moved the data, the backups and the running
	// container correctly, and still kicked every joining player with "This
	// server is currently unavailable": the record kept pointing at the source
	// node, whose edge no longer owns the server, until api.ReconcileDNS's
	// next tick rewrote it.
	//
	// What "repoint" MEANS for a given target is left entirely to the binding
	// (cmd/controlplane), because it is infrastructure knowledge and this
	// package holds none: a node with a known public IP needs an explicit
	// record, while a node covered by a wildcard needs its explicit record
	// REMOVED so the wildcard resolves again. Getting that second case wrong
	// is not self-healing — see the call site.
	//
	// Required: a nil RepointDNS makes Move refuse before anything is touched,
	// like a nil State or DownloadSnapshot. A move that cannot repoint the
	// address is a move that ends with the customer pointed at a node which no
	// longer holds their world, so the honest answer is to not start it.
	RepointDNS func(ctx context.Context, serverID, nodeID string) error
	// DeprovisionOn cleans up the SOURCE node, addressed EXPLICITLY by
	// nodeID — never by serverID, which would resolve to the (already
	// flipped) target and destroy the freshly migrated data.
	DeprovisionOn func(ctx context.Context, nodeID, serverID string) error
	// MarkMoved stamps the node-rebalance cooldown. Best-effort: see Move's
	// doc comment.
	MarkMoved func(ctx context.Context, serverID string) error
	// DeleteBackup removes the ephemeral transfer snapshot (CreateBackup's
	// result) from the EXPLICITLY NAMED node — Move names fromNode, where
	// CreateBackup took it: the id still routed there then, with the latch
	// held. Used ONLY for best-effort cleanup when a move fails BEFORE the
	// flip, or when the flip itself fails (task-7-brief pitfall #3) — that
	// snapshot has no central-DB row, so no prune would ever remove it, and
	// on an agent node it would sit in that node's backup directory where it
	// could be mistaken for (and evict) a real customer archive under
	// retention. The happy path never calls this: a successful move's
	// DeprovisionOn already removes the entire source backup directory,
	// snapshot included.
	//
	// Node-addressed for the reason DeprovisionOn is. It used to resolve "the
	// server's current node" by id, and a flip that reported an error can
	// still have moved the routing to toNode (the registry brings the cache
	// along when its re-read finds the target). The delete then went to the
	// target, whose control-node leg (backup.Manager.DeleteFile) takes a
	// missing file as success: the snapshot stayed on the source with no row
	// and no log line.
	//
	// MUST be bound to cluster.Router.DeleteTransferSnapshotOnNode — NEVER to
	// plain Router.DeleteBackup. This is not interchangeable with the
	// customer-facing delete: Router.DeleteBackup's local/control-node leg
	// (backup.Manager.Delete) calls store.GetBackup FIRST and returns
	// whatever error that produces BEFORE ever touching the filesystem — it
	// only tolerates store.DeleteBackup's ErrNotFound (a row that HAD a
	// prior successful GetBackup), not GetBackup's own ErrNotFound. A
	// transfer snapshot has no store row at all (CreateFile never inserts
	// one), and the control node's store is central Postgres, which has no
	// filesystem-scan fallback the way agentBackupStore does — so
	// Router.DeleteBackup against a control-node source is a GUARANTEED
	// no-op: GetBackup returns ErrNotFound immediately, os.Remove is never
	// reached, and the archive leaks on disk forever while the log claims it
	// was cleaned up (task-7-review IMPORTANT finding 1). Router.
	// DeleteTransferSnapshotOnNode is CreateTransferSnapshot's delete-side
	// counterpart: on the local leg it goes through backup.Manager.DeleteFile,
	// which removes the file by its known canonical path with NO store
	// lookup at all; on the remote/agent leg it is safe to alias the
	// existing DeleteBackup RPC unchanged, because agentBackupStore.GetBackup
	// already has the filesystem-scan fallback that makes an untracked id
	// resolve successfully there. Optional: a nil DeleteBackup makes the
	// cleanup a silent no-op (mirrors Logf's nil-safety) rather than a
	// required step.
	DeleteBackup func(ctx context.Context, nodeID, serverID, backupID string) error
	// Logf is the sink for best-effort failures that must not fail the move
	// (MarkMoved, a failed DeleteBackup cleanup, a failed target cleanup).
	Logf func(format string, args ...any)
	// NodeOf reports the node serverID is assigned to RIGHT NOW, read fresh.
	// Move re-reads it right after the state, with the latch held — so no
	// other move can flip the server from then on — and refuses unless it is
	// fromNode.
	//
	// Callers pass fromNode from their own read, and that read can be stale:
	// the rebalance loop's snapshot is several RPCs old, and an owner move of
	// the same server can finish in between. Every step before the flip
	// reaches "the server's node" by id, not by fromNode, so a stale fromNode
	// runs the pipeline against a node the caller did not name — and
	// ClearTarget below would wipe the live server if it already lives on
	// toNode.
	//
	// The answer must be the node the id-routed steps will act on AND the one
	// the store names, and those can disagree (a flip whose write reported an
	// error but committed): the production binding (cmd/controlplane
	// newMoverDeps) reads the registry's routing entry and the store row and
	// errors unless they agree (orphan-guard review, I-1). An error refuses the
	// move before anything is touched.
	//
	// Required: a nil NodeOf makes Move refuse (fail closed), like State.
	NodeOf func(ctx context.Context, serverID string) (nodeID string, err error)
	// ClearTarget removes whatever sits under serverID on the EXPLICITLY NAMED
	// node — container, data dir and its .restore/.import siblings, RCON
	// salts, backup dir, and on an agent its registry entry and backup index —
	// and fails unless that verifiably went. Production binds it to
	// cluster.Router.ClearOnNode, the fail-closed twin of the DeprovisionOn
	// binding: Deprovision reports success over a directory it could not
	// remove (on an agent, over any error at all), which is right for a source
	// the flip already left and wrong for a target a copy is about to land on
	// (orphan-guard review, M-3). ClearOnNode returns the removal errors on the
	// control node's own leg and checks the disk afterwards on an agent; on
	// the control node's own leg it also refuses while the server's container
	// runs there. Move calls it on toNode, and only on toNode:
	//   - at the start, before the server is touched. A failed move leaves its
	//     copy on the target (prod 2026-09-23: `play` on eu-1 and `hollysmp` on
	//     eu-2, owner moves that died streaming backups); the next move of
	//     that server to that node would merge with it — the data import
	//     replaces the data dir wholesale, but the backup archives are placed
	//     one by one next to whatever is already there, and the backup sweep
	//     adopts any archive it finds as a restore point (a stale one included:
	//     a backup the customer deleted since). A stale container under the
	//     server's name would also fail the post-flip Provision;
	//   - after a failure between the first byte copied and the flip, to take
	//     back what this move put there (best effort, logged).
	// Never after the flip, and not when the flip's own outcome is unknown:
	// from then on toNode may be where the server lives.
	//
	// Required: a nil ClearTarget makes Move refuse before anything is touched.
	ClearTarget func(ctx context.Context, nodeID, serverID string) error
}

// Mover runs the node-move pipeline.
type Mover struct {
	deps     Deps
	inflight *Inflight
}

// New builds a Mover. inflight is the SAME process-wide *Inflight instance
// the wake gates consult (lifecycle.ControllerConfig.Moving,
// clustersvc controlGates.Moving) — see task-5-brief resolution #2. Move is
// the only writer of this instance (Begin/End); every other consumer only
// reads it via Moving.
func New(d Deps, inflight *Inflight) *Mover {
	return &Mover{deps: d, inflight: inflight}
}

// Move relocates serverID from fromNode to toNode.
//
// The pipeline opens by taking the inflight latch and then RE-READING the
// server's state (Deps.State) — never trusting the caller's snapshot, which
// is always older than the moment wakes actually start being refused. An
// awake server aborts the move before anything is touched. So does a server
// that no longer lives on fromNode (Deps.NodeOf). Then, still before the
// server is touched, the target is cleared of anything under the server's id
// (Deps.ClearTarget) so a previous attempt's copy never merges with this one;
// a failure after the copy began and before the flip clears it again.
//
// Step order is the single invariant that makes this safe: the node_id flip
// (SetServerNode) happens only once the server's data already exists on BOTH
// nodes (world dir via streamData, backup history via streamBackups) AND any
// network membership has been detached (Deps.DetachNetworkMember, task 14 —
// network_port lives on a (node_id, network_port) unique index since task
// 11, so a still-attached member's port could collide with an existing
// backend on toNode the instant the flip writes the new node_id) — that
// is the one moment a mid-pipeline crash cannot lose data, because the
// server is valid wherever a reader looks next. Source cleanup
// (DeprovisionOn) is addressed EXPLICITLY by fromNode and runs strictly
// after the flip: it must never be reachable by any path that hasn't already
// flipped, because DeprovisionOn is destructive (it removes both the data
// dir and the backup dir — provision.Provisioner.deprovision) and a
// serverID-addressed cleanup issued before the flip would resolve to the
// node currently holding the ONLY copy of the world.
//
// A failure before the flip leaves the source completely untouched — the
// server keeps running where it always did, and the caller can retry. So does
// a caller that gave up before the flip: the flip is never started for it.
// The flip step itself is the one ambiguous outcome: its production binding
// writes the DB and then re-reads it, so a failure there may mean either
// "never changed" or "changed but unverified" — see the comment at that call
// site, and the error it returns, which says so rather than guessing. Once
// started it runs detached from the caller, so the caller giving up can no
// longer be what cuts the write off mid-statement. A
// failure after the flip (Provision/SetAddr/RepointDNS/DeprovisionOn/
// MarkMoved) leaves the server valid and reachable on the target: the error is
// still surfaced to the caller (so an operator sees a stale public address, a
// leaked source directory or a missed cooldown stamp), but it is NOT a
// data-loss condition and does not need to be retried as a move — see the
// per-step comments below for which case is which.
func (m *Mover) Move(ctx context.Context, serverID, fromNode, toNode string) error {
	// Argument validation (task-6 review IMPORTANT finding 2), checked BEFORE
	// Begin so a rejected call never touches the inflight latch. fromNode ==
	// toNode is not just a typo guard: a post-flip failure (Provision/
	// SetAddr/DeprovisionOn/MarkMoved) intentionally leaves the server
	// flipped onto toNode (see this func's doc comment above), so a caller
	// that re-reads the server's current node from the DB before retrying
	// would legitimately end up calling Move with fromNode == toNode. Without
	// this guard the pipeline would run to completion and
	// DeprovisionOn(ctx, fromNode=toNode, serverID) would destroy the data
	// AND backup directories of the server that now lives there.
	if serverID == "" || fromNode == "" || toNode == "" {
		return fmt.Errorf("servermove: serverID, fromNode, and toNode must all be non-empty (got serverID=%q fromNode=%q toNode=%q)", serverID, fromNode, toNode)
	}
	if fromNode == toNode {
		return fmt.Errorf("servermove: %s: fromNode and toNode are both %q — refusing a self-move (this would run DeprovisionOn against the node the server now lives on)", serverID, fromNode)
	}
	if !m.inflight.Begin(serverID) {
		if m.inflight == nil {
			// Honest distinction (task-6 review minor finding): a nil
			// *Inflight means the concurrency gate itself is unconfigured,
			// not that some OTHER move actually won the race. Begin fails
			// closed on nil (Inflight.Begin's doc comment), so this refusal
			// is correct, but "already moving" would mislead an operator
			// into looking for a phantom concurrent move that doesn't exist.
			return fmt.Errorf("servermove: %s: no inflight tracker configured, refusing to move", serverID)
		}
		return fmt.Errorf("servermove: %s is already moving", serverID)
	}
	defer m.inflight.End(serverID) // released on ANY outcome, including a panic

	// Re-read the state HERE, after Begin: this is the first instant further
	// wakes are refused (lifecycle.admit / clustersvc.AuthorizeWake both
	// consult the same Inflight), so it is the first moment a "not awake"
	// answer stays true for the rest of the pipeline. Reading it any earlier —
	// as MigrateServer's own hibernated check does, and as the rebalance
	// loop's snapshot did several RPCs ago — leaves a window in which a
	// player's join wakes the server and the very next step (Hibernate) kicks
	// them back off. See Deps.State.
	if m.deps.State == nil {
		return fmt.Errorf("servermove: %s: no state hook configured, refusing to move", serverID)
	}
	// Checked HERE rather than at its call site in streamData: by the time
	// streamData runs, the server has already been hibernated and a full
	// snapshot of its world tarred up. Refusing at that point would leave a
	// customer's server stopped and an orphan archive on disk for a wiring
	// mistake that was knowable before anything was touched.
	if m.deps.DownloadSnapshot == nil {
		return fmt.Errorf("servermove: %s: no transfer-snapshot download hook configured, refusing to move", serverID)
	}
	// Same reasoning, one step further out: a move that cannot repoint the
	// public address finishes by handing the customer an address that resolves
	// to a node which no longer holds their world. Knowable before the server
	// is stopped, so refuse here rather than at the call site below.
	if m.deps.RepointDNS == nil {
		return fmt.Errorf("servermove: %s: no DNS repoint hook configured, refusing to move", serverID)
	}
	// Same reasoning again (task 14): a move that cannot detach a network
	// member must not reach the flip the detach protects, and that is
	// knowable before the server is stopped — refuse here, not at the call
	// site right before SetServerNode.
	if m.deps.DetachNetworkMember == nil {
		return fmt.Errorf("servermove: %s: no network-member detach hook configured, refusing to move", serverID)
	}
	// Same again for the target's leftovers: without a fresh node read the
	// clear below could be aimed at the node the server really lives on, and
	// without the clear the import could merge with a previous attempt's copy.
	if m.deps.NodeOf == nil {
		return fmt.Errorf("servermove: %s: no node re-read hook configured, refusing to move", serverID)
	}
	if m.deps.ClearTarget == nil {
		return fmt.Errorf("servermove: %s: no target-clear hook configured, refusing to move", serverID)
	}
	state, err := m.deps.State(ctx, serverID)
	if err != nil {
		return fmt.Errorf("servermove: %s: re-read state: %w", serverID, err)
	}
	if rebalance.IsAwake(state) {
		return fmt.Errorf("servermove: %s: state is %q, not asleep — refusing to move (it woke after the caller's own check)", serverID, state)
	}
	// Re-read the node with the latch held (see Deps.NodeOf): from here on no
	// other move can flip it, so "it is on fromNode" stays true until this
	// move's own flip — which is what makes clearing toNode below safe.
	cur, err := m.deps.NodeOf(ctx, serverID)
	if err != nil {
		return fmt.Errorf("servermove: %s: re-read node: %w", serverID, err)
	}
	if cur != fromNode {
		return fmt.Errorf("servermove: %s is on %q, not %q — refusing to move (the caller's view of its node is stale)", serverID, cur, fromNode)
	}
	// Clear the target BEFORE the server is touched (see Deps.ClearTarget): a
	// leftover of an earlier attempt must not merge with this import, and a
	// failure here costs the customer nothing — the server was not even
	// hibernated yet.
	if err := m.deps.ClearTarget(ctx, toNode, serverID); err != nil {
		return fmt.Errorf("servermove: clear leftovers of %s on the target %s before the move (the server itself was not touched): %w", serverID, toNode, err)
	}

	if err := m.deps.Hibernate(ctx, serverID); err != nil {
		return fmt.Errorf("servermove: hibernate %s: %w", serverID, err)
	}
	backupID, err := m.deps.CreateBackup(ctx, serverID)
	if err != nil {
		return fmt.Errorf("servermove: snapshot %s: %w", serverID, err)
	}
	if err := m.streamData(ctx, serverID, backupID, toNode); err != nil {
		m.cleanupTransferSnapshot(ctx, fromNode, serverID, backupID) // source untouched otherwise — see streamData
		m.cleanupTarget(ctx, serverID, toNode)
		return err
	}
	if err := m.streamBackups(ctx, serverID, toNode); err != nil {
		m.cleanupTransferSnapshot(ctx, fromNode, serverID, backupID) // source untouched otherwise — see streamBackups
		m.cleanupTarget(ctx, serverID, toNode)
		return err
	}
	// Detach any network membership STRICTLY before the flip, with nothing
	// else in between (task 14) — see Deps.DetachNetworkMember's doc comment
	// for why: after task 11 network_port lives on a (node_id, network_port)
	// unique index, so a still-attached member's port could collide with an
	// existing backend on toNode the instant SetServerNode below writes the
	// new node_id, and even absent a collision the network's proxy never
	// follows a node move anyway. Treated exactly like the other pre-flip
	// steps on failure: the transfer snapshot is cleaned up and the source is
	// left untouched.
	if err := m.deps.DetachNetworkMember(ctx, serverID, toNode); err != nil {
		m.cleanupTransferSnapshot(ctx, fromNode, serverID, backupID)
		m.cleanupTarget(ctx, serverID, toNode)
		return fmt.Errorf("servermove: detach network member %s before move to %s: %w", serverID, toNode, err)
	}
	// A caller that gave up before the flip gets a clean pre-flip refusal,
	// like any failure above: the target copy and the snapshot are taken back
	// and the server stays where it is. Starting the flip on a dead context
	// instead would have the write cancelled — mid-statement, it may still
	// commit while reporting an error, the very split between the store and
	// the routing cache that Deps.NodeOf has to refuse later (orphan-guard
	// review, I-1).
	if err := ctx.Err(); err != nil {
		m.cleanupTransferSnapshot(ctx, fromNode, serverID, backupID)
		m.cleanupTarget(ctx, serverID, toNode)
		return fmt.Errorf("servermove: %s: the caller gave up before the node flip, so the server was not moved and stays on %s: %w", serverID, fromNode, err)
	}
	// Flip: from this instant the data exists on BOTH nodes — the safe point.
	// Once started it is not abandoned: it runs detached from the caller
	// (Mover.flip), so a caller giving up mid-write can no longer turn it into
	// "reported an error, committed anyway".
	if err := m.flip(ctx, serverID, toNode); err != nil {
		// NOT provably pre-flip (whole-branch review, IMPORTANT 5 — this
		// comment used to claim "the node assignment never actually changed",
		// which is false in one real sub-case). SetServerNode's production
		// binding is registry.Cache.SetServerNode: a store write followed by a
		// verification read. When only the READ fails, node_id already IS the
		// target — the cache and the per-node spec events are brought in line
		// with it (registry.ErrNodeFlipUnverified), but this call still
		// returns an error. So the honest report is "unknown", and an
		// operator has exactly one thing to check.
		//
		// The snapshot cleanup still runs, and is correct in both sub-cases
		// because it is addressed to fromNode, where CreateBackup took the
		// snapshot. It used to be addressed by serverID, on the reasoning that
		// a landed flip would make the delete fail against the target and log
		// "leaked on source". It did not fail: routed to the target, the
		// control-node leg takes a missing file as success, so the snapshot
		// stayed on the source unlogged (orphan-guard review 2).
		//
		// The target is NOT cleared here (cleanupTarget), unlike the steps
		// above: if the flip landed, toNode is where the server now lives and
		// the copy there is its only world. If it did not, the copy stays as a
		// leftover — the next move to that node clears it first, and a create
		// under the same id moves it aside (provision.ProvisionFresh).
		m.cleanupTransferSnapshot(ctx, fromNode, serverID, backupID)
		return fmt.Errorf("servermove: reassign %s -> %s: flip state unknown — verify the server's node_id before retrying: %w", serverID, toNode, err)
	}
	// The flip landed: the server lives on toNode now, and every step below
	// completes the move rather than attempting it. They run detached from
	// the caller for the reason the flip does, under postFlipTimeout. On the
	// caller's context, a caller that gave up during the flip made each of
	// them fail at once — the server flipped onto a node with no container, a
	// stale addr and its public address still on fromNode (orphan-guard
	// review 3, M-2).
	ctx, cancelTail := context.WithTimeout(context.WithoutCancel(ctx), postFlipTimeout)
	defer cancelTail()
	addr, err := m.deps.Provision(ctx, serverID) // routes to toNode now
	if err != nil {
		return fmt.Errorf("servermove: provision %s on %s: %w", serverID, toNode, err)
	}
	if err := m.deps.SetAddr(ctx, serverID, addr); err != nil {
		return fmt.Errorf("servermove: set addr %s: %w", serverID, err)
	}
	// Repoint the public address at toNode.
	//
	// WHERE: after the flip, because the flip is what makes the record's new
	// value TRUE — the A-record encodes "which node owns this server" (a bare
	// name -> IP; the port is not in it), and before SetServerNode the honest
	// answer is still fromNode. And after Provision/SetAddr rather than
	// immediately after the flip, because this step is FATAL (see below) and
	// Move's own contract says a post-flip failure leaves the server "valid and
	// reachable on the target": a fatal step wedged between the flip and
	// Provision would break that promise, aborting with the server flipped onto
	// a node where no container was ever created. Here, everything the customer
	// needs already exists on toNode and the only steps left are cleanup.
	//
	// No traffic is served in between, in any ordering: wakes are refused for
	// the whole move (Inflight, consulted by lifecycle.admit and
	// clustersvc.AuthorizeWake), so a player joining mid-move is turned away
	// whichever node DNS sends them to. What matters is that the record is
	// correct by the time Move returns — not where inside the pipeline it is
	// written.
	//
	// WHY FATAL, unlike CreateServer's best-effort upsert: the safety net
	// CreateServer leans on does not cover this case. api.ReconcileDNS repairs
	// a missing/stale record only when it knows the node's IP; when
	// nodes.public_ip is empty it `continue`s — AFTER having already marked the
	// name live, so the orphan sweep will not remove the record either. A move
	// onto a wildcard-covered node (na-1 in production) whose repoint failed is
	// therefore wrong FOREVER, with no loop that will ever notice. Failing here
	// is also the least destructive outcome available: DeprovisionOn has not
	// run, so the source data is still on disk and the operator has both a
	// working server on toNode and an intact copy on fromNode while they fix
	// the record. The error says exactly that — it is not a data-loss
	// condition and must not be retried as a move (fromNode == toNode is
	// refused by design).
	//
	// Runs on a context DETACHED from the caller's (context.WithoutCancel plus
	// dnsRepointTimeout), the same treatment cleanupTransferSnapshot gets and
	// for a sharper reason: the whole pipeline runs on MigrateServer's request
	// ctx, so a client that gives up — or a request deadline that expires
	// during the multi-minute world copy — would otherwise abort the move HERE,
	// with the server already flipped and its public address still pointing at
	// the node about to be wiped. A half-move for a reason that has nothing to
	// do with DNS. The record must end up correct whether or not anyone is
	// still waiting for the answer.
	if err := m.repointDNS(ctx, serverID, toNode); err != nil {
		return fmt.Errorf("servermove: repoint DNS for %s at %s: the server IS moved and reachable on %s, but its public address or one of its legacy aliases was NOT updated and still resolves to %s — fix the record before players return (the source data was left in place, uncleaned, on purpose): %w", serverID, toNode, toNode, fromNode, err)
	}
	if err := m.deps.DeprovisionOn(ctx, fromNode, serverID); err != nil {
		// Disk leak on the source, not data loss: the server is already
		// valid on toNode. Surfaced so an operator can clean it up by hand.
		return fmt.Errorf("servermove: clean source %s on %s: %w", serverID, fromNode, err)
	}
	if err := m.deps.MarkMoved(ctx, serverID); err != nil {
		// Best-effort: a missed cooldown stamp risks the rebalancer picking
		// this server again too soon, not data loss. Never fails the move.
		// Logf is nil-guarded (task-6 review minor finding): panicking here
		// would be the worst possible moment — every other step already
		// succeeded, and Deps.Logf's zero value is nil like every other
		// caller-supplied func in this struct.
		if m.deps.Logf != nil {
			m.deps.Logf("servermove: mark moved %s: %v (cooldown not recorded)", serverID, err)
		}
	}
	return nil
}

// flip runs Deps.SetServerNode on a context detached from the caller's, under
// flipTimeout. Like repointDNS, the error is still returned: detaching
// changes who can interrupt the write, not who hears how it went.
func (m *Mover) flip(ctx context.Context, serverID, toNode string) error {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flipTimeout)
	defer cancel()
	return m.deps.SetServerNode(fctx, serverID, toNode)
}

// repointDNS runs Deps.RepointDNS on a context detached from the caller's,
// under dnsRepointTimeout. Unlike cleanupTransferSnapshot — the other detached
// step — this one's error is NOT swallowed: it is the whole point of the step,
// and Move turns it into a failure. Detaching changes who can interrupt the
// call, not who hears about it.
func (m *Mover) repointDNS(ctx context.Context, serverID, toNode string) error {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dnsRepointTimeout)
	defer cancel()
	return m.deps.RepointDNS(dctx, serverID, toNode)
}

// cleanupTransferSnapshot best-effort deletes the ephemeral transfer
// snapshot (CreateBackup's result) from the source node, fromNode, addressed
// by name, after a failure BEFORE the flip or of the flip itself
// (task-7-brief pitfall #3 — see Deps.DeleteBackup's doc comment for why a
// leaked snapshot is more than disk hygiene on an agent node, and why it is
// not addressed by id). Never fails the move: a nil Deps.DeleteBackup or a
// delete error is only logged (via Logf, itself nil-guarded) — the
// pipeline's real, already-decided error is what the caller needs to see,
// not a cleanup hiccup on top of it.
//
// Detaches from ctx's cancellation/deadline before calling Deps.DeleteBackup
// (task-7 review IMPORTANT finding 3): the most likely REAL trigger for a
// pre-flip failure is a caller-side deadline or cancellation partway through
// the multi-minute world/backup stream (streamData/streamBackups) — and
// MigrateServer hands Move the RPC's own request ctx, so without detaching,
// cleanup would run against a context that is ALREADY dead and fail
// immediately, every single time, in exactly the case it exists to handle.
// context.WithoutCancel keeps ctx's values (nothing this pipeline relies on)
// while dropping its Done()/Err(); the fresh cleanupTimeout budget replaces
// whatever deadline ctx had.
func (m *Mover) cleanupTransferSnapshot(ctx context.Context, fromNode, serverID, backupID string) {
	if m.deps.DeleteBackup == nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := m.deps.DeleteBackup(cctx, fromNode, serverID, backupID); err != nil {
		if m.deps.Logf != nil {
			m.deps.Logf("servermove: cleanup transfer snapshot %s/%s on %s: %v (leaked on source)", serverID, backupID, fromNode, err)
		}
	}
}

// cleanupTarget best-effort takes back what this move put on toNode — the
// imported data dir, the backup archives streamed so far — after a failure
// between the first byte copied and the flip (Deps.ClearTarget). Only there:
// before streamData nothing was copied, and from the flip on toNode may be
// where the server lives. Detached from ctx like cleanupTransferSnapshot, for
// the same reason (the realistic trigger is a caller that gave up mid-copy),
// and never fails the move: a failure is logged with the node and left for
// the next move to that node, which clears it first, or for a create under
// the same id, which moves it aside.
func (m *Mover) cleanupTarget(ctx context.Context, serverID, toNode string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := m.deps.ClearTarget(cctx, toNode, serverID); err != nil {
		if m.deps.Logf != nil {
			m.deps.Logf("servermove: cleanup of %s's copy on the target %s after a failed move: %v (left on %s)", serverID, toNode, err, toNode)
		}
	}
}

// pipeDownloadInto streams download into importFn through an io.Pipe. This
// mirrors cmd/controlplane's streamTransfer (fleettransfer.go) shape exactly
// (goroutine downloads into the pipe writer, the caller's goroutine drains
// the pipe reader into importFn, both sides are unblocked on either error) —
// generalized here so streamData and streamBackups share ONE pipe
// implementation instead of two hand-rolled copies of the same goroutine
// dance.
//
// importFn is documented to drain r to EOF (or return an error), but that is
// a contract on the CALLER, not something Go enforces — a violating importFn
// (returns nil having read only a prefix) must not be able to wedge this
// function forever (task-6 review IMPORTANT finding 5). pr is therefore
// ALWAYS closed right after importFn returns, unconditionally, BEFORE
// waiting on dlErrCh: closing the reader unblocks a download goroutine that
// may still be mid-Write with no reader left. Closing it after the download
// side already finished on its own (the normal, contract-respecting case) is
// a safe no-op. Deferring this close to pipeDownloadInto's own return would
// NOT work — the function cannot reach its return statement until the
// blocking <-dlErrCh below completes, so the close must happen inline here,
// before that receive.
func pipeDownloadInto(
	ctx context.Context,
	download func(ctx context.Context, w io.Writer) error,
	importFn func(ctx context.Context, r io.Reader) error,
) error {
	pr, pw := io.Pipe()
	dlErrCh := make(chan error, 1)
	go func() {
		derr := download(ctx, pw)
		_ = pw.CloseWithError(derr) // nil -> clean EOF; err -> import sees it
		dlErrCh <- derr
	}()
	importErr := importFn(ctx, pr)
	// Always close pr here, right after importFn returns and BEFORE the
	// blocking receive below — see the doc comment above.
	_ = pr.CloseWithError(importErr)
	dlErr := <-dlErrCh // always wait for the goroutine to finish
	// dlErr takes priority over importErr. When download() genuinely fails,
	// closing pw with that error makes importFn's own Read return the SAME
	// error (e.g. io.Copy propagating a Read error as its own return value),
	// so importErr is often non-nil too — checking it first would blame
	// import for a failure that originated entirely on the download side
	// (task-6 review minor finding).
	if dlErr != nil {
		return fmt.Errorf("download: %w", dlErr)
	}
	if importErr != nil {
		return fmt.Errorf("import: %w", importErr)
	}
	return nil
}

// BackupRef is one of a server's backups as a move copies it: its id, its
// kind (backup.Kind*) and when it was taken.
type BackupRef struct {
	ID        string
	Kind      string
	CreatedAt time.Time
}

// streamOrder is the order a move copies a server's backups in. Each archive
// lands on the target with the time of its import as its mtime, and the
// offsite mirror takes each server's newest archive by mtime (ADR-0102 §6):
// copied newest-first, as the central list comes, the OLDEST backup was the
// last one written and became the server's copy in R2 (R-N4 B6). So the
// snapshots taken before operations go first — on the target they are never
// the newest, as on the source they carry backup.SnapshotMtime — and then the
// rest from oldest to newest, so the newest backup is the newest file.
func streamOrder(refs []BackupRef) []BackupRef {
	out := append([]BackupRef(nil), refs...)
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := out[i].Kind == backup.KindPreop, out[j].Kind == backup.KindPreop
		if pi != pj {
			return pi
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// streamData moves the live world: it re-downloads the transfer snapshot
// (backupID, already created by the caller) and extracts it as the new
// /data dir on toNode. The source is never touched by this step — a failure
// here (download or import) leaves fromNode exactly as it was.
//
// Uses DownloadSnapshot, NOT DownloadBackup — see both fields' doc comments.
// This is the transfer-snapshot leg (no store row, store-free read);
// streamBackups below is the customer-archive leg (central row, store-backed
// read). They looked interchangeable for one release and were not.
func (m *Mover) streamData(ctx context.Context, serverID, backupID, toNode string) error {
	err := pipeDownloadInto(ctx,
		func(ctx context.Context, w io.Writer) error {
			return m.deps.DownloadSnapshot(ctx, serverID, backupID, w)
		},
		func(ctx context.Context, r io.Reader) error {
			return m.deps.ImportData(ctx, toNode, serverID, r)
		},
	)
	if err != nil {
		return fmt.Errorf("servermove: stream data %s -> %s: %w", serverID, toNode, err)
	}
	return nil
}

// streamBackups copies every customer-visible backup for serverID onto
// toNode, preserving restore history across the move. Uses DownloadBackup —
// the store-backed read — because every id here comes from the central
// backups table and therefore HAS a row; this is the leg streamData is NOT.
// Run on EVERY move
// (not just once) so a backup's on-disk copy always exists on whichever node
// currently owns the server — see move.go's doc comment on why this makes
// the central backups.path column never need an update: resolution on the
// new node always finds a copy this step just placed at the canonical
// convention path, regardless of what (possibly now-stale) path the central
// row carries from an earlier node.
func (m *Mover) streamBackups(ctx context.Context, serverID, toNode string) error {
	refs, err := m.deps.ListBackups(ctx, serverID)
	if err != nil {
		return fmt.Errorf("servermove: list backups %s: %w", serverID, err)
	}
	for _, ref := range streamOrder(refs) {
		backupID := ref.ID
		err := pipeDownloadInto(ctx,
			func(ctx context.Context, w io.Writer) error {
				return m.deps.DownloadBackup(ctx, serverID, backupID, w)
			},
			func(ctx context.Context, r io.Reader) error {
				return m.deps.ImportBackup(ctx, toNode, serverID, backupID, r)
			},
		)
		if err != nil {
			return fmt.Errorf("servermove: stream backup %s/%s -> %s: %w", serverID, backupID, toNode, err)
		}
	}
	return nil
}
