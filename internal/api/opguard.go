package api

import (
	"context"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// OpBusyText is the answer when another operation holds the server's guard: a
// snapshot, a restore, a rename, or a world change — reset, delete world,
// import, version change. The world changes take the guard since R-N4 B2
// (ADR-0102), so a reset no longer deletes the world a snapshot is still
// reading. Not every destructive operation takes it: DeleteServer, Set active
// and the file manager's delete, rename and extract do not.
const OpBusyText = "a backup, restore, rename or world change is already running for this server. Try again when it finishes"

// opBusyText is OpBusyText for this package's own answers.
const opBusyText = OpBusyText

// opBusyErr is opBusyText as the gRPC answer.
func opBusyErr() error { return status.Error(codes.FailedPrecondition, opBusyText) }

// destructiveOp is what a world change requires of its caller and its server
// before it claims the guard. Checking it first means the caller hears the
// real reason at once — not "busy, try again" and then, after the wait, "owner
// only" or "stop the server" (R-N4 B2 review, M1/M2) — and a server that is
// starting is not held busy while the refused operation waits for the
// lifecycle lock behind the start. A server that is stopping is refused too,
// as restore and world import refuse it: on the control node's own servers
// such a request used to wait for the stop under the lock and then run; now
// the owner is told to let the stop finish, as on every agent node.
type destructiveOp struct {
	// minRole is the role the operation requires on top of ownServer's gate:
	// "owner" for reset and delete world; "" when ownServer is the gate.
	minRole string
	// stoppedFirst is the operation's refusal for a running, starting or
	// stopping server.
	stoppedFirst string
}

// claimDestructiveOp claims the server's guard for an owner-facing world
// change, after checking the caller owns the server — the same order
// RestoreBackup uses, so a stranger learns nothing about whether someone
// else's server is busy — then the operation's role and state requirements.
// These are early answers, not the authority: the operation checks all of it
// again under the lifecycle lock, since the state can change in between.
// release is safe to defer and to call twice.
func (s *Service) claimDestructiveOp(ctx context.Context, serverID string, op destructiveOp) (func(), error) {
	srv, err := s.ownServer(ctx, serverID)
	if err != nil {
		return nil, err
	}
	if op.minRole != "" {
		if err := s.requireMemberOf(ctx, srv.AccountID, op.minRole); err != nil {
			return nil, err
		}
	}
	if liveState(srv.State) {
		return nil, status.Error(codes.FailedPrecondition, op.stoppedFirst)
	}
	release, ok := s.ops.TryAcquire(serverID)
	if !ok {
		return nil, opBusyErr()
	}
	return release, nil
}

// liveState reports a state in which no world change may start: the server is
// up, or on its way up or down.
func liveState(state string) bool {
	switch state {
	case "running", "starting", "stopping":
		return true
	}
	return false
}

// opGuard serialises the long, disk-heavy and destructive operations on a
// single server — snapshot, restore, rename, the free reaper's final backup and
// deprovision, reset world, delete world, import, version change — with a
// FAIL-FAST contract: a second caller is told "busy" immediately rather than
// queuing.
//
// Deliberately not lifecycle.WithServerLock: that lock blocks, and these
// operations run for minutes on a large world. Holding it that long would
// stall start/stop/delete for the same server behind a snapshot and
// reproduce the frozen-panel complaint of 2026-07-23.
type opGuard struct {
	mu    sync.Mutex
	held  map[string]uint64 // serverID → generation of the current holder
	nextG uint64
}

func newOpGuard() *opGuard {
	return &opGuard{held: make(map[string]uint64)}
}

// TryAcquire claims serverID if it is free. The returned release is safe to
// call more than once; a release from a previous holder never frees a later
// holder's claim (that is what the generation counter is for — a detached
// snapshot that finishes after its slot was already released must not hand
// the next caller's slot away).
// release is nil when ok is false — callers must check ok before deferring release.
func (g *opGuard) TryAcquire(serverID string) (func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, busy := g.held[serverID]; busy {
		return nil, false
	}
	g.nextG++
	gen := g.nextG
	g.held[serverID] = gen
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if cur, ok := g.held[serverID]; ok && cur == gen {
			delete(g.held, serverID)
		}
	}, true
}

// Busy reports whether a long operation is currently claimed for serverID.
func (g *opGuard) Busy(serverID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, busy := g.held[serverID]
	return busy
}
