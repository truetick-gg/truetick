package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/rebalance"
	"mchost/internal/store"
)

// A hibernated server whose own node is full and whose region has a node with
// room is exactly the case the button exists for.
func TestOwnerMoveTargetOffersTheFreeNode(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	// ownerMoveTarget refuses to offer a move at all when no Mover is wired
	// (task-3-brief's own doc comment: "such a move is available" must never
	// be true when nothing could actually run it) — wire a no-op one, the
	// same moverFunc adapter every other mover-needing test in this package
	// (admin_migrate_test.go) uses. newTestService itself deliberately does
	// NOT wire a default Mover: TestMigrateServerUnconfiguredMoverFails
	// depends on that zero value to prove MigrateServer fails closed when
	// nothing configured it.
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	got := s.ownerMoveTarget(context.Background(), testServer(s, "s1"))
	if got != "na-2" {
		t.Fatalf("target = %q, want na-2", got)
	}
}

// The server's own node has room: nothing is broken, so there is nothing to
// offer. This is the case that keeps the button from ever being a general
// "change my machine" control.
func TestOwnerMoveTargetSilentWhenOwnNodeHasRoom(t *testing.T) {
	s := newTestService(t)
	roomyNode(s, "na-1")
	roomyNode(s, "na-2")
	if got := s.ownerMoveTarget(context.Background(), testServer(s, "s1")); got != "" {
		t.Fatalf("target = %q, want none", got)
	}
}

func TestOwnerMoveTargetSilentWhenNoNodeHasRoom(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	fullNode(s, "na-2")
	// Wire a Mover so this actually reaches pickMigrationTarget and exhausts
	// the candidate loop (na-2, the only same-region non-cordoned node other
	// than s1's own) — without it, the s.mover == nil gate returns "" first
	// and the test would pass whether or not the candidate loop ever ran
	// (fix round 1 review finding).
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	if got := s.ownerMoveTarget(context.Background(), testServer(s, "s1")); got != "" {
		t.Fatalf("target = %q, want none", got)
	}
}

func TestOwnerMoveTargetSilentForARunningServer(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	srv := testServer(s, "s1")
	srv.State = "running"
	if got := s.ownerMoveTarget(context.Background(), srv); got != "" {
		t.Fatalf("target = %q, want none for a running server", got)
	}
}

func TestOwnerMoveTargetSilentForABlockedServer(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	srv := testServer(s, "s1")
	srv.NetworkID = "net-1" // a move would break its Velocity port binding
	// Wire a Mover so this actually reaches moveBlockerRefusal — without it,
	// the s.mover == nil gate returns "" first and this test would pass
	// whether or not the blocker check is wired at all (fix round 1 review
	// finding).
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	if got := s.ownerMoveTarget(context.Background(), srv); got != "" {
		t.Fatalf("target = %q, want none for a network member", got)
	}
}

func TestOwnerMoveTargetSilentInsideTheCooldown(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	srv := testServer(s, "s1")
	moved := time.Now().Add(-5 * time.Minute)
	srv.NodeMovedAt = &moved
	if got := s.ownerMoveTarget(context.Background(), srv); got != "" {
		t.Fatalf("target = %q, want none inside the cooldown", got)
	}
}

// A node with no public_ip cannot carry a legacy alias: the move pipeline's
// DNS step fails on exactly that combination, and because that step runs AFTER
// the node flip, the failure is an *_incomplete rather than a clean refusal.
// So such a node must never be OFFERED.
func TestOwnerMoveTargetSkipsAnIPLessNodeForAServerWithAliases(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	setNodePublicIP(s, "na-2", "")
	srv := testServer(s, "s1")
	srv.HostnameAliases = []string{"s1.na1.example.com"}
	// Wire a Mover so this actually reaches pickMigrationTarget's allow
	// predicate — without it, the s.mover == nil gate returns "" first and
	// this test would pass whether or not the predicate excludes the
	// IP-less node at all (fix round 1 review finding: this is the one
	// property this task treats as safety-critical, and it had zero
	// effective coverage before this fix).
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	if got := s.ownerMoveTarget(context.Background(), srv); got != "" {
		t.Fatalf("target = %q, want none — that node cannot carry the alias", got)
	}
}

// Same node, same missing IP, but no aliases to strand: the move is fine.
func TestOwnerMoveTargetAllowsAnIPLessNodeWithoutAliases(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	setNodePublicIP(s, "na-2", "")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	if got := s.ownerMoveTarget(context.Background(), testServer(s, "s1")); got != "na-2" {
		t.Fatalf("target = %q, want na-2", got)
	}
}

func TestOwnerMoveTargetOffersAfterTheCooldown(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	srv := testServer(s, "s1")
	moved := time.Now().Add(-2 * ownerMoveCooldown)
	srv.NodeMovedAt = &moved
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	if got := s.ownerMoveTarget(context.Background(), srv); got != "na-2" {
		t.Fatalf("target = %q, want na-2 once the cooldown expired", got)
	}
}

