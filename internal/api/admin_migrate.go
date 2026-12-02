package api

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// Mover relocates a server between nodes. In production this is
// *servermove.Mover (internal/servermove) — this narrow port keeps
// internal/api from depending on that package directly, the same seam
// RouterPort already gives backups.go.
type Mover interface {
	Move(ctx context.Context, serverID, fromNode, toNode string) error
}

// SetMover wires the node-move pipeline (node-rebalance, task 7). Call once
// from main.go after construction (mirrors SetAdminOpsStore); leaving it
// unset (the nil zero value) makes MigrateServer fail Internal instead of
// moving anything.
func (s *Service) SetMover(m Mover) { s.mover = m }

// MoveWatcher reports whether a node move is currently in flight for a server.
// Satisfied by *servermove.Inflight. Wired via SetMoveWatcher; nil means
// "nothing is ever moving", which is the correct answer for a control-plane
// with no mover wired.
type MoveWatcher interface {
	Moving(serverID string) bool
}

// SetMoveWatcher wires the in-flight move registry. Call once from main.go
// after construction, with the SAME *servermove.Inflight passed to
// servermove.New — a second instance would report a different truth.
func (s *Service) SetMoveWatcher(w MoveWatcher) { s.moves = w }

// StaleCapacityShape reports whether a node's capacity snapshot is missing
// the paid/free core split that landed on the wire on 2026-07-24: both
// components zero while the node reports real combined usage. A genuinely
// idle node reports all three as zero and is NOT stale — it is empty, and
// must still accept work.
//
// A precondition, not a curiosity: an operator running the live migration
// smoke against a node on an older build gets the coarse budget instead of
// the split one. Recorded in docs/ops/fleet.md, where the smoke runner sees it.
//
// Exported because the node-rebalance loop needs the SAME test
// (cmd/controlplane/rebalance.go's rebalanceSnapshotUsable): its demand model
// has a free-pool axis that this shape turns into a phantom breach, and it
// draws a different conclusion from the same fact — skip the node entirely
// rather than fall back to the coarse budget as migrateCapacityGate does.
// One predicate, two policies; a second copy of the shape test is how the two
// readings would drift apart.
func StaleCapacityShape(snap lifecycle.CapacitySnapshot) bool {
	return snap.PaidCoresUsed == 0 && snap.FreeCoresUsed == 0 && snap.CoresUsed > 0
}

// migrateCapacityGate reports whether targetNode has room for srv once it
// wakes there (task-7 review IMPORTANT finding 4). MigrateServer only
// reaches this after confirming srv is hibernated, so srv holds NO
// reservation on ANY node right now — this is not "does it fit during the
// move" (asleep, it occupies nothing), it is "will the FIRST wake after
// landing succeed", the same question lifecycle.controller.admit answers
// for every real wake. This is the same anti-oversell invariant every other
// id-operation upholds; an admin action must not be able to strand a server
// on a node it can never restart on.
//
// RAM is one shared pool across every plan. Cores are two disjoint budgets,
// mirroring admit()'s own split exactly — paid (Cores-Headroom-FreePoolCores)
// and free (FreePoolCores alone) — NOT the coarser combined
// CoresUsable-CoresUsed check resizeAdmission uses (that shortcut is safe
// there only because resizeStateGate already refuses every free-plan server
// before resizeAdmission is reached; MigrateServer has no such exclusion, so
// it computes the split itself) — EXCEPT against a node whose snapshot has no
// split to read, see StaleCapacityShape.
func (s *Service) migrateCapacityGate(srv store.Server, targetNode string) error {
	snap, ok := s.router.CapacityForNode(targetNode)
	if !ok {
		return status.Errorf(codes.FailedPrecondition, "node %q capacity unavailable — try again", targetNode)
	}
	return s.capacityGateFits(srv, targetNode, snap)
}

