package api

import (
	"context"
	"fmt"
	"log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// ownerMoveCooldown is the minimum time since a server's last node move before
// its owner may trigger another rescue move.
//
// Deliberately NOT rebalance.Limits.ServerCooldown (production default 168h).
// That week-long hysteresis exists so the automatic loop cannot thrash the
// fleet's placement; it is a property of an optimiser, not a ration on a
// customer's escape from a node that filled up. A customer moved to a node
// that itself fills up an hour later has a real problem, and telling them to
// wait six more days would be the loop's constraint answering someone else's
// question. One hour is long enough that the control cannot be spammed —
// each press costs a full data copy — and short enough that bad luck is not a
// week-long outage.
const ownerMoveCooldown = time.Hour

// moveSizeTTL is how long a live data-dir measurement is reused before it is
// taken again. Sized against what actually reads it: the panel re-renders the
// server detail page every 4 s (web/components/LivePoller.tsx) and the number
// it displays is the size of a world that is HIBERNATED and therefore not
// changing at all. One minute keeps the displayed figure honest to the
// minute while turning fifteen remote directory walks per minute into one.
const moveSizeTTL = time.Minute

// moveSizeEntry is one memoised measurement: the value the panel would show
// and the moment it was taken.
type moveSizeEntry struct {
	mb int32
	at time.Time
}

// moveSizeCacheMax bounds moveSizeCache. Entries are keyed by server id and
// only ever created for servers that are moving or being offered a move — a
// handful at a time — but nothing else would ever remove one, so a purge of
// expired entries runs when the map grows past this.
const moveSizeCacheMax = 512

// enrichMoveOffer fills the three node-move fields (ADR-0073) on out.
//
// Called from GetServer ONLY, never from toPB. That is the whole of the final
// fix wave's IMPORTANT 3: toPB backs ListServers and AdminListServers over the
// entire fleet as well as GetServer, and ownerMoveTarget below reaches
// router.CapacityForNode — a live cluster GetCapacity RPC for a remote node,
// once per candidate — for every HIBERNATED server it is asked about. With
// scale-to-zero most of the fleet is hibernated, so an admin dashboard load
// was dozens of serial remote round-trips, and a customer's own dashboard
// (polled every 8 s) paid it for each of their servers.
//
// The fields' MEANING is unchanged where they are populated, and so is the
// wire contract: they are proto3 scalars, so a list response simply carries
// their zero values — moving=false, can_move_to_node_with_room=false,
// move_size_mb=0 — which is exactly what every list consumer already did with
// them (nothing in web/ reads them off a list; the panel's only reader is the
// server detail page, which calls GetServer).
func (s *Service) enrichMoveOffer(ctx context.Context, out *pb.Server, srv store.Server) {
	// moving/canMove are both live, never-stored answers (see the moving /
	// can_move_to_node_with_room doc comments in the proto): a node move that
	// finishes, or a node that frees up, retracts its state the very next
	// render with no cache to invalidate.
	//
	// renaming is filled FIRST and moving excludes it (M5, Task 17):
	// RenameLatch is the SAME shared Inflight a move uses (main.go), so a
	// held or in-flight rename would otherwise ALSO read Moving=true and the
	// panel would render "Moving your server to another machine…" for a
	// rename. The two must never both be true.
	out.Renaming = s.renaming(srv.ID)
	out.Moving = s.moves != nil && s.moves.Moving(srv.ID) && !out.Renaming
	out.CanMoveToNodeWithRoom = s.ownerMoveTarget(ctx, srv) != ""
	// Measured only on the two rare states that display it.
	if out.Moving || out.CanMoveToNodeWithRoom {
		out.MoveSizeMb = s.moveSizeMB(ctx, srv.ID)
	}
}

// moveSizeMB returns the live-measured data-dir size the move copy: text
// displays, memoised for moveSizeTTL.
//
// DirSizeMB is the same live walk the reactive rescue uses — deliberately NOT
// servers.disk_usage_mb, which a periodic sweep writes and which is stale by
// construction (the field the 2026-07-26 cluster-aware-disk-usage-fix incident
// caught lying, spec §11). An error or a missing directory yields 0, which the
// panel renders as no number at all, never as "0 MB".
//
// A failed measurement is cached too. That is deliberate: the alternative is
// re-walking a node that just failed to answer, every 4 s, for as long as the
// page stays open — and the honest display for both cases is identical (no
// number), so the customer sees nothing different either way.
func (s *Service) moveSizeMB(ctx context.Context, serverID string) int32 {
	s.moveSizeMu.Lock()
	e, ok := s.moveSizeCache[serverID]
	s.moveSizeMu.Unlock()
	if ok && time.Since(e.at) < moveSizeTTL {
		return e.mb
	}
	var mb int32
	if v, exists, err := s.router.DirSizeMB(ctx, serverID); err == nil && exists {
		mb = int32(v)
	}
	now := time.Now()
	s.moveSizeMu.Lock()
	if s.moveSizeCache == nil {
		s.moveSizeCache = map[string]moveSizeEntry{}
	}
	if len(s.moveSizeCache) >= moveSizeCacheMax {
		for id, old := range s.moveSizeCache {
			if now.Sub(old.at) >= moveSizeTTL {
				delete(s.moveSizeCache, id)
			}
		}
	}
	s.moveSizeCache[serverID] = moveSizeEntry{mb: mb, at: now}
	s.moveSizeMu.Unlock()
	return mb
}

// ownNodeRefusesWake answers the source half of the rescue gate: does srv's
// OWN node measurably refuse to admit it, and — separately — could that node
// be read at all.
//
// The separation is the whole of the final fix wave's CRITICAL 1a.
// migrateCapacityGate returns a non-nil error for TWO different facts: the
// node has no room, and router.CapacityForNode reported !ok — the node is
// absent from the router, the heartbeat liveness reports it down, or its read
// failed or timed out (cluster.CapacityTimeout). For
// migrateCapacityGate's own callers that conflation is harmless — they are
// picking a TARGET, and both answers mean "don't move there". Read about the
// SOURCE node it is a false claim: the customer was shown "This machine is
// full. Your region has room on another one" during a node outage, beside a
// Start button the panel had left enabled (GetServerCapacity fails in the
// same render, and unknown capacity correctly falls open to "not full"), and
// offered a multi-gigabyte copy whose first pipeline step — hibernating the
// unreachable source — cannot succeed.
//
// internal/api/capacity.go's GetServerCapacity already refuses this exact
// conflation, for the same reason and in the same words: an honest unknown,
// never a zero snapshot. This is that rule applied one gate over.
func (s *Service) ownNodeRefusesWake(srv store.Server) (refuses, known bool) {
	snap, ok := s.router.CapacityForNode(srv.NodeID)
	if !ok {
		return false, false
	}
	// An ALL-ZERO snapshot is read the same way. A real node ALWAYS reports
	// non-zero usable capacity (Cap.Cores minus headroom, and Cap.RAMMB; a
	// node configured with neither could admit nothing at all and would never
	// be carrying this server), so both usable figures at zero is not an
	// answer anyone measured.
	//
	// It used to be the DOMINANT shape of "an agent box that has not
	// reconnected" (re-review, BLOCKING 4): nodereg keeps a down node wired,
	// and remoteNode.CapacitySnapshot swallowed a failed GetCapacity into the
	// zero value, so the router answered ok=true with zeros, capacityGateFits
	// read "0 MB free", and the customer was told their machine is full and
	// offered a move whose first step — hibernating the unreachable source —
	// cannot succeed. The router now reports that read as !ok above; this
	// branch stays as the guard for a reading of that shape that still
	// arrives with ok=true.
	if snap.CoresUsable == 0 && snap.RAMUsableMB == 0 {
		return false, false
	}
	return s.capacityGateFits(srv, srv.NodeID, snap) != nil, true
}

// ownerMoveTarget reports the node a customer-triggered rescue move would use,
// or "" when no such move is available. This is the BOOLEAN gate toPB uses to
// decide whether to render the control at all (can_move_to_node_with_room) —
// the panel's only question is yes/no, so it does not need to know WHICH of
// the several reasons produced "".
//
// MoveServerToNodeWithRoom (the RPC a press, or a public API-key caller,
// actually reaches) needs those reasons told apart, with the specific codes
// and texts spec §5 requires — see ownerMoveResolve below (fix round 1,
// IMPORTANT 2), which walks the SAME gates in the SAME order. That is this
// function's DETAILED TWIN, not a second derivation of the underlying facts:
// migrateCapacityGate, moveBlockerRefusal, pickMigrationTarget and
// moveTargetEligible are each read by both functions from the one place they
// are defined. Only the sequencing that turns their answers into "yes/no"
// (here) vs. "yes/why not, specifically" (there) is duplicated.
//
// It is deliberately stateless — there is no "was refused N minutes ago" record
// anywhere. Both halves are measured live, so a node that frees up while the
// customer reads the screen retracts the offer by itself, and no stale refusal
// can ever produce a move nobody needs.
//
// Order matters for cost: the cheap in-memory checks run before
// moveBlockerRefusal, which reaches the database.
func (s *Service) ownerMoveTarget(ctx context.Context, srv store.Server) string {
	// A move already running for this server must retract the offer first —
	// otherwise the button (and a second press reaching the RPC) both read
	// the pre-move DB snapshot, which stays "hibernated" on a still-full
	// source node for the WHOLE duration of the copy (fix round 1,
	// IMPORTANT 1). s.moves is nil-safe: nil means "nothing is ever moving".
	if s.moves != nil && s.moves.Moving(srv.ID) {
		return ""
	}
	// A running server means live migration, which is out of scope everywhere
	// in this codebase (MigrateServer refuses it too).
	if srv.State != "hibernated" {
		return ""
	}
	// The half that makes this a rescue rather than a machine picker: the
	// server's OWN node must be the thing refusing it — MEASURABLY so. See
	// ownNodeRefusesWake for why this is not migrateCapacityGate: an
	// unreadable node is not a full node, and must never produce an offer
	// whose copy: text claims one.
	refuses, known := s.ownNodeRefusesWake(srv)
	if !known || !refuses {
		return ""
	}
	if srv.NodeMovedAt != nil && time.Since(*srv.NodeMovedAt) < ownerMoveCooldown {
		return ""
	}
	if s.mover == nil {
		return ""
	}
	// Hard exclusions — the same list and the same derivation MigrateServer and
	// the rebalance loop use (MoveBlockers). Fails closed on a lookup error.
	if err := s.moveBlockerRefusal(ctx, srv); err != nil {
		log.Printf("ownerMoveTarget %q: %v", srv.ID, err)
		return ""
	}
	return s.pickMigrationTarget(srv, s.moveTargetEligible(srv))
}

// moveTargetEligible returns the target-node predicate pickMigrationTarget
// needs for srv: a node with no public_ip cannot carry srv's legacy hostname
// aliases. newMoveDNSRepointer fails the move for exactly that combination,
// and because the DNS step runs AFTER the node flip, that failure is an
// *_incomplete — a customer left on a working server at a possibly wrong
// address. Declining to OFFER such a node is the cheap half of that trade:
// they see no button (or no target from ownerMoveResolve) instead of a
// broken address.
//
// Factored out of ownerMoveTarget (fix round 1) so it and ownerMoveResolve
// share the one predicate instead of two copies that can drift apart. The
// final fix wave (IMPORTANT 2) added the two paths that were still passing
// nil: pickReactiveMigrationTarget and MigrateServer's pre-flight refusals.
//
// STALENESS, and why it is accepted here. n.PublicIP is read from
// s.nodeByID, the in-memory registry snapshot, while the DNS step that
// actually depends on it reads nodes.public_ip live from Postgres and argues
// (nodeIPLookup, cmd/controlplane/movedns.go) for exactly that difference.
// SetNodeRegistry is called at startup, from nodereg's Add/Remove/UpdateState,
// and by the node-down ticker only when a node's STATE changed — so a
// public_ip edited in place would not be picked up until one of those fires.
// Reading the store here instead is the wrong trade: this predicate runs
// inside ownerMoveTarget, which GetServer calls on a page the panel re-renders
// every 4 s, and that is a database round-trip per candidate node per poll —
// the same cost class the final fix wave's IMPORTANT 3 just removed from this
// path. The residual risk is bounded on both sides: a stale-EMPTY read only
// declines to offer a node (conservative, and it self-corrects on the next
// registry refresh), while a stale-NON-EMPTY read falls through to the DNS
// step, which reads the column live and fails the move loudly rather than
// stranding an address silently. A node's public IP changing at all is a
// re-onboarding event, not routine traffic.
func (s *Service) moveTargetEligible(srv store.Server) func(store.Node) bool {
	return func(n store.Node) bool {
		if len(srv.HostnameAliases) == 0 {
			return true
		}
		return n.PublicIP != ""
	}
}

// ownerMoveResolve is MoveServerToNodeWithRoom's detailed twin of
// ownerMoveTarget (fix round 1, IMPORTANT 1 + IMPORTANT 2). This RPC sits on
// the public API-key surface (scopes.go: ScopeServersWrite) where the
// returned code and message are a caller's ONLY feedback — a single sentence
// standing in for six different reasons is a fabricated explanation the
// moment it names a cause that is not the real one, which hard rule 5
// forbids. Spec §5 pins the codes and texts back to the ones that already
// exist elsewhere in this file: FailedPrecondition for an in-flight move, a
// hard blocker, or the cooldown; ResourceExhausted for the genuine "no
// target right now" race — the button should not have existed by the time
// the click landed; Internal for an operator misconfiguration (no Mover
// wired) that the customer waiting cannot fix by trying again.
//
// Walks the exact gates ownerMoveTarget walks, in the same order, reading
// the same underlying derivations — see that function's doc comment for why
// this is a duplicated SEQUENCE, not a duplicated set of FACTS.
func (s *Service) ownerMoveResolve(ctx context.Context, srv store.Server) (string, error) {
	if s.moves != nil && s.moves.Moving(srv.ID) {
		// Without this check, a second press (a second tab, a slow first
		// render, or a direct API call) sails past every gate below — the DB
		// row still reads hibernated on a still-full node for the whole
		// copy — reaches the mover's own concurrency latch, gets refused
		// THERE, and runOwnerMove would record that as
		// auditActionOwnerMoveFailed: a lie on the owner's timeline claiming
		// their server "stayed where it was and nothing was lost" while the
		// FIRST press's move is still running and will likely succeed.
		return "", status.Error(codes.FailedPrecondition, "this server is already moving to another machine")
	}
	if srv.State != "hibernated" {
		return "", status.Error(codes.ResourceExhausted, "this server is no longer hibernated, so there is nothing to move")
	}
	refuses, known := s.ownNodeRefusesWake(srv)
	if !known {
		// Neither of the two sentences around this one may be used here.
		// "your machine has room again" and "no node in your region has
		// room" are both claims about a measurement that did not happen —
		// hard rule 5 — and the second would additionally invite a retry
		// against a node that is simply unreachable. FailedPrecondition,
		// mirroring what GetServerCapacity already returns for this exact
		// condition (internal/api/capacity.go).
		return "", status.Error(codes.FailedPrecondition, "we could not read this machine's capacity right now. Try again in a moment")
	}
	if !refuses {
		return "", status.Error(codes.ResourceExhausted, "this server's own machine has room again, so no move is needed")
	}
	if srv.NodeMovedAt != nil && time.Since(*srv.NodeMovedAt) < ownerMoveCooldown {
		return "", status.Error(codes.FailedPrecondition, "this server was moved to another machine recently. Try again later")
	}
	if s.mover == nil {
		// An operator gap, not a customer-facing race: production always
		// wires a Mover (main.go's SetMover), so reaching this means the
		// deployment is misconfigured. Internal, mirroring how MigrateServer
		// treats the identical condition — never ResourceExhausted, which
		// would tell the customer "try again shortly" about something that
		// will not resolve on its own.
		log.Printf("ownerMoveResolve: %q: mover not configured", srv.ID)
		return "", status.Error(codes.Internal, "node move is not configured")
	}
	// Hard exclusions — moveBlockerRefusal already returns a FailedPrecondition
	// carrying the specific per-blocker sentence (moveBlockerMessages); no
	// rewriting needed, unlike the generic text this replaces.
	if err := s.moveBlockerRefusal(ctx, srv); err != nil {
		return "", err
	}
	target := s.pickMigrationTarget(srv, s.moveTargetEligible(srv))
	if target == "" {
		return "", status.Error(codes.ResourceExhausted, "no node in your region currently has room for this server. Try again shortly")
	}
	return target, nil
}

// MoveServerToNodeWithRoom is ADR-0073's owner-facing rescue: the customer's
// own node cannot admit their hibernated server, another node in their region
// can, and they chose to pay the downtime of a copy rather than wait for
// someone else's server to go to sleep.
//
// The target is re-derived here, not taken from the caller and not carried over
// from whatever the panel rendered: between the render and the click a node can
// fill up or free up, and the only trustworthy answer is the one measured now.
// That also means this RPC can never be used as a machine picker — there is no
// input that selects a node.
//
// Returns as soon as the move is accepted. The pipeline runs on a context
// detached from the request (a customer closing the tab must not abort a copy
// mid-flight, ADR-0063), the server reports `moving` throughout, and a
// successful move is followed by the start the customer originally asked for.
func (s *Service) MoveServerToNodeWithRoom(ctx context.Context, r *pb.MoveServerToNodeWithRoomRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	// ownerMoveResolve (fix round 1), not ownerMoveTarget: this RPC is on the
	// public API-key surface, where the returned code and message are a
	// caller's only feedback, so the reason has to be told apart rather than
	// collapsed into one sentence that is only sometimes true.
	target, err := s.ownerMoveResolve(ctx, srv)
	if err != nil {
		return nil, err
	}
	fromNode := srv.NodeID
	go s.runOwnerMove(context.WithoutCancel(ctx), srv, fromNode, target)
	return s.GetServer(ctx, &pb.GetServerRequest{Id: r.Id})
}

// runOwnerMove executes the accepted move and, on success, the start the
// customer was blocked on. Every outcome lands in the per-server audit log:
// nobody is watching this path the way an operator watches MigrateServer, so
// the audit row and the log line are the only way anyone learns what happened.
func (s *Service) runOwnerMove(ctx context.Context, srv store.Server, fromNode, target string) {
	if err := s.mover.Move(ctx, srv.ID, fromNode, target); err != nil {
		log.Printf("MoveServerToNodeWithRoom: %q %s -> %s: %v", srv.ID, fromNode, target, err)
		action := auditActionOwnerMoveFailed
		switch s.moveFlipLanded(ctx, srv.ID, fromNode, target) {
		case flipLanded:
			// Past the flip the server lives on the target with an uncleaned
			// source and a possibly stale public address — the "it stayed where
			// it was" promise of the plain failure text would be false.
			log.Printf("MoveServerToNodeWithRoom: %q: flip LANDED but the move did not finish — the server is on %s, the source on %s was not cleaned, and its public address may be stale: %v", srv.ID, target, fromNode, err)
			action = auditActionOwnerMoveIncomplete
		case flipUnknown:
			log.Printf("MoveServerToNodeWithRoom: %q: its node could not be confirmed after the failed move (unreadable, or routing and node_id disagree) — whether the flip to %s landed is UNKNOWN; check node_id and where its data is before touching %s or %s", srv.ID, target, fromNode, target)
			action = auditActionMoveUnknown
		}
		s.recordAuditFor(ctx, srv.ID, srv.AccountID, action, fmt.Sprintf("%s -> %s: %v", fromNode, target, err))
		return
	}
	s.recordAuditFor(ctx, srv.ID, srv.AccountID, auditActionOwnerMove, fmt.Sprintf("%s -> %s (capacity refusal on the source node)", fromNode, target))
	if err := s.router.StartAsync(ctx, srv.ID); err != nil {
		// The move itself succeeded — the row above is true — but the start
		// the customer's press implied ("moved AND started") did not happen,
		// and this background goroutine is the only place that will ever
		// know it (fix round 1, Minor 2: this used to be log-only, leaving
		// the owner's timeline silently claiming a state — "moved... at your
		// request" — that reads as done when the server is in fact still
		// hibernated on the target).
		log.Printf("MoveServerToNodeWithRoom: %q: start after move: %v", srv.ID, err)
		s.recordAuditFor(ctx, srv.ID, srv.AccountID, auditActionOwnerMoveStartFailed,
			fmt.Sprintf("%s -> %s: move succeeded, start failed: %v", fromNode, target, err))
	}
}