// TestOwnerMoveTargetSilentWithNoMoverConfigured proves the "would there
// even be a way to run this move" half of the gate: even a server whose own
// node is full, past its cooldown, with a free same-region node available,
// must not be offered a rescue when no Mover is wired at all (the
// newTestService default) — the panel must never show a button the API
// cannot back with an actual move.
func TestOwnerMoveTargetSilentWithNoMoverConfigured(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	if got := s.ownerMoveTarget(context.Background(), testServer(s, "s1")); got != "" {
		t.Fatalf("target = %q, want none with no Mover configured", got)
	}
}

type fakeMoveWatcher map[string]bool

func (f fakeMoveWatcher) Moving(id string) bool { return f[id] }

// TestOwnerMoveTargetSilentWhileMoving is fix round 1, IMPORTANT 1: before
// this test existed, a move already in flight for s1 was invisible to
// ownerMoveTarget — the DB row stays "hibernated" on a still-full source
// node for the WHOLE duration of the copy, so the boolean gate toPB reads
// (can_move_to_node_with_room) would keep telling the panel to show the
// button for minutes after the customer already pressed it. Own node full +
// target roomy + a real Mover wired proves this is retracted BECAUSE of the
// Moving watcher, not because some other gate already said no (mirrors the
// "wire a Mover so the right gate is proven" discipline every other
// TestOwnerMoveTargetSilent* test in this file already follows).
func TestOwnerMoveTargetSilentWhileMoving(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	s.SetMoveWatcher(fakeMoveWatcher{"s1": true})
	if got := s.ownerMoveTarget(context.Background(), testServer(s, "s1")); got != "" {
		t.Fatalf("target = %q, want none while a move is in flight", got)
	}
}

// TestGetServerReportsMovingWhileAMoveIsInFlight used to also assert
// CanMoveToNodeWithRoom == true in the SAME state as Moving == true — that
// stopped being correct with fix round 1, IMPORTANT 1: a move in flight now
// retracts the offer (TestOwnerMoveTargetSilentWhileMoving), so this test
// only asserts Moving here, and TestGetServerOfferIsTrueForARescuableServer
// below is the "not moving" control proving CanMoveToNodeWithRoom is true
// somewhere, not just always false.
//
// Reads GetServer, not toPB (final fix wave, IMPORTANT 3): the projection
// moved off toPB — which also backs ListServers and AdminListServers over
// the whole fleet — onto the one response that consumes it. Left pointed at
// toPB this test would now pass VACUOUSLY, asserting a field nothing sets.
func TestGetServerReportsMovingWhileAMoveIsInFlight(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMoveWatcher(fakeMoveWatcher{"s1": true})
	// Without a Mover wired, ownerMoveTarget returns "" regardless of
	// capacity (s.mover == nil gate) — wire the same no-op moverFunc adapter
	// every other mover-needing test in this package uses, so the
	// MoveSizeMb measurement below is proven by na-1 being full + na-2
	// having room actually reaching the router, not by a value that would
	// be zero either way.
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))

	pb := getServerPB(t, s, "s1")
	if !pb.Moving {
		t.Fatal("Moving = false, want true while the pipeline holds this server")
	}
	if pb.CanMoveToNodeWithRoom {
		t.Fatal("CanMoveToNodeWithRoom = true while a move is already in flight — the offer must retract (fix round 1, IMPORTANT 1)")
	}
	if pb.MoveSizeMb == 0 {
		t.Fatal("MoveSizeMb = 0, want the live size the fake router reports")
	}
}

// TestGetServerOfferIsTrueForARescuableServer is the "not moving" control for
// the test above: own node full, target roomy, nothing in flight — proves
// CanMoveToNodeWithRoom is actually true in some reachable state, not just
// false whenever a watcher happens to be wired. Same GetServer retarget.
func TestGetServerOfferIsTrueForARescuableServer(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))

	pb := getServerPB(t, s, "s1")
	if !pb.CanMoveToNodeWithRoom {
		t.Fatal("CanMoveToNodeWithRoom = false, want true when a target exists and nothing is moving")
	}
	if pb.Moving {
		t.Fatal("Moving = true with no watcher wired")
	}
	if pb.MoveSizeMb == 0 {
		t.Fatal("MoveSizeMb = 0, want the live size the fake router reports")
	}
}

// Same GetServer retarget as its two siblings above, and here the retarget
// is what keeps the test honest at all: pointed at toPB it would assert
// MoveSizeMb == 0 against a function that no longer sets the field, and pass
// for a reason that has nothing to do with "nothing displays it in this state".
func TestGetServerDoesNotMeasureWhenThereIsNothingToShow(t *testing.T) {
	s := newTestService(t)
	roomyNode(s, "na-1")
	roomyNode(s, "na-2")
	pb := getServerPB(t, s, "s1")
	if pb.MoveSizeMb != 0 {
		t.Fatalf("MoveSizeMb = %d, want 0 — nothing displays it in this state", pb.MoveSizeMb)
	}
}