// capacityGateFits is migrateCapacityGate's math with the snapshot already in
// hand. Split out (final fix wave, CRITICAL 1a) for exactly one caller —
// ownNodeRefusesWake (ownermove.go) — which has to tell "this node measurably
// has no room" apart from "this node could not be read at all", two facts
// migrateCapacityGate deliberately collapses into one non-nil error because
// its own callers are choosing a TARGET, where both answers mean the same
// thing: don't move there.
//
// The split is a refactor, not a second derivation: migrateCapacityGate above
// is the only other caller and it delegates here, so the paid/free core budget
// is still written once.
func (s *Service) capacityGateFits(srv store.Server, targetNode string, snap lifecycle.CapacitySnapshot) error {
	freeRAM := snap.RAMUsableMB - snap.RAMUsedMB
	if srv.RamMB > freeRAM {
		return status.Errorf(codes.FailedPrecondition,
			"target node %s does not have enough free RAM to wake this server: %d MB free (need %d MB)",
			targetNode, freeRAM, srv.RamMB)
	}
	newCPU := s.cpuTiers.CPUsForRAM(srv.RamMB, snap.CpusPerServer)
	var freeCPU float64
	switch {
	case StaleCapacityShape(snap):
		// The node is on a build older than the 2026-07-24 paid/free wire
		// split: PaidCoresUsed/FreeCoresUsed arrive as proto3 zeros
		// (cluster.remoteNode reads them verbatim off the wire) while
		// CoresUsed still reports real load. Taken at face value the paid
		// budget would compute as the ENTIRE pool and this gate would pass on
		// a saturated node — degrading to fully permissive exactly against
		// the node it understands least. Fall back to the coarse combined
		// check, the same shortcut resizeAdmission uses.
		freeCPU = snap.CoresUsable - snap.CoresUsed
		log.Printf("migrateCapacityGate: node %q reports no paid/free core split (cores_used=%.1f) — falling back to the coarse budget; the node is on a pre-2026-07-24 build", targetNode, snap.CoresUsed)
	case srv.Plan == "free":
		freeCPU = snap.FreePoolCores - snap.FreeCoresUsed
	default:
		freeCPU = (snap.CoresUsable - snap.FreePoolCores) - snap.PaidCoresUsed
	}
	if newCPU > freeCPU+1e-9 {
		return status.Errorf(codes.FailedPrecondition,
			"target node %s does not have enough free CPU budget to wake this server: %.1f cores free (need %.1f cores)",
			targetNode, freeCPU, newCPU)
	}
	return nil
}

// moveFlipLanded reports whether a FAILED move got as far as reassigning the
// server's node. The node flip is the pipeline's own safe point
// (servermove.Move): before it the source is untouched and the server is
// exactly where it was; after it the server lives on the target, and the steps
// that can still fail — repointing the public DNS record, cleaning the source,
// stamping the cooldown — leave the customer with a working server at a
// possibly wrong address.
//
// Answered from DATA (the server's current node_id) rather than by matching
// substrings in the pipeline's error text: that error is a wrapped chain
// written for humans, and classifying a customer-visible claim by grepping it
// would break the first time a message is reworded. Reading node_id also
// settles the one genuinely ambiguous case servermove reports as "flip state
// unknown" (a store write whose verification read failed) — whatever node_id
// says now IS the answer.
//
// The read runs on a context detached from the caller's, with its own bound:
// a move often fails BECAUSE that context was cancelled — MigrateServer and
// the reactive rescue run on the request's, and a panel fetch that timed out
// mid-copy did exactly that to maple on 2026-09-20 — and a read on the
// same dead context fails too.
//
// A read that fails anyway is flipUnknown, its own outcome. It used to count
// as landed, on the reasoning that "we could not check" must not resolve to
// the stronger claim — but "landed" is a claim too: it logged "flip LANDED …
// the server is on <target>" and told the owner the server moved, while a
// pre-flip failure had just had the move clear the target (servermove's
// cleanupTarget), leaving an operator to look for the server where it is not
// and to "clean the source" that holds its only copy (orphan-guard review,
// M-7). Unknown claims neither side: callers log it as unknown and record
// auditActionMoveUnknown.
//
// node_id is not the whole answer either. Every id-routed call — a wake, the
// next move's steps — goes where the in-memory routing entry
// (Cache.ResolveByID) says, and a flip whose write reported an error can
// commit after the registry's re-read, leaving the routing on one node and
// the row on the other (orphan-guard review, I-1). So landed needs BOTH to
// name toNode, not landed needs both to name fromNode, and anything else —
// either unreadable, the two disagreeing, a node that is neither — is
// flipUnknown: the server may be running where the routing sends it while
// the database says otherwise, and neither "it moved" nor "it stayed" is
// known to be true.
func (s *Service) moveFlipLanded(ctx context.Context, serverID, fromNode, toNode string) moveFlip {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), moveFlipReadTimeout)
	defer cancel()
	row, ok := s.cache.GetServer(rctx, serverID)
	if !ok {
		return flipUnknown
	}
	routed, ok := s.cache.ResolveByID(serverID)
	if !ok {
		return flipUnknown
	}
	switch {
	case row.NodeID == toNode && routed.NodeID == toNode:
		return flipLanded
	case row.NodeID == fromNode && routed.NodeID == fromNode:
		return flipNotLanded
	default:
		return flipUnknown
	}
}