// Same GetServer retarget, same reason as its sibling directly above.
func TestGetServerOfferIsFalseWithoutATarget(t *testing.T) {
	s := newTestService(t)
	roomyNode(s, "na-1")
	roomyNode(s, "na-2")
	pb := getServerPB(t, s, "s1")
	if pb.CanMoveToNodeWithRoom {
		t.Fatal("CanMoveToNodeWithRoom = true while the server's own node has room")
	}
	if pb.Moving {
		t.Fatal("Moving = true with no watcher wired")
	}
}

// getServerPB runs the OWNER's GetServer for id and returns the projected
// pb.Server. The node-move fields (moving / can_move_to_node_with_room /
// move_size_mb) are filled by enrichMoveOffer, which GetServer calls and
// toPB deliberately does not (final fix wave, IMPORTANT 3) — so a test that
// asserts on them has to go through the RPC, not the projection helper.
func getServerPB(t *testing.T, s *Service, id string) *pb.Server {
	t.Helper()
	out, err := s.GetServer(ownerCtx("acc-1"), &pb.GetServerRequest{Id: id})
	if err != nil {
		t.Fatalf("GetServer %q: %v", id, err)
	}
	return out
}

// hasAudit reports whether the fake audit store newTestService wired has
// recorded an entry for serverID with the given action. Every test below
// only cares about "did this outcome get recorded", never about ordering or
// count. Delegates to fakeAuditStore.hasAction (audit_test.go) rather than
// reading auditOf(t, s).inserted directly: MoveServerToNodeWithRoom returns
// before its background goroutine (runOwnerMove) writes the audit row, so a
// test polling for that write via waitFor is a genuine reader racing a
// genuine writer — the first place in this package a test needs the locked
// accessor instead of the raw slice every other (synchronous-RPC) test reads.
func hasAudit(t *testing.T, s *Service, serverID, action string) bool {
	t.Helper()
	return auditOf(t, s).hasAction(serverID, action)
}

// TestMoveToNodeWithRoomRefusesSomeoneElsesServer proves the ownership gate
// (hard rule 7): a caller from a different account gets NotFound — same as
// ownServer's existing tenant-isolation behavior everywhere else in this
// package — and existence is not leaked to them. Reaches ownServer's
// account-mismatch branch specifically because s1 IS a real, hibernated,
// rescuable server (na-1 full, na-2 roomy, a real Mover wired) for its actual
// owner acc-1; if the gate were bypassed, acc-999 would otherwise see a real
// target and a successful move — a claim that is now literally true, not
// just plausible (fix round 1, Minor: a prior version of this test wired no
// Mover, so a bypass would actually have hit the s.mover==nil branch inside
// ownerMoveResolve and returned Internal, not the successful move this
// comment described).
func TestMoveToNodeWithRoomRefusesSomeoneElsesServer(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("must never reach the mover for a server the caller does not own")
		return nil
	}))
	_, err := s.MoveServerToNodeWithRoom(ownerCtx("acc-999"), &pb.MoveServerToNodeWithRoomRequest{Id: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound for a server the caller does not own", status.Code(err))
	}
}

// TestMoveToNodeWithRoomRefusesWhenNoOfferStands reaches the
// ownerMoveResolve "own node has room" branch by the same route
// TestOwnerMoveTargetSilentWhenOwnNodeHasRoom does: the server's own node
// (na-1) has room, so migrateCapacityGate(srv, srv.NodeID) succeeds and the
// RPC refuses before it ever looks at the mover. No Mover is wired here
// (deliberately) — proving this test reaches the gate for the right reason,
// not because s.mover==nil short-circuited it first: TestMoveToNodeWithRoomMovesAndStarts
// below is the control that shows a wired Mover on a full own-node DOES
// produce a target.
//
// Code is ResourceExhausted, not FailedPrecondition (fix round 1, IMPORTANT
// 2 — spec §5 rules this one a "no target right now" race: the button
// should not have existed by the time the click landed, same bucket as "no
// node in the region has room").
func TestMoveToNodeWithRoomRefusesWhenNoOfferStands(t *testing.T) {
	s := newTestService(t)
	roomyNode(s, "na-1") // own node has room → there was never a button
	roomyNode(s, "na-2")
	_, err := s.MoveServerToNodeWithRoom(ownerCtx("acc-1"), &pb.MoveServerToNodeWithRoomRequest{Id: "s1"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("code = %v, want ResourceExhausted", status.Code(err))
	}
}

// TestMoveToNodeWithRoomRefusesASecondPress is fix round 1, IMPORTANT 1 —
// the finding with the most owner-visible consequence: before this fix, a
// second press (a second tab, a slow first render, a direct API call) sailed
// straight past every DB-backed gate (the row still reads hibernated on a
// still-full node for the whole duration of the first copy), reached the
// mover's own concurrency latch, got refused THERE, and runOwnerMove
// recorded that as auditActionOwnerMoveFailed — a lie on the owner's
// timeline claiming the server "stayed where it was and nothing was lost"
// while the FIRST press's move was actually still running and would very
// likely succeed.
//
// The mover here panics the test if it is ever called, proving the refusal
// happens BEFORE the pipeline is touched a second time — not a race that
// happens to land the right way, a gate that never lets the second press
// through in the first place.
func TestMoveToNodeWithRoomRefusesASecondPress(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("a second press must be refused before the mover is ever reached")
		return nil
	}))
	s.SetMoveWatcher(fakeMoveWatcher{"s1": true}) // a move is already running

	_, err := s.MoveServerToNodeWithRoom(ownerCtx("acc-1"), &pb.MoveServerToNodeWithRoomRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition for a server already moving", status.Code(err))
	}
	if !strings.Contains(err.Error(), "already moving") {
		t.Fatalf("message = %q, want it to name the real reason (already moving), not the generic no-target refusal", err.Error())
	}
}

// The next several tests pin ownerMoveResolve's per-reason code and text
// (fix round 1, IMPORTANT 2): before this round, all six "no move available"
// reasons collapsed into ONE FailedPrecondition sentence that named two
// causes, at most one of which was ever actually true for a given refusal —
// a fabricated explanation on the public API-key surface, forbidden by hard
// rule 5. Calling ownerMoveResolve directly (rather than through the full
// RPC) mirrors how ownerMoveTarget itself is tested elsewhere in this file.

func TestOwnerMoveResolveReturnsResourceExhaustedForARunningServer(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	srv := testServer(s, "s1")
	srv.State = "running"
	_, err := s.ownerMoveResolve(context.Background(), srv)
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("code = %v, want ResourceExhausted for a server that is not hibernated", status.Code(err))
	}
}

func TestOwnerMoveResolveReturnsFailedPreconditionWithTheCooldownReason(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	srv := testServer(s, "s1")
	moved := time.Now().Add(-5 * time.Minute)
	srv.NodeMovedAt = &moved
	_, err := s.ownerMoveResolve(context.Background(), srv)
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if !strings.Contains(err.Error(), "recently") {
		t.Fatalf("message = %q, want the actual cooldown reason named — not the old generic sentence that fabricated a cause", err.Error())
	}
}

func TestOwnerMoveResolveSurfacesTheSpecificBlockerText(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	srv := testServer(s, "s1")
	srv.NetworkID = "net-1" // a move would break its Velocity port binding
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	_, err := s.ownerMoveResolve(context.Background(), srv)
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	want := moveBlockerMessages[rebalance.ReasonNetwork]
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("message = %q, want it to contain moveBlockerRefusal's own sentence %q verbatim, not the old generic one", err.Error(), want)
	}
}

func TestOwnerMoveResolveReturnsResourceExhaustedWhenNoNodeHasRoom(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	fullNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	_, err := s.ownerMoveResolve(context.Background(), testServer(s, "s1"))
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("code = %v, want ResourceExhausted when no node in the region has room", status.Code(err))
	}
}