// moveFlip is what a FAILED move did to the server's node assignment, as
// moveFlipLanded reads it.
type moveFlip int

const (
	// flipNotLanded: node_id and the routing entry both name the source. The
	// flip never landed; the source is untouched and the server wakes where it
	// always did.
	flipNotLanded moveFlip = iota
	// flipLanded: both name the target — the server lives there now.
	flipLanded
	// flipUnknown: either could not be read, or they name different nodes (or
	// a node that is neither side).
	flipUnknown
)

// moveFlipReadTimeout bounds moveFlipLanded's detached read.
const moveFlipReadTimeout = 10 * time.Second

// MigrateServer relocates a hibernated server onto a different, active node,
// possibly in a different region (admin-only node-rebalance primitive, task
// 7; the same-region restriction was removed by ADR-0079 — the owner-facing
// ChangeServerRegion does cross-region moves deliberately, and an operator
// must be able to do by hand exactly what the owner does by button). There is
// no ownership check here (task-7-brief resolution #2): this acts on a
// server regardless of which account owns it, the same way every other
// AdminXxx RPC in this file does.
//
// Gates, in order: caller must be admin; server must exist; server must be
// hibernated (a running server means live migration, which is out of
// scope — moving its data out from under an active container would corrupt
// or lose the world); the server must carry none of the hard move blockers
// (moveBlockerRefusal); target_node must exist and be active; target !=
// current node; target_node must be able to actually build this server's spec
// (nodeCanHost — today this only covers the CurseForge rail, gated per node on
// CF_API_KEY; ADR-0079 found this is the real question the old region-equality
// check was standing in for, since Provision runs AFTER the node flip and a
// refusal there is too late); target_node must have a public_ip when the
// server carries legacy hostname aliases, because the DNS step that would
// otherwise strand them runs AFTER the node flip (moveTargetEligible);
// target_node must have room for the server to wake there
// (migrateCapacityGate). A failure in the move pipeline itself is surfaced as
// Internal with the underlying text — never silently swallowed or reported as
// success.
//
// Every refusal or failure reached AFTER the server is loaded is recorded in
// the per-server audit log (task-7 review "мелочи"), not just success: an
// operator debugging a failed live smoke checks that log first, and a
// migration attempt on someone else's server that left no trace there on
// failure would be the opposite of the honesty this codebase enforces
// everywhere else.
func (s *Service) MigrateServer(ctx context.Context, r *pb.MigrateServerRequest) (*emptypb.Empty, error) {
	if err := s.requireAdmin(ctx); err != nil {
		return nil, err
	}
	srv, ok := s.cache.GetServer(ctx, r.ServerId)
	if !ok {
		return nil, status.Error(codes.NotFound, "server not found")
	}
	// refuse records an audit trail entry for every outcome reached from
	// here on (see the doc comment above) and returns the given status error.
	refuse := func(detail string, err error) (*emptypb.Empty, error) {
		s.recordAuditFor(ctx, r.ServerId, srv.AccountID, auditActionMigrateRefused, detail)
		return nil, err
	}
	if srv.State != "hibernated" {
		return refuse("server not hibernated (state="+srv.State+")",
			status.Error(codes.FailedPrecondition, "server must be hibernated before it can be migrated (live migration is out of scope)"))
	}
	// Hard exclusions — the same list the rebalance loop enforces
	// (rebalance.Blockers, ADR-0059) and the same derivation
	// (api.MoveBlockers), not a second copy. An operator is in the loop here,
	// but the live production smoke runs through exactly this RPC, and a
	// refusal an operator can read beats a move that quietly breaks a
	// customer's Velocity network.
	if err := s.moveBlockerRefusal(ctx, srv); err != nil {
		return refuse("move blocked: "+err.Error(), err)
	}
	s.nodeMu.RLock()
	target, targetKnown := s.nodeByID[r.TargetNode]
	s.nodeMu.RUnlock()
	if !targetKnown {
		return refuse(fmt.Sprintf("unknown target node %q", r.TargetNode),
			status.Errorf(codes.NotFound, "node %q not found", r.TargetNode))
	}
	if target.State != "active" {
		return refuse(fmt.Sprintf("target node %q not active (state=%s)", r.TargetNode, target.State),
			status.Errorf(codes.FailedPrecondition, "node %q is not active", r.TargetNode))
	}
	if r.TargetNode == srv.NodeID {
		// Caller input error, not an internal pipeline failure (resolution #4:
		// map errors honestly) — catch it here with a clear message instead of
		// letting it fall through to the mover, which refuses a self-move too
		// (servermove.Move) but would surface it as a generic Internal
		// "migration failed" with no obvious cause.
		//
		// BEFORE the capability pre-flight below (whole-branch review, MINOR
		// 5): a self-target that also happens to fail nodeCanHost — a
		// CurseForge server already living on a keyless node, which is
		// precisely the fleet state ADR-0079 was written about — would
		// otherwise be answered "the target machine cannot install CurseForge
		// content" when the real, actionable problem is that the operator
		// named the node the server is already on.
		return refuse("target node is the server's current node",
			status.Error(codes.InvalidArgument, "target node is the same as the server's current node"))
	}
	// Region equality is NOT a gate any more (ADR-0079): the owner-facing
	// ChangeServerRegion does this deliberately, and an operator must be able
	// to do the same thing by hand. What replaces it is the check the region
	// boundary was standing in for — whether the target can actually build
	// this server's container. Provision runs AFTER the node flip, so the only
	// safe place to answer that is here.
	if err := s.nodeCanHost(ctx, srv, target); err != nil {
		return refuse("target cannot host this server's spec: "+err.Error(), err)
	}
	// A node with no public_ip cannot carry srv's legacy hostname aliases:
	// newMoveDNSRepointer fails the move for exactly that combination, and
	// that step runs AFTER the node flip — so without this pre-flight the
	// operator gets an *_incomplete (uncleaned source, an owner-visible audit
	// row saying the address may be stale, node_moved_at unstamped) instead of
	// a refusal they can act on. Same predicate the owner path uses to decline
	// to OFFER such a node (moveTargetEligible), not a second copy, and the
	// message names the aliases so the operator knows what would have been
	// stranded (final fix wave, IMPORTANT 2).
	if !s.moveTargetEligible(srv)(target) {
		return refuse(fmt.Sprintf("target node %q has no public_ip and this server has legacy aliases (%s)", r.TargetNode, strings.Join(srv.HostnameAliases, ", ")),
			status.Errorf(codes.FailedPrecondition,
				"node %q has no public_ip, so this server's legacy aliases (%s) would keep resolving to the node it left — repoint them or pick a node with a public IP",
				r.TargetNode, strings.Join(srv.HostnameAliases, ", ")))
	}
	if err := s.migrateCapacityGate(srv, r.TargetNode); err != nil {
		return refuse(err.Error(), err)
	}
	if s.mover == nil {
		log.Printf("MigrateServer: mover not configured")
		return refuse("mover not configured", status.Error(codes.Internal, "node migration is not configured"))
	}
	fromNode := srv.NodeID
	if err := s.mover.Move(ctx, r.ServerId, fromNode, r.TargetNode); err != nil {
		log.Printf("MigrateServer: %q %s -> %s: %v", r.ServerId, fromNode, r.TargetNode, err)
		// Three different outcomes, three different actions — see
		// moveFlipLanded and ownerAuditDetails. The RPC answer is Internal
		// either way (the operator asked for a completed move and did not get
		// one), but what the SERVER OWNER is told must match what actually
		// happened to their server.
		action := auditActionMigrateFailed
		switch s.moveFlipLanded(ctx, r.ServerId, fromNode, r.TargetNode) {
		case flipLanded:
			action = auditActionMigrateIncomplete
			log.Printf("MigrateServer: %q flip LANDED but the move did not finish — the server is on %s, the source on %s was not cleaned, and its public address may be stale", r.ServerId, r.TargetNode, fromNode)
		case flipUnknown:
			action = auditActionMoveUnknown
			log.Printf("MigrateServer: %q: its node could not be confirmed after the failed move (unreadable, or routing and node_id disagree) — whether the flip to %s landed is UNKNOWN; check node_id and where its data is before touching %s or %s", r.ServerId, r.TargetNode, fromNode, r.TargetNode)
		}
		// The row goes in on a detached context: the request's may be the
		// very reason the move failed, and the outcome it records happened
		// either way — without this the store rejects the insert and the
		// failure leaves no row at all.
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
		defer cancel()
		s.recordAuditFor(actx, r.ServerId, srv.AccountID, action, fmt.Sprintf("%s -> %s: %v", fromNode, r.TargetNode, err))
		return nil, status.Errorf(codes.Internal, "migration failed: %v", err)
	}
	// Detached too: a move whose flip landed runs to the end even when the
	// request gave up during it (servermove.Move), so it can succeed into a
	// dead context, and the store rejects an insert on one (orphan-guard
	// review 4, M-1).
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
	defer cancel()
	s.recordAuditFor(actx, r.ServerId, srv.AccountID, auditActionMigrate, fmt.Sprintf("%s -> %s", fromNode, r.TargetNode))
	return &emptypb.Empty{}, nil
}