// TestMoveToNodeWithRoomMovesAndStarts is the happy path end to end: own node
// full, target roomy, Mover wired — proves the RPC accepts the request,
// re-derives na-1->na-2 itself (no node comes from the request, which carries
// only an id), runs the move in the background, and records the success
// audit action once it completes.
func TestMoveToNodeWithRoomMovesAndStarts(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	moves := make(chan string, 1)
	s.SetMover(moverFunc(func(_ context.Context, id, from, to string) error {
		moves <- from + "->" + to
		return nil
	}))

	if _, err := s.MoveServerToNodeWithRoom(ownerCtx("acc-1"), &pb.MoveServerToNodeWithRoomRequest{Id: "s1"}); err != nil {
		t.Fatalf("MoveServerToNodeWithRoom: %v", err)
	}
	select {
	case got := <-moves:
		if got != "na-1->na-2" {
			t.Fatalf("move = %q, want na-1->na-2", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the background move never ran")
	}
	waitFor(t, 2*time.Second, func() bool { return hasAudit(t, s, "s1", auditActionOwnerMove) })
}

// TestMoveToNodeWithRoomRecordsIncompleteWhenTheFlipLanded reuses
// flippingMover (migrate_postflip_test.go) — the same "fails AFTER
// performing the node flip" adapter MigrateServer's own post-flip test uses
// — to prove runOwnerMove classifies a failure past the flip as
// auditActionOwnerMoveIncomplete instead of the plain failure action, exactly
// mirroring MigrateServer's own split (moveFlipLanded).
func TestMoveToNodeWithRoomRecordsIncompleteWhenTheFlipLanded(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(flippingMover(t, s, errors.New("boom")))

	if _, err := s.MoveServerToNodeWithRoom(ownerCtx("acc-1"), &pb.MoveServerToNodeWithRoomRequest{Id: "s1"}); err != nil {
		t.Fatalf("MoveServerToNodeWithRoom: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return hasAudit(t, s, "s1", auditActionOwnerMoveIncomplete) })
}

// TestMoveToNodeWithRoomRecordsPlainFailureBeforeTheFlip is the other half:
// a failure that never reaches the node flip must be recorded as the plain
// failure action (whose owner-facing text promises the server stayed put),
// and specifically NOT as *_incomplete — asserted directly, not just by
// waiting for one action and assuming the other didn't also land.
func TestMoveToNodeWithRoomRecordsPlainFailureBeforeTheFlip(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		return errors.New("boom")
	}))

	if _, err := s.MoveServerToNodeWithRoom(ownerCtx("acc-1"), &pb.MoveServerToNodeWithRoomRequest{Id: "s1"}); err != nil {
		t.Fatalf("MoveServerToNodeWithRoom: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return hasAudit(t, s, "s1", auditActionOwnerMoveFailed) })
	if hasAudit(t, s, "s1", auditActionOwnerMoveIncomplete) {
		t.Fatal("recorded *_incomplete for a failure that never reached the flip")
	}
}

// TestMoveToNodeWithRoomRecordsStartFailureAfterASuccessfulMove is fix
// round 1, Minor 2: the move itself (copy + node flip) succeeds — the
// customer's server is genuinely on the new machine — but the automatic
// start that was supposed to follow it fails. Before this fix that was
// log-only: the owner's timeline carried only auditActionOwnerMove's "moved
// ... at your request", which reads as the whole story while the server
// actually sits hibernated on the target. routerOf(t, s).startErr makes
// fakeRouter.StartAsync fail unconditionally (admin_migrate_test.go's
// routerOf, set BEFORE the RPC call — no race with runOwnerMove's
// background goroutine, which only reads it after `go` establishes
// happens-before).
func TestMoveToNodeWithRoomRecordsStartFailureAfterASuccessfulMove(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	routerOf(t, s).startErr = errors.New("docker start timed out")

	if _, err := s.MoveServerToNodeWithRoom(ownerCtx("acc-1"), &pb.MoveServerToNodeWithRoomRequest{Id: "s1"}); err != nil {
		t.Fatalf("MoveServerToNodeWithRoom: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return hasAudit(t, s, "s1", auditActionOwnerMoveStartFailed) })
	if !hasAudit(t, s, "s1", auditActionOwnerMove) {
		t.Fatal("the move itself succeeded and must still be recorded as such, alongside the start failure")
	}
	if hasAudit(t, s, "s1", auditActionOwnerMoveFailed) || hasAudit(t, s, "s1", auditActionOwnerMoveIncomplete) {
		t.Fatal("a start failure AFTER a successful move must not also be recorded as a move failure")
	}
}

// ---------------------------------------------------------------------------
// Final fix wave, CRITICAL 1a: an unreadable node is not a full node.
// ---------------------------------------------------------------------------

// TestOwnerMoveTargetSilentWhenOwnNodeCapacityIsUnreadable pins the one fact
// migrateCapacityGate cannot express on its own: it answers FailedPrecondition
// BOTH when the node measurably has no room AND when router.CapacityForNode
// reported !ok — the node is absent from the router, an agent box that has not
// reconnected. ownerMoveTarget used to treat any non-nil error as "the
// server's own node refuses it".
//
// The consequence was not theoretical. In that same render GetServerCapacity
// also fails, the panel's catch leaves cap === null, and slotFree falls open
// to true ("unknown capacity is not a claim of a full node") — so during a
// node outage the customer was shown "This machine is full. Your region has
// room on another one" beside an ENABLED Start, and offered a multi-gigabyte
// copy whose first pipeline step (hibernating the unreachable source) cannot
// succeed. internal/api/capacity.go already forbids exactly this conflation
// for GetServerCapacity; this is the same rule, one gate over.
//
// Path criterion: na-2 is roomy and a real Mover IS wired, so before the fix
// this returns "na-2" — the assertion fails for the right reason, not because
// some earlier gate short-circuited it (the s.mover == nil trap this file's
// other tests already document).
func TestOwnerMoveTargetSilentWhenOwnNodeCapacityIsUnreadable(t *testing.T) {
	s := newTestService(t)
	unreadableNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	if got := s.ownerMoveTarget(context.Background(), testServer(s, "s1")); got != "" {
		t.Fatalf("target = %q, want none — an unreadable node is not a full node", got)
	}
}

// The detailed twin. On the public API-key surface the code and the message
// are the caller's only feedback, so "we could not read this machine" must
// not arrive as either of the two sentences that WOULD be fabrications here:
// the source-side "your machine has room again" or the target-side "no node
// in your region has room". FailedPrecondition mirrors what GetServerCapacity
// already returns for this identical condition.
func TestOwnerMoveResolveRefusesWhenOwnNodeCapacityIsUnreadable(t *testing.T) {
	s := newTestService(t)
	unreadableNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	_, err := s.ownerMoveResolve(context.Background(), testServer(s, "s1"))
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition when the source node's capacity cannot be read", status.Code(err))
	}
	if !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("message = %q, want it to say the capacity could not be read", err.Error())
	}
	for _, forbidden := range []string{"has room again", "no node in your region"} {
		if strings.Contains(err.Error(), forbidden) {
			t.Fatalf("message = %q, must not claim %q — nothing was measured", err.Error(), forbidden)
		}
	}
}

// End to end through the RPC: no move may be authorised off a node we could
// not read. MoveServerToNodeWithRoom returns BEFORE `go runOwnerMove`, so a
// non-nil error here is itself proof the pipeline was never started; the
// mover fails the test as a second, direct assertion.
func TestMoveToNodeWithRoomStartsNoMoveOnAnUnreadableNode(t *testing.T) {
	s := newTestService(t)
	unreadableNode(s, "na-1")
	roomyNode(s, "na-2")
	// A channel rather than t.Fatal inside the mover: runOwnerMove runs on a
	// goroutine that outlives the test body, and a failed assertion there
	// panics the whole binary instead of failing one test.
	moves := make(chan struct{}, 1)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		moves <- struct{}{}
		return nil
	}))
	_, err := s.MoveServerToNodeWithRoom(ownerCtx("acc-1"), &pb.MoveServerToNodeWithRoomRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	select {
	case <-moves:
		t.Fatal("a multi-gigabyte copy was authorised off a node whose capacity we could not read")
	case <-time.After(200 * time.Millisecond):
	}
}

// ---------------------------------------------------------------------------
// Final fix wave, IMPORTANT 3: the move projection is a DETAIL-page answer.
// ---------------------------------------------------------------------------

// TestListServersDoesNotProjectTheMoveOffer is the fix itself. The gate used
// to live in toPB — the projection GetServer, ListServers and
// AdminListServers over the WHOLE FLEET all go through. For every hibernated
// server that meant a live cluster GetCapacity per candidate node plus a full
// filepath.WalkDir of the data dir on a remote box (provision.DirSizeMB's own
// doc calls that cost acceptable only because its caller is a minutes-long
// sweep). The panel polls the detail page every 4 s and the dashboard every
// 8 s per open tab, and with scale-to-zero most of the fleet is hibernated.
//
// The state here is the one GetServer above reports the offer for, so this
// test can only pass because the LIST path stopped computing it.
func TestListServersDoesNotProjectTheMoveOffer(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	s.SetMoveWatcher(fakeMoveWatcher{"s1": true})

	before := routerOf(t, s).dirSizeCallCount("s1")
	resp, err := s.ListServers(ownerCtx("acc-1"), &pb.ListServersRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("ListServers: %v", err)
	}
	if len(resp.Servers) != 1 {
		t.Fatalf("servers = %d, want 1", len(resp.Servers))
	}
	got := resp.Servers[0]
	if got.CanMoveToNodeWithRoom || got.Moving || got.MoveSizeMb != 0 {
		t.Fatalf("list response carries the move projection (canMove=%v moving=%v sizeMb=%d) — nothing reads it there and computing it walks the world tree",
			got.CanMoveToNodeWithRoom, got.Moving, got.MoveSizeMb)
	}
	if n := routerOf(t, s).dirSizeCallCount("s1") - before; n != 0 {
		t.Fatalf("ListServers made %d DirSizeMB walks, want 0", n)
	}
}

// AdminListServers is the worse instance of the same shape — it projects the
// ENTIRE fleet, so before this fix one admin dashboard load was dozens of
// serial remote round-trips.
func TestAdminListServersDoesNotProjectTheMoveOffer(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))

	before := routerOf(t, s).dirSizeCallCount("s1")
	resp, err := s.AdminListServers(adminCtx(), &pb.AdminListServersRequest{})
	if err != nil {
		t.Fatalf("AdminListServers: %v", err)
	}
	for _, as := range resp.Servers {
		if as.Server.CanMoveToNodeWithRoom || as.Server.MoveSizeMb != 0 {
			t.Fatalf("admin list carries the move projection for %q", as.Server.Id)
		}
	}
	if n := routerOf(t, s).dirSizeCallCount("s1") - before; n != 0 {
		t.Fatalf("AdminListServers made %d DirSizeMB walks, want 0", n)
	}
}

// A world does not meaningfully change size in four seconds, and the panel
// re-renders the detail page that often. Two GetServer calls back to back
// must cost ONE walk.
func TestMoveSizeIsMeasuredAtMostOncePerMinute(t *testing.T) {
	s := newTestService(t)
	fullNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))

	before := routerOf(t, s).dirSizeCallCount("s1")
	first, err := s.GetServer(ownerCtx("acc-1"), &pb.GetServerRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	second, err := s.GetServer(ownerCtx("acc-1"), &pb.GetServerRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if first.MoveSizeMb == 0 || second.MoveSizeMb != first.MoveSizeMb {
		t.Fatalf("MoveSizeMb = %d then %d, want the same measured size both times", first.MoveSizeMb, second.MoveSizeMb)
	}
	if n := routerOf(t, s).dirSizeCallCount("s1") - before; n != 1 {
		t.Fatalf("DirSizeMB walked %d times across two polls, want 1 — the measurement must be memoised", n)
	}
}

// ---------------------------------------------------------------------------
// Final fix wave, IMPORTANT 5: Delete must not race a move in flight.
// ---------------------------------------------------------------------------

// TestDeleteServerRefusesWhileTheServerIsMoving is the API half of the final
// fix wave's IMPORTANT 5. cluster.Router.Deprovision now refuses while a node
// move is in flight (router_moving_test.go), but DeleteServer swallowed that
// call's error entirely — `_ = s.router.Deprovision(...)`, best-effort so a
// node hiccup cannot strand an undeletable row — and went on to delete the
// server row anyway. That turns a refusal into the worst possible outcome: the
// row is gone, the move keeps copying to a target nobody will ever route to,
// and the customer is told the delete succeeded.
//
// So the refusal specifically, and only the refusal, is surfaced;
// lifecycle.ErrServerMovingText is the single source for the sentence, the
// same constant StartServer's cascade maps this sentinel to.
func TestDeleteServerRefusesWhileTheServerIsMoving(t *testing.T) {
	s := newTestService(t)
	routerOf(t, s).deprovisionErr = fmt.Errorf("cluster: Deprovision s1: %w", lifecycle.ErrServerMoving)

	_, err := s.DeleteServer(ownerCtx("acc-1"), &pb.DeleteServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition while a node move is in flight", status.Code(err))
	}
	if got := status.Convert(err).Message(); got != lifecycle.ErrServerMovingText {
		t.Fatalf("message = %q, want lifecycle.ErrServerMovingText verbatim", got)
	}
	if _, ok := s.cache.(*fakeCache).m["s1"]; !ok {
		t.Fatal("the server row was deleted anyway — the refusal must stop the delete, not just report it")
	}
}

// Control: every OTHER Deprovision failure stays best-effort. That is
// deliberate and pre-existing — an unreachable node must not leave the
// customer with a row they cannot delete; the orphaned container is swept by
// reconcile. Without this test the fix above could silently become "any
// Deprovision error blocks a delete", which is a different, worse product.
func TestDeleteServerStillSucceedsWhenDeprovisionFailsForAnyOtherReason(t *testing.T) {
	s := newTestService(t)
	routerOf(t, s).deprovisionErr = errors.New("node unreachable")

	if _, err := s.DeleteServer(ownerCtx("acc-1"), &pb.DeleteServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	if _, ok := s.cache.(*fakeCache).m["s1"]; ok {
		t.Fatal("the row must still be deleted when the node simply could not be reached")
	}
}

// TestDeleteServerRefusesBeforeDroppingTheManagedDatabase is the re-review's
// BLOCKING finding on the fix above: the refusal was correct but it was
// installed AFTER the first destructive step. DeleteServer drops the
// customer's managed MySQL database (s.router.DropDatabase) and only THEN
// reaches Deprovision — and DropDatabase carries no refuseIfMoving gate and
// routes by id to the source node, so it succeeds. Net effect for a server
// with a managed database: the database is destroyed on the node, the
// server_databases row and the server row both survive, and the customer is
// told "this server is moving to another node — starting will be available
// again once the move finishes", which reads as "nothing happened".
//
// The wave's own tests could not see it because newTestService wires an EMPTY
// database store: GetServerDatabase errors and the drop is skipped. So this
// test seeds a real database row — without that seeding it proves nothing.
//
// Both halves of production's shape are wired: the Service's own in-flight
// watcher (main.go hands the SAME *servermove.Inflight to SetMoveWatcher and
// to router.SetMovingCheck) and the router gate that would refuse Deprovision
// if the call ever got that far.
func TestDeleteServerRefusesBeforeDroppingTheManagedDatabase(t *testing.T) {
	s := newTestService(t)
	dbStoreOf(t, s).m["s1"] = store.ServerDatabase{ServerID: "s1", DBName: "s_s1", DBUser: "u_s1"}
	s.SetMoveWatcher(fakeMoveWatcher{"s1": true})
	routerOf(t, s).deprovisionErr = fmt.Errorf("cluster: Deprovision s1: %w", lifecycle.ErrServerMoving)

	_, err := s.DeleteServer(ownerCtx("acc-1"), &pb.DeleteServerRequest{Id: "s1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition while a node move is in flight", status.Code(err))
	}
	if got := status.Convert(err).Message(); got != lifecycle.ErrServerMovingText {
		t.Fatalf("message = %q, want lifecycle.ErrServerMovingText verbatim", got)
	}
	if got := routerOf(t, s).dropDBServerID; got != "" {
		t.Fatalf("DropDatabase ran for %q before the refusal — the customer's database is destroyed while the answer says the delete did not happen", got)
	}
	if _, ok := s.cache.(*fakeCache).m["s1"]; !ok {
		t.Fatal("the server row was deleted anyway — the refusal must stop the delete, not just report it")
	}
}

// TestOwnerMoveTargetSilentWhenOwnNodeAnswersAnAllZeroSnapshot closes the
// other half of the unreadable-node case (re-review, BLOCKING 4). !ok was NOT
// the dominant shape of "an agent box that has not reconnected": nodereg keeps
// a node wired when it flips to "down" (internal/nodereg/registry.go) and
// cluster.remoteNode.CapacitySnapshot swallowed a failed GetCapacity, returning
// an ALL-ZERO snapshot with ok = true. So a registered-but-unreachable node
// read as zero free RAM, capacityGateFits returned an error, and the gate
// reported "your machine is full" — offering a multi-gigabyte copy whose first
// pipeline step, hibernating the unreachable source, cannot succeed. Same
// symptom as the !ok case, just reached the other way. The router now answers
// that read with ok=false (TestOwnerMoveTargetSilentWhenOwnNodeReadFails
// below); this test keeps the all-zero guard pinned.
//
// Path criterion: na-2 is roomy and a real Mover IS wired, so before the fix
// this returned "na-2" — the assertion fails because the all-zero snapshot was
// read as a full node, not because an earlier gate short-circuited it.
func TestOwnerMoveTargetSilentWhenOwnNodeAnswersAnAllZeroSnapshot(t *testing.T) {
	s := newTestService(t)
	silentNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	if got := s.ownerMoveTarget(context.Background(), testServer(s, "s1")); got != "" {
		t.Fatalf("target = %q, want none — an all-zero snapshot is an answer that never arrived, not a full node", got)
	}
}

// The detailed twin, mirroring TestOwnerMoveResolveRefusesWhenOwnNodeCapacityIsUnreadable:
// the customer must be told the capacity could not be read, never that their
// machine has room again or that no node in the region has any.
func TestOwnerMoveResolveRefusesWhenOwnNodeAnswersAnAllZeroSnapshot(t *testing.T) {
	s := newTestService(t)
	silentNode(s, "na-1")
	roomyNode(s, "na-2")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	_, err := s.ownerMoveResolve(context.Background(), testServer(s, "s1"))
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition when the source node answered nothing at all", status.Code(err))
	}
	if !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("message = %q, want it to say the capacity could not be read", err.Error())
	}
	for _, forbidden := range []string{"has room again", "no node in your region"} {
		if strings.Contains(err.Error(), forbidden) {
			t.Fatalf("message = %q, must not claim %q — nothing was measured", err.Error(), forbidden)
		}
	}
}

// TestOwnerMoveTargetSilentWhenOwnNodeIsDown: "the node is full" and "the node
// did not answer" are told apart by the router's ok=false — end to end, through
// a REAL cluster.Router rather than a fake. na-1 has stopped heartbeating but
// is still wired (nodereg keeps a down node wired), and if it were asked it
// would answer "full". It must not be asked, and the rescue offer — whose copy
// says "This machine is full" — must not appear: nothing was measured.
//
// Path criterion: na-2 is roomy and a Mover is wired, so a router that passed
// the down node's answer through would offer na-2 here.
func TestOwnerMoveTargetSilentWhenOwnNodeIsDown(t *testing.T) {
	s := newTestService(t)
	down := &capacityStubNode{snap: fullSnapshot()}
	roomy := &capacityStubNode{snap: routerOf(t, s).capacitySnapshot}
	s.router = realRouterFor(s, map[string]cluster.NodeClient{"na-1": down, "na-2": roomy}, "na-1")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))

	if got := s.ownerMoveTarget(context.Background(), testServer(s, "s1")); got != "" {
		t.Fatalf("target = %q, want none — a node that did not answer is not a full node", got)
	}
	if down.asked != 0 {
		t.Fatalf("the down node was asked for its capacity %d time(s), want 0", down.asked)
	}
}

// The detailed twin: the owner is told the capacity could not be read — never
// that their machine has room again or that no node in the region has any.
func TestOwnerMoveResolveRefusesWhenOwnNodeIsDown(t *testing.T) {
	s := newTestService(t)
	down := &capacityStubNode{snap: fullSnapshot()}
	roomy := &capacityStubNode{snap: routerOf(t, s).capacitySnapshot}
	s.router = realRouterFor(s, map[string]cluster.NodeClient{"na-1": down, "na-2": roomy}, "na-1")
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))

	_, err := s.ownerMoveResolve(context.Background(), testServer(s, "s1"))
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition when the source node did not answer", status.Code(err))
	}
	if !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("message = %q, want it to say the capacity could not be read", err.Error())
	}
	for _, forbidden := range []string{"has room again", "no node in your region"} {
		if strings.Contains(err.Error(), forbidden) {
			t.Fatalf("message = %q, must not claim %q — nothing was measured", err.Error(), forbidden)
		}
	}
}

// A read that FAILED — the first NodeDownTimeout of an outage, before the
// liveness check calls the node down — is the same unknown. The stub hands back
// a "full" snapshot together with its error: only the error may count.
func TestOwnerMoveTargetSilentWhenOwnNodeReadFails(t *testing.T) {
	s := newTestService(t)
	failing := &capacityStubNode{snap: fullSnapshot(), err: errors.New("rpc error: code = DeadlineExceeded desc = context deadline exceeded")}
	roomy := &capacityStubNode{snap: routerOf(t, s).capacitySnapshot}
	s.router = realRouterFor(s, map[string]cluster.NodeClient{"na-1": failing, "na-2": roomy})
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))

	if got := s.ownerMoveTarget(context.Background(), testServer(s, "s1")); got != "" {
		t.Fatalf("target = %q, want none — a failed read is not a full node", got)
	}
}
