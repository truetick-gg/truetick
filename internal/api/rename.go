package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/clouddns"
	"mchost/internal/cluster"
	"mchost/internal/files"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

const (
	// nameHoldDuration: how long a former name keeps answering for the server
	// and stays unavailable to everyone else (ADR-0083).
	nameHoldDuration = 30 * 24 * time.Hour
	// renameCooldown: owner renames per server. With the hold above it caps a
	// server at ~5 held names. Platform admins are exempt.
	renameCooldown = 7 * 24 * time.Hour

	// renameRereadAttempts / renameRereadBackoff / renameRereadTimeout settle
	// an errored commit by reading the namespace back (Task 16 ruling R3): a
	// Postgres blip is short, an "unknown" answer is expensive (it freezes the
	// server until a retry).
	renameRereadAttempts = 3
	renameRereadBackoff  = 2 * time.Second
	renameRereadTimeout  = 10 * time.Second

	// renameNodeStepTimeout bounds each node call (forward, reverse) with its
	// own fresh budget — the agent's renameNodeTimeout. The local leg (na-1)
	// has no bound of its own, and a wedged dockerd must not hold both
	// controller locks and the latch forever; remote calls are already capped
	// tighter by the router's rpcCtx.
	renameNodeStepTimeout = 2 * time.Minute

	// renameCommitTimeout bounds each database step after the node step — the
	// commit, AdoptRename and the read-back — with its own budget (Task 16
	// fix I4): a wedged database must not hold both controller locks and the
	// latch forever. A commit cut off by it is settled like any errored one.
	renameCommitTimeout = 60 * time.Second

	// renameIntentTimeout bounds each rename-intent read or write (Task 16b):
	// the insert before the node step, the delete on a definitive outcome, the
	// settler's listing.
	renameIntentTimeout = 10 * time.Second

	// RenameSettleInterval is how often the control plane runs
	// SettleHeldRenames (cmd/controlplane, next to the name sweep).
	RenameSettleInterval = 30 * time.Second

	// renameHeldAlertPasses: a pair still held after this many consecutive
	// settler passes (10 x RenameSettleInterval, about five minutes) will not
	// settle on its own — a midway conflict, an unreachable node — and gets
	// ONE operator alert (fix round 1, M6).
	renameHeldAlertPasses = 10

	auditActionRename           = "server.rename"
	auditActionRenameRefused    = "server.rename_refused"
	auditActionRenameIncomplete = "server.rename_incomplete"
	// auditActionRenameRolledBack: the settler put a held rename back — it
	// never committed, and the node is at the old name again.
	auditActionRenameRolledBack = "server.rename_rolled_back"
)

// The answers of a rename that stopped half-way (ruling R4). Both ids stay
// latched, so "frozen so nothing is lost" is what the latch does: wakes,
// starts, file writes and moves of either id are refused until it finishes.
const (
	// fix round 1, M9 (honesty): since Task 16b, a held rename is finished or
	// undone by the settler (SettleHeldRenames, every RenameSettleInterval) —
	// the caller does not need to retry it themselves, and the previous
	// wording ("try the same rename again in a minute") told them to do
	// unnecessary work. No duration is promised (honesty invariant): the
	// settler's interval is an implementation detail, not a number this
	// message gets to print.
	//
	// fix round 2, M9 nuance: round 1's wording said "automatically" — not
	// literally true while the pair's node is unreachable (the settler keeps
	// retrying every pass, ruling R4's renameHeldAlertPasses, but a wedged
	// node can hold a pair for a while, and an operator alert eventually
	// fires for it). "for you" makes the same promise (the caller does
	// nothing) without asserting a mechanism that isn't always immediate.
	renameMsgIncomplete = "The rename stopped half-way. The server is frozen so nothing is lost. It will be finished or undone for you, and you don't need to do anything."
	// A Conflict whose reverse also failed: a retry meets the same files, so
	// it must not promise that a retry helps.
	renameMsgConflictHeld = "The rename couldn't finish: this server's machine already holds files under that name. The server is frozen so nothing is lost. Contact support."
	renameMsgBusy         = "This server is being moved or renamed right now."
	// renameMsgStuckOther answers a NEW rename of a server whose previous one
	// is held (final review M5, the M9 class): the held one is finished or
	// undone for the owner by the settler, so the answer must not ask them to
	// retry it — only say when a new one is possible.
	renameMsgStuckOther = "The rename to %s is still being finished or undone for you. You can rename again once it's done."
	// renameMsgNameBusy answers a name another operation holds right now (a
	// move, or a held rename INTO it that the settler may still finish — then
	// the name is taken, and "try again in a minute" would have promised
	// something the retry cannot keep; final review M5). CreateServer answers
	// the same for the same latch.
	renameMsgNameBusy = "That name is in use by another operation right now. Pick a different name."
	// renameMsgBackupRunning: another operation holds the per-server guard —
	// a snapshot, a restore or, since R-N4 B2, a world change — and the node
	// step would move the dirs it is reading and writing (final review I2).
	renameMsgBackupRunning = "A backup, restore or world change is running. Rename when it finishes."
	// renameMsgRowChanged: the row the gates read changed before the latch
	// was taken (final review M4); nothing was touched.
	renameMsgRowChanged = "The server changed while the rename was starting. Nothing was changed. Try again."
)

// RenameLatch is the in-flight set (*servermove.Inflight satisfies it).
type RenameLatch interface {
	Begin(serverID string) bool
	End(serverID string)
}

// stuckRename is one incomplete rename (ruling R4): both ids stay in the
// latch until a retry of the same pair reaches a definitive outcome.
type stuckRename struct {
	newID string
	// srv is the row as it was before the rename. A retry whose commit turns
	// out to have landed can no longer read it under the old id.
	srv store.Server
	// busy: a retry is running it right now; a second retry is refused, so the
	// two can never End a latch the other still needs.
	busy bool
	// restored: recorded from an intent at boot. Its cache was loaded from the
	// database, so "the cache is already keyed at the new id" says nothing
	// about whether the rename row was written (fix round 1, M2).
	restored bool
	// passes counts settler passes that left the pair held; alerted is set
	// once the operator alert went out; lastDetail is the last reason it
	// stayed held (fix round 1, M6).
	passes     int
	alerted    bool
	lastDetail string
}

// renameMode says who runs an attempt, which decides what a held pair's
// database settle leads to.
type renameMode int

const (
	// renameFresh: a new rename from the request.
	renameFresh renameMode = iota
	// renameResume: the owner retries a held pair. The database is settled
	// first; if the commit did not land, the rename is carried FORWARD.
	renameResume
	// renameSettle: the settler (SettleHeldRenames). The database is settled
	// the same way; if the commit did not land, the rename is carried BACK.
	// It writes no audit row for a pair that stays held (it runs every
	// RenameSettleInterval) and signs what it does as the system.
	renameSettle
)

func (m renameMode) String() string {
	switch m {
	case renameResume:
		return "the retry"
	case renameSettle:
		return "the settler"
	default:
		return "the attempt"
	}
}

// actor is the audit user of an attempt: the settler acts on its own.
func (m renameMode) actor(ctx context.Context) string {
	if m == renameSettle {
		return reservedSystemUserID
	}
	return callerUser(ctx)
}

// renameOutcome says what one attempt left behind.
type renameOutcome int

const (
	// renameDone: definitive — renamed, or failed with the node confirmed at
	// the old name and the database untouched. Both latches are released.
	renameDone renameOutcome = iota
	// renameHeld: incomplete — the node or the database is in a state nobody
	// could confirm. Both latches stay held (ruling R4).
	renameHeld
)

func (s *Service) SetRenameLatch(l RenameLatch)        { s.renameLatch = l }
func (s *Service) SetServerRenameOwnerEnabled(on bool) { s.renameOwnerEnabled = on }

// canOwnerRename reports whether the caller may rename an accountID-owned
// server right now, as far as ROLE and the owner flag go (fix round 1 item
// 2, spec §8): a platform admin always can; otherwise only while
// serverRenameOwnerEnabled is on, AND only an owner-ranked member of the
// account. RenameServer's own gates and GetServer's rename_available both
// call this — a single source, so they can never disagree.
//
// Deliberately NOT the whole story: cooldown, server state (hibernated) and
// network membership are RenameServer's OTHER gates, not this one — the
// panel shows those reasons separately, from other fields it already has
// (next_rename_at, state, network_id), not by inventing a second boolean
// here that would have to explain itself.
func (s *Service) canOwnerRename(ctx context.Context, accountID string) bool {
	if s.isPlatformAdmin(ctx) {
		return true
	}
	return s.renameOwnerEnabled && s.requireMemberOf(ctx, accountID, "owner") == nil
}

// LookupServerName answers "can I have this name?" for the rename field, and
// "where did this old name go?" for the panel's old-URL redirect — the second
// ONLY to a caller who can see the server holding it (hard rule 7).
func (s *Service) LookupServerName(ctx context.Context, r *pb.LookupServerNameRequest) (*pb.LookupServerNameResponse, error) {
	if _, err := requireCaller(ctx); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(r.Name)
	// Reserved first: files.ValidateServerID refuses "cluster", a reserved name
	// that is a well-formed label, and the answer for it is "reserved".
	switch {
	case IsReservedLabel(name):
		return &pb.LookupServerNameResponse{Reason: "reserved"}, nil
	case !ValidLabel(name) || files.ValidateServerID(name) != nil:
		return &pb.LookupServerNameResponse{Reason: "invalid"}, nil
	}
	if s.names == nil {
		return nil, status.Error(codes.Internal, "renaming is not configured")
	}
	owner, kind, _, err := s.names.LookupName(ctx, name)
	if err != nil {
		log.Printf("LookupServerName %q: %v", name, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	switch {
	case kind == "":
		return &pb.LookupServerNameResponse{Available: true}, nil
	case kind == "hold":
		// "held" only together with the holder's id, to a caller who can see
		// the holder; everyone else learns exactly what creating the name
		// would tell them — "taken" (spec §8, final review M5: "held" alone
		// already said "this was a server's name and was renamed away").
		if _, err := s.ownServer(ctx, owner); err == nil {
			return &pb.LookupServerNameResponse{Reason: "held", RedirectId: owner}, nil
		}
		return &pb.LookupServerNameResponse{Reason: "taken"}, nil
	default:
		return &pb.LookupServerNameResponse{Reason: "taken"}, nil
	}
}

// enrichPreviousNames fills previous_names and the rename preview — GetServer
// only, like the move projection: it costs a query and only the settings pane
// shows it. The preview dates are what a rename NOW would produce, so the
// panel never computes a date from a duration it would have to know.
func (s *Service) enrichPreviousNames(ctx context.Context, out *pb.Server, srv store.Server) {
	now := time.Now()
	out.RenameHoldUntil = now.Add(nameHoldDuration).UTC().Format(time.RFC3339)
	out.RenameNextIfNow = now.Add(renameCooldown).UTC().Format(time.RFC3339)
	out.RenameAvailable = s.canOwnerRename(ctx, srv.AccountID)
	if s.names == nil {
		return
	}
	holds, err := s.names.ListLiveNameHolds(ctx, srv.ID)
	if err != nil {
		log.Printf("GetServer %s: previous names: %v", srv.ID, err)
		return
	}
	for _, h := range holds {
		out.PreviousNames = append(out.PreviousNames, &pb.PreviousName{Name: h.Name, ExpiresAt: h.ExpiresAt.UTC().Format(time.RFC3339)})
	}
}

// RenameServer renames a sleeping server in place (ADR-0083, spec §5).
//
// Gates run on the request; everything after them runs on a context the
// request cannot cancel. Order: the node step (reversible, idempotent), then
// ONE transaction — the commit point — then the cache re-key, DNS and audit.
// A commit failure reverses the node; an errored commit is settled by
// re-reading the namespace (3 attempts, ruling R3).
//
// The latch (the move tracker) holds both ids for the whole operation. When
// the outcome is definitive both are released. When it is not — the node
// could not be put back, or the commit's outcome could not be read — both stay
// held and the pair is recorded in renameStuck (ruling R4): a wake of the old
// id would otherwise find no mc_<old> and reprovision a fresh port with an
// empty world. Only a retry of the SAME pair may pass the held latch; it
// settles the database first, then resumes.
//
// The held record has a durable half (Task 16b): the pair's intent is written
// to server_rename_intents after both latches are taken and BEFORE the node
// step, and deleted on a definitive outcome. A control-plane restart —
// planned or a crash mid-operation — therefore cannot release a pair whose
// node and database may disagree: main latches every intent before the first
// reconcile (LatchRenameIntents), RestoreHeldRenames records them as held,
// and SettleHeldRenames finishes or undoes every held pair on its own.
func (s *Service) RenameServer(ctx context.Context, r *pb.RenameServerRequest) (*pb.Server, error) {
	newID := strings.TrimSpace(r.NewName)
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		held, ok := s.landedStuckRename(ctx, r.Id, newID, err)
		if !ok {
			return nil, err
		}
		srv = held
	}
	admin := s.isPlatformAdmin(ctx)
	if !admin {
		if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
			return nil, err
		}
	}
	stuckTo, stuck := s.renameStuckTarget(srv.ID)
	resuming := stuck && stuckTo == newID
	// unfinished: a rename of this server is unfinished right now — recorded
	// (renameStuck, keyed by the old id), restored at boot but not yet
	// recorded (renameUnrecorded, Task 16b parked minor), or holding either id
	// of its pair (the row may already live under the new id). s.renaming
	// covers all three, on both ids; read before this attempt marks anything.
	unfinished := stuck || s.renaming(srv.ID)
	// refuse answers a refusal that touches nothing. Its audit row,
	// server.rename_refused, tells the owner "the server kept its name and
	// nothing was changed" — true only while no rename of this server is held.
	// While one is, the node or the database may already carry the new name,
	// so a held server's refusals are logged, not audited (Task 16 fix M2).
	refuse := func(detail string, err error) (*pb.Server, error) {
		if unfinished {
			log.Printf("RenameServer: %s (a rename of it is unfinished) refused: %s", srv.ID, detail)
			return nil, err
		}
		s.auditRename(ctx, srv.ID, srv.AccountID, auditActionRenameRefused, detail)
		return nil, err
	}
	if stuck && !resuming {
		return refuse(fmt.Sprintf("-> %s refused: the rename to %s is unfinished", newID, stuckTo),
			status.Errorf(codes.FailedPrecondition, renameMsgStuckOther, stuckTo))
	}
	// Finishing a held rename is recovery, not a new rename: neither the owner
	// flag (fix M3) nor the cooldown below applies to it. The membership half
	// of canOwnerRename was already enforced above (the requireMemberOf call
	// for !admin); this re-check is intentionally redundant with it — going
	// through canOwnerRename here, rather than restating "!s.renameOwnerEnabled"
	// inline, is what keeps this gate and rename_available's from ever
	// disagreeing (fix round 1 item 2).
	if !resuming && !s.canOwnerRename(ctx, srv.AccountID) {
		return refuse("owner renames are switched off", status.Error(codes.FailedPrecondition, "Renaming servers isn't available yet."))
	}
	now := s.now()
	switch {
	case newID == srv.ID:
		return refuse("same name", status.Error(codes.InvalidArgument, "That's already this server's name."))
	case IsReservedLabel(newID):
		// Before the well-formedness check: files.ValidateServerID refuses
		// "cluster", which is reserved but a well-formed label.
		return refuse(fmt.Sprintf("reserved name %q", newID), status.Error(codes.InvalidArgument, "That name is reserved. Pick another."))
	case !ValidLabel(newID) || files.ValidateServerID(newID) != nil:
		return refuse(fmt.Sprintf("invalid name %q", newID), status.Error(codes.InvalidArgument, serverNameRule))
	case srv.State != "hibernated":
		return refuse("not hibernated (state="+srv.State+")", status.Error(codes.FailedPrecondition, "Stop the server to rename it."))
	case srv.NetworkID != "" || srv.NetworkPort != 0:
		return refuse("server is in a network", status.Error(codes.FailedPrecondition, "Servers in a network can't be renamed yet."))
	}
	// A resumed rename already passed the cooldown on its first attempt.
	if !admin && !resuming && srv.RenamedAt != nil {
		if next := srv.RenamedAt.Add(renameCooldown); now.Before(next) {
			return refuse("within the rename cooldown", status.Errorf(codes.FailedPrecondition, "You can rename this server again on %s.", next.UTC().Format("Jan 2, 2006")))
		}
	}
	if s.names == nil || s.renameLatch == nil || s.router == nil {
		log.Printf("RenameServer: not configured (names=%v latch=%v router=%v)", s.names != nil, s.renameLatch != nil, s.router != nil)
		return nil, status.Error(codes.Internal, "renaming is not configured")
	}
	// Another server's hold refuses even once expired: only the sweep frees it
	// (spec §4). Skipped on a resume: there the commit itself decides, and a
	// resumed rename whose commit landed would find its own new primary here
	// and refuse itself forever. Fails CLOSED (fix M4): an unreadable name
	// store refuses here, before the node is touched, rather than pressing on
	// to a node step the commit may then have to undo.
	if !resuming {
		owner, kind, _, err := s.names.LookupName(ctx, newID)
		if err != nil {
			log.Printf("RenameServer: %s -> %s: name check: %v", srv.ID, newID, err)
			return refuse(fmt.Sprintf("name check for %q failed: %v", newID, err), status.Error(codes.Unavailable, "Couldn't check the name right now. Try again."))
		}
		if kind == "primary" || (kind == "hold" && owner != srv.ID) {
			return refuse(fmt.Sprintf("name %q taken", newID), status.Error(codes.AlreadyExists, "That name is taken."))
		}
	}
	var held stuckRename
	if resuming {
		var ok bool
		if held, ok = s.claimStuckRename(srv.ID, newID); !ok {
			return refuse("a retry of this rename is already running", status.Error(codes.FailedPrecondition, renameMsgBusy))
		}
	} else {
		if !s.renameLatch.Begin(srv.ID) {
			return refuse("a move or rename is in flight", status.Error(codes.FailedPrecondition, renameMsgBusy))
		}
		// M5 fix round 1, item 3 (the opening edge): mark srv.ID immediately
		// after its OWN Begin succeeds, BEFORE the second Begin runs. Between
		// this line and the second Begin below, srv.ID is already latched
		// (s.moves.Moving would read true) but not yet in renameStuck — a
		// concurrent GetServer(srv.ID) must already read Renaming=true here,
		// not only once both ids are latched.
		s.markRenaming(srv.ID)
		if !s.renameLatch.Begin(newID) {
			s.unmarkRenaming(srv.ID)
			s.renameLatch.End(srv.ID)
			return refuse("the target name is mid-operation", status.Error(codes.FailedPrecondition, renameMsgNameBusy))
		}
		s.markRenaming(newID)
		// abort ends a fresh attempt that has touched nothing yet: both
		// latches released, the refusal audited as such.
		abort := func(detail string, err error) (*pb.Server, error) {
			s.unmarkRenaming(srv.ID, newID)
			s.renameLatch.End(srv.ID)
			s.renameLatch.End(newID)
			return refuse(detail, err)
		}
		// I2 (final review): a snapshot, restore or world change of this
		// server holds the per-server guard, and the node step would move the
		// very dirs it reads and writes. Refuse instead of waiting; hold the
		// guard for the whole attempt so none starts meanwhile (released when
		// this returns, after runRenameLocked has settled the latch).
		releaseOps, ok := s.ops.TryAcquire(srv.ID)
		if !ok {
			// The reason is audit detail the owner reads in Activity.
			return abort("a backup, restore or world change is running", status.Error(codes.FailedPrecondition, renameMsgBackupRunning))
		}
		defer releaseOps()
		// M4 (final review): the gates read the row before the latch existed;
		// a start, a move, a transfer or a network attach may have landed in
		// between. Read it again now that nothing else can start or move it.
		fresh, detail, err := s.recheckRenameRow(ctx, srv)
		if err != nil {
			return abort(detail, err)
		}
		srv = fresh
		// The durable half of the latch, before anything is touched: from here
		// on a restart restores the pair as held instead of forgetting it.
		if err := s.recordRenameIntent(ctx, srv, newID); err != nil {
			log.Printf("RenameServer: %s -> %s: record intent: %v", srv.ID, newID, err)
			return abort(fmt.Sprintf("-> %s: the rename intent could not be recorded: %v", newID, err), status.Error(codes.Unavailable, "Couldn't start the rename right now. Nothing was changed. Try again."))
		}
	}

	mode := renameFresh
	if resuming {
		mode = renameResume
	}
	opCtx := context.WithoutCancel(ctx)
	renamed, err := s.runRenameLocked(opCtx, srv, newID, now, mode, held)
	if err != nil {
		return nil, err
	}
	// Built after the latch is settled: the answer must not report the server
	// as moving.
	return s.renameResponse(opCtx, renamed), nil
}

// runRenameLocked takes both ids' controller locks in sorted order (a
// concurrent reverse rename cannot deadlock against this one), runs the
// attempt, and settles the latch. The settle is deferred (Task 16 fix M6): a
// panic inside the locked body must neither release a pair whose node may be
// half-way nor leave a resumed record claimed forever — once the body starts,
// the outcome is "held" until renameLocked returns something else.
//
// held is the pair's held record for a resume or a settle (zero for a fresh
// attempt): its srv carries the node and account the intent was written with.
func (s *Service) runRenameLocked(ctx context.Context, srv store.Server, newID string, now time.Time, mode renameMode, held stuckRename) (renamed store.Server, err error) {
	first, second := srv.ID, newID
	if second < first {
		first, second = second, first
	}
	// If the locked body never runs, nothing happened: a fresh attempt
	// releases, a held pair (resume, settle) stays as held as it was.
	outcome := renameDone
	if mode != renameFresh {
		outcome = renameHeld
	}
	defer func() { s.settleRename(srv, newID, outcome) }()
	err = s.ctl.WithServerLock(first, func() error {
		return s.ctl.WithServerLock(second, func() error {
			outcome = renameHeld
			var err error
			renamed, outcome, err = s.renameLocked(ctx, srv, newID, now, mode, held)
			return err
		})
	})
	return renamed, err
}

// renameLocked runs under both ids' controller locks. On the control node
// those locks also keep the local reconciler — TryLock on the same locks —
// away from both ids until the cache is re-keyed (spec §6).
//
// A held pair (resume or settle) takes the SAME database settle — one
// implementation for the owner's retry and the settler: the blocking read,
// then the committed check. Only what "not committed" leads to differs: the
// retry carries the rename forward, the settler carries it back.
//
// Between the two, before ANY node call: a pair whose commit did not land is
// acted on only while its intent still describes the database
// (staleRenameIntent) — otherwise it is dropped untouched (fix round 1, I1).
func (s *Service) renameLocked(ctx context.Context, srv store.Server, newID string, now time.Time, mode renameMode, held stuckRename) (store.Server, renameOutcome, error) {
	if mode != renameFresh {
		// A held rename may have committed after all. Settle the database
		// FIRST: reversing the node under a landed commit would put the files
		// back at the old name while the database says the new one.
		committed, known := s.renameCommitted(srv.ID, newID)
		switch {
		case !known:
			return s.holdIncomplete(ctx, srv, srv.ID, fmt.Sprintf("-> %s: %s: the commit outcome is still unreadable", newID, mode), renameMsgIncomplete, mode)
		case committed:
			return s.adoptLandedRename(ctx, srv, newID, mode.String()+" found the earlier commit landed", mode, held.restored)
		}
		reason, err := s.staleRenameIntent(srv.ID, newID, held.srv)
		switch {
		case err != nil:
			return s.holdIncomplete(ctx, srv, srv.ID, fmt.Sprintf("-> %s: %s: the server rows could not be read (%v)", newID, mode, err), renameMsgIncomplete, mode)
		case reason != "":
			return s.dropStaleRename(srv.ID, newID, held.srv.NodeID, reason, mode)
		}
		if mode == renameSettle {
			return s.undoHeldRename(ctx, srv, newID)
		}
	}
	if err := s.renameOnNode(ctx, srv.NodeID, srv.ID, newID); err != nil {
		return s.nodeStepFailed(ctx, srv, newID, err, mode)
	}

	newHostname := s.renamedHostname(srv, newID)
	commitCtx, cancelCommit := context.WithTimeout(ctx, renameCommitTimeout)
	// The alias list is NOT built here from srv: the store builds it from the
	// row it locks inside the commit (store.RenamedAliases), so a hold the
	// sweep released since srv was read cannot be written back (final review
	// C1).
	renamed, err := s.cache.RenameServer(commitCtx, store.RenameParams{
		OldID: srv.ID, NewID: newID,
		NewHostname: newHostname,
		HoldUntil:   now.Add(nameHoldDuration),
		Now:         now,
	})
	cancelCommit()
	if err != nil {
		return s.commitFailed(ctx, srv, newID, err, mode, held.restored)
	}
	s.finishRenamed(ctx, srv, newID, newHostname, mode)
	return renamed, renameDone, nil
}

// nodeRefusedUntouched reports whether a node-step error is one that is only
// ever returned before anything was touched: no node registered under that id
// (the router called nothing), an agent that predates the RPC
// (Unimplemented), or provision.Rename's pre-checks — Running, Staging,
// NotFound and Conflict are raised nowhere else, on either leg, and the agent
// carries the forward sentinel through its own rollback unchanged.
// ErrRenameConflictMidway is deliberately NOT here: provision.Rename's moveDir
// raises it after the container may already have been renamed (Task 16b item
// 6 split it from the pre-check Conflict, which used to be held too).
//
// This is the ruling-R2 refinement: on a real leg the reverse of such a
// refusal refuses too (the pre-checks are symmetric — a running mc_old, a
// staging dir of either id, nothing under either id), so "reverse returned
// nil" alone would turn every plain refusal into a held, frozen server.
func nodeRefusedUntouched(err error) bool {
	return errors.Is(err, cluster.ErrUnknownNode) ||
		errors.Is(err, cluster.ErrRenameUnsupported) ||
		errors.Is(err, lifecycle.ErrRenameRunning) ||
		errors.Is(err, lifecycle.ErrRenameStaging) ||
		errors.Is(err, lifecycle.ErrRenameNotFound) ||
		errors.Is(err, lifecycle.ErrRenameConflict)
}

// nodeStepFailed handles a node-step error (rulings R1, R2). The reverse is
// always attempted — the local leg has no rollback of its own, and a remote
// call that timed out may have completed on the agent. The node counts as
// back at the old name only if the reverse returned nil, or the forward error
// proves the forward touched nothing (and this is a first attempt: a resumed
// one may find the node already at the new name from before).
func (s *Service) nodeStepFailed(ctx context.Context, srv store.Server, newID string, err error, mode renameMode) (store.Server, renameOutcome, error) {
	resuming := mode != renameFresh
	rerr := s.reverseNodeRename(ctx, srv, newID)
	reverse := "reverse ok"
	if rerr != nil {
		reverse = "reverse failed: " + rerr.Error()
	}
	if rerr != nil && (resuming || !nodeRefusedUntouched(err)) {
		detail := fmt.Sprintf("-> %s: node step on %s failed (%v); %s", newID, srv.NodeID, err, reverse)
		msg := renameMsgIncomplete
		if errors.Is(err, lifecycle.ErrRenameConflict) || errors.Is(err, lifecycle.ErrRenameConflictMidway) {
			msg = renameMsgConflictHeld
		}
		return s.holdIncomplete(ctx, srv, srv.ID, detail, msg, mode)
	}
	detail := fmt.Sprintf("-> %s: node %s refused (%v); %s", newID, srv.NodeID, err, reverse)
	var answer error
	switch {
	case errors.Is(err, cluster.ErrRenameUnsupported):
		detail = "node " + srv.NodeID + " predates renames; " + detail
		answer = status.Error(codes.FailedPrecondition, "This server's machine hasn't been updated for renames yet. Try again later.")
	case errors.Is(err, lifecycle.ErrRenameRunning):
		detail = "the node reports the server running although the database says hibernated; " + detail
		answer = status.Error(codes.FailedPrecondition, "The server is still running on its machine. Stop it and try again.")
	case errors.Is(err, lifecycle.ErrRenameStaging):
		answer = status.Error(codes.FailedPrecondition, "The server's files are busy (a restore or import is running). Try again when it finishes.")
	case errors.Is(err, lifecycle.ErrRenameConflict), errors.Is(err, lifecycle.ErrRenameConflictMidway):
		detail = "leftover files of a previous operation under the new name; " + detail
		answer = status.Error(codes.FailedPrecondition, "This server's machine already holds files under that name. Contact support.")
	case errors.Is(err, lifecycle.ErrRenameNotFound):
		detail = "nothing of this server on its node; " + detail
		answer = status.Error(codes.Internal, "This server's files weren't found on its machine. Contact support.")
	default:
		log.Printf("RenameServer: node step %s %s -> %s: %v (%s)", srv.NodeID, srv.ID, newID, err, reverse)
		answer = status.Error(codes.Internal, "The rename could not start. Nothing was changed. Try again.")
	}
	s.auditRename(ctx, srv.ID, srv.AccountID, auditActionRenameRefused, detail)
	return store.Server{}, renameDone, answer
}

// commitFailed handles an errored commit. It settles whether the commit landed
// first: ErrNameTaken on a first attempt is known not to have landed (the
// store returns it only from inside the transaction it then rolls back, and no
// earlier attempt of the pair exists); any other error — and any error on a
// resume, where an earlier attempt may have landed — is read back (R3).
func (s *Service) commitFailed(ctx context.Context, srv store.Server, newID string, err error, mode renameMode, restored bool) (store.Server, renameOutcome, error) {
	committed, known := false, true
	if mode != renameFresh || !errors.Is(err, store.ErrNameTaken) {
		committed, known = s.renameCommitted(srv.ID, newID)
	}
	switch {
	case known && committed:
		log.Printf("RenameServer: %s -> %s: commit reported %v but the database shows it landed", srv.ID, newID, err)
		return s.adoptLandedRename(ctx, srv, newID, fmt.Sprintf("the commit reported %v", err), mode, restored)
	case !known:
		// Neither outcome can be proven: the node stays where it is (at the new
		// name) and both ids stay latched; a retry of the pair settles it.
		return s.holdIncomplete(ctx, srv, srv.ID, fmt.Sprintf("-> %s: commit outcome unknown (%v); the node is left at the new name", newID, err), renameMsgIncomplete, mode)
	}
	if rerr := s.reverseNodeRename(ctx, srv, newID); rerr != nil {
		return s.holdIncomplete(ctx, srv, srv.ID, fmt.Sprintf("-> %s: commit failed (%v) and the node could not be reversed (%v)", newID, err, rerr), renameMsgIncomplete, mode)
	}
	if errors.Is(err, store.ErrNameTaken) {
		s.auditRename(ctx, srv.ID, srv.AccountID, auditActionRenameRefused, fmt.Sprintf("name %q taken at commit; node reversed", newID))
		return store.Server{}, renameDone, status.Error(codes.AlreadyExists, "That name is taken.")
	}
	log.Printf("RenameServer: %s -> %s: commit failed, node reversed: %v", srv.ID, newID, err)
	s.auditRename(ctx, srv.ID, srv.AccountID, auditActionRenameRefused, fmt.Sprintf("-> %s: commit failed (%v); node reversed", newID, err))
	return store.Server{}, renameDone, status.Error(codes.Internal, "The rename failed and was rolled back, so nothing changed. Try again.")
}

// adoptLandedRename finishes a rename whose commit landed although the call
// that made it errored (ruling R5): the cache still holds the old id, so it is
// re-keyed from the database; then DNS and audit as on success. The node is
// NOT touched — it is already at the new name (the commit only ever runs after
// the node step succeeded).
//
// When THIS process's cache was already keyed at newID (and the record was not
// restored at boot, where the cache comes from the database regardless), the
// pair was re-keyed here before — by the rename's own success path, which
// wrote the rename row then. Re-adopting such a leftover repeats the
// idempotent DNS write but not the audit row (fix round 1, M2).
func (s *Service) adoptLandedRename(ctx context.Context, srv store.Server, newID, why string, mode renameMode, restored bool) (store.Server, renameOutcome, error) {
	adoptCtx, cancel := context.WithTimeout(ctx, renameCommitTimeout)
	renamed, alreadyKeyed, err := s.cache.AdoptRename(adoptCtx, srv.ID, newID)
	cancel()
	if err != nil {
		return s.holdIncomplete(ctx, srv, newID, fmt.Sprintf("%s -> %s: the commit landed (%s) but the cache could not adopt it: %v", srv.ID, newID, why, err), renameMsgIncomplete, mode)
	}
	newHostname := renamed.Hostname
	if newHostname == "" {
		newHostname = s.renamedHostname(srv, newID)
	}
	if alreadyKeyed && !restored {
		log.Printf("RenameServer: %s -> %s: %s; the cache was already keyed at %s — adopted again without a second rename row", srv.ID, newID, why, newID)
		s.repointRenameDNS(ctx, srv, newID, newHostname)
		return renamed, renameDone, nil
	}
	s.finishRenamed(ctx, srv, newID, newHostname, mode)
	return renamed, renameDone, nil
}

// finishRenamed runs after a landed commit: DNS (best-effort) and the audit
// row under the new id.
func (s *Service) finishRenamed(ctx context.Context, srv store.Server, newID, newHostname string, mode renameMode) {
	s.repointRenameDNS(ctx, srv, newID, newHostname)
	s.auditRenameBy(ctx, mode.actor(ctx), newID, srv.AccountID, auditActionRename, srv.ID+" -> "+newID)
}

// holdIncomplete answers an incomplete rename (ruling R4): the caller keeps
// both latches, the audit says what is unconfirmed. The settler's holds are
// logged only: it runs every RenameSettleInterval, and the owner already has
// the incomplete row from the attempt that left the pair held.
func (s *Service) holdIncomplete(ctx context.Context, srv store.Server, auditID, detail, msg string, mode renameMode) (store.Server, renameOutcome, error) {
	log.Printf("RenameServer: %s INCOMPLETE, both ids stay latched: %s", srv.ID, detail)
	if mode != renameSettle {
		s.auditRename(ctx, auditID, srv.AccountID, auditActionRenameIncomplete, detail)
	}
	s.renameStuckMu.Lock()
	if rec, ok := s.renameStuck[srv.ID]; ok {
		rec.lastDetail = detail
	}
	s.renameStuckMu.Unlock()
	return store.Server{}, renameHeld, status.Error(codes.Internal, msg)
}

// recheckRenameRow re-reads srv's row after both latches were taken (final
// review M4) and returns it, or the refusal (with its audit detail) when a
// gate it passed no longer holds: gone, unreadable, no longer hibernated, in
// a network, on another node, or of another account. The latch now keeps
// starts, wakes and moves off the id, so what this read sees is what the
// node step and the commit act on.
func (s *Service) recheckRenameRow(ctx context.Context, srv store.Server) (store.Server, string, error) {
	rctx, cancel := context.WithTimeout(ctx, renameIntentTimeout)
	defer cancel()
	fresh, found, err := s.names.FindServer(rctx, srv.ID)
	switch {
	case err != nil:
		log.Printf("RenameServer: %s: re-read after latching: %v", srv.ID, err)
		return store.Server{}, fmt.Sprintf("re-read after latching failed: %v", err), status.Error(codes.Unavailable, "Couldn't start the rename right now. Nothing was changed. Try again.")
	case !found:
		return store.Server{}, "the server was deleted before the rename started", status.Error(codes.NotFound, "server not found")
	case fresh.State != "hibernated":
		return store.Server{}, "not hibernated after latching (state=" + fresh.State + ")", status.Error(codes.FailedPrecondition, "Stop the server to rename it.")
	case fresh.NetworkID != "" || fresh.NetworkPort != 0:
		return store.Server{}, "joined a network before the rename started", status.Error(codes.FailedPrecondition, "Servers in a network can't be renamed yet.")
	case fresh.NodeID != srv.NodeID:
		return store.Server{}, fmt.Sprintf("node changed before the rename started (%s -> %s)", srv.NodeID, fresh.NodeID), status.Error(codes.FailedPrecondition, renameMsgRowChanged)
	case fresh.AccountID != srv.AccountID:
		return store.Server{}, "account changed before the rename started", status.Error(codes.FailedPrecondition, renameMsgRowChanged)
	}
	return fresh, "", nil
}

// staleRenameIntent reports why a held pair whose commit did NOT land no
// longer describes the database — "" when it still does (fix round 1, I1).
// pin is the held record's row: the node and account its intent was written
// with. Stale when:
//
//	(a) no server row under oldID — the server was deleted since;
//	(b) a row under newID on the intent's node — the commit did not land, so
//	    that row is somebody else's server, and "reversing" new -> old on that
//	    node would rename ITS files. A newID on another node is the
//	    legitimate name-race case (our files on the intent's node are still
//	    under newID) and is not stale;
//	(c) the oldID row is on another node than the intent's;
//	(d) the oldID row belongs to another account than the intent's.
//
// A failed read is an error, never "absent": the caller keeps the pair held.
func (s *Service) staleRenameIntent(oldID, newID string, pin store.Server) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), renameRereadTimeout)
	defer cancel()
	oldRow, oldFound, err := s.names.FindServer(ctx, oldID)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", oldID, err)
	}
	newRow, newFound, err := s.names.FindServer(ctx, newID)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", newID, err)
	}
	switch {
	case !oldFound:
		return fmt.Sprintf("(a) no server %s any more", oldID), nil
	case newFound && newRow.NodeID == pin.NodeID:
		return fmt.Sprintf("(b) %s is another server (account %s) on node %s", newID, newRow.AccountID, pin.NodeID), nil
	case oldRow.NodeID != pin.NodeID:
		return fmt.Sprintf("(c) %s is on node %s, the intent on node %s", oldID, oldRow.NodeID, pin.NodeID), nil
	case oldRow.AccountID != pin.AccountID:
		return fmt.Sprintf("(d) %s belongs to account %s, the intent to account %s", oldID, oldRow.AccountID, pin.AccountID), nil
	}
	return "", nil
}

// dropStaleRename ends a held pair whose intent the database has moved past:
// no node call, no owner audit row (whatever the server's feed shows, this
// pair did nothing to it), the intent deleted and both ids released by
// settleRename. A retry of such a pair is answered, not carried forward.
func (s *Service) dropStaleRename(oldID, newID, nodeID, reason string, mode renameMode) (store.Server, renameOutcome, error) {
	log.Printf("RenameServer: STALE intent %s -> %s on node %s dropped by %s WITHOUT touching the node: %s — both ids released", oldID, newID, nodeID, mode, reason)
	// The ops channel hears it too (Task 16b parked minor): the node was
	// left as it is on purpose, and if the rename had moved files there
	// before the database moved past it, only an operator can tidy them.
	if s.renameAlert != nil {
		s.renameAlert(fmt.Sprintf("Rename intent dropped: %s -> %s on node %s", oldID, newID, nodeID),
			fmt.Sprintf("%s found the intent no longer describes the database — %s. The node was NOT touched and both ids are released. If the node step had run, files may still sit under %s on %s.", mode, reason, newID, nodeID))
	}
	if mode == renameResume {
		return store.Server{}, renameDone, status.Error(codes.FailedPrecondition, "That rename is no longer pending. Start it again if you still want it.")
	}
	return store.Server{}, renameDone, nil
}

// undoHeldRename is the settler's answer to a held pair whose commit is known
// NOT to have landed: put the node back at the old name. Done only when the
// reverse returns nil; otherwise the pair stays held and the next pass tries
// again.
func (s *Service) undoHeldRename(ctx context.Context, srv store.Server, newID string) (store.Server, renameOutcome, error) {
	if err := s.reverseNodeRename(ctx, srv, newID); err != nil {
		return s.holdIncomplete(ctx, srv, srv.ID, fmt.Sprintf("-> %s: the settler: never committed, and node %s could not be put back (%v)", newID, srv.NodeID, err), renameMsgIncomplete, renameSettle)
	}
	log.Printf("RenameServer: %s -> %s never committed; the settler put node %s back — both ids released", srv.ID, newID, srv.NodeID)
	s.auditRenameBy(ctx, reservedSystemUserID, srv.ID, srv.AccountID, auditActionRenameRolledBack,
		fmt.Sprintf("-> %s: never committed; node %s put back at %s by the settler", newID, srv.NodeID, srv.ID))
	return store.Server{}, renameDone, nil
}

// renameOnNode is one node call on its own fresh renameNodeStepTimeout budget.
func (s *Service) renameOnNode(ctx context.Context, nodeID, fromID, toID string) error {
	callCtx, cancel := context.WithTimeout(ctx, renameNodeStepTimeout)
	defer cancel()
	return s.router.RenameServerOnNode(callCtx, nodeID, fromID, toID)
}

// reverseNodeRename undoes the node step (new -> old). Idempotent on the node,
// so calling it after a node step that never happened is harmless. Its budget
// is fresh: a forward that failed by running out of time must not hand the
// reverse an expired context.
func (s *Service) reverseNodeRename(ctx context.Context, srv store.Server, newID string) error {
	if err := s.renameOnNode(ctx, srv.NodeID, newID, srv.ID); err != nil {
		log.Printf("RenameServer: reverse node step %s %s -> %s: %v", srv.NodeID, newID, srv.ID, err)
		return err
	}
	return nil
}

// renameCommitted settles an errored commit by reading the namespace back
// (ruling R3): up to renameRereadAttempts reads, renameRereadBackoff apart,
// each on a FRESH context — 2026-09-20: MigrateServer reported "flip LANDED"
// after checking with the cancelled request context, and the flip had not
// landed. known=false means no read succeeded.
func (s *Service) renameCommitted(oldID, newID string) (committed, known bool) {
	wait := s.renameRereadWait
	if wait == nil {
		wait = time.Sleep
	}
	for attempt := 1; attempt <= renameRereadAttempts; attempt++ {
		if attempt > 1 {
			wait(renameRereadBackoff)
		}
		committed, err := s.readRenameCommitted(oldID, newID)
		if err == nil {
			return committed, true
		}
		log.Printf("RenameServer: re-read %s -> %s (attempt %d/%d): %v", oldID, newID, attempt, renameRereadAttempts, err)
	}
	return false, false
}

// readRenameCommitted proves the commit was THIS rename, not merely that
// newID is somebody's primary name: a CreateServer that won the name race
// also makes newID the primary of a server called newID, and adopting that
// row would hand the caller another account's server. The signature of our
// commit is the OLD name held BY the new id (store.RenameServer writes both in
// one transaction).
//
// It first waits out any transaction still key-locking the row under either
// id (Task 16 fix I4): a commit cut off by its timeout can still land after a
// plain read, which would have answered "not committed" — and a reverse on
// that answer would put the node at old under a database that says new. A
// settle that cannot finish inside the attempt's budget fails the attempt.
func (s *Service) readRenameCommitted(oldID, newID string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), renameRereadTimeout)
	defer cancel()
	for _, id := range []string{oldID, newID} {
		if err := s.names.WaitServerRowSettled(ctx, id); err != nil {
			return false, fmt.Errorf("settle %s: %w", id, err)
		}
	}
	owner, kind, _, err := s.names.LookupName(ctx, newID)
	if err != nil {
		return false, err
	}
	if kind != "primary" || owner != newID {
		return false, nil
	}
	holder, heldKind, _, err := s.names.LookupName(ctx, oldID)
	if err != nil {
		return false, err
	}
	return heldKind == "hold" && holder == newID, nil
}

// renamedHostname builds the new primary hostname the way CreateServer does.
func (s *Service) renamedHostname(srv store.Server, newID string) string {
	if s.regionlessEnabled {
		return PrimaryHostname(newID, s.domain)
	}
	if rest, ok := strings.CutPrefix(srv.Hostname, srv.ID+"."); ok {
		return newID + "." + rest
	}
	return newID
}

// repointRenameDNS writes the new primary and converts the old primary into an
// alias pin — ReconcileDNS would otherwise sweep it as an orphan of its own.
// Best-effort: ReconcileDNS converges both within its 15-minute tick.
func (s *Service) repointRenameDNS(ctx context.Context, srv store.Server, newID, newHostname string) {
	if s.dns == nil || !s.regionlessEnabled {
		return
	}
	ip := s.activeNodePublicIP(srv.NodeID)
	if ip == "" {
		return
	}
	if err := s.dns.UpsertA(ctx, newHostname, ip); err != nil {
		log.Printf("RenameServer: upsert %s -> %s: %v (ReconcileDNS will retry)", newHostname, ip, err)
	}
	if srv.Hostname == "" || strings.EqualFold(srv.Hostname, newHostname) {
		return
	}
	if err := s.dns.UpsertAWithComment(ctx, srv.Hostname, ip, clouddns.AliasPinComment); err != nil {
		log.Printf("RenameServer: pin held %s -> %s: %v (ReconcileDNS will retry)", srv.Hostname, ip, err)
	}
}

// renameResponse reads the renamed server back the way GetServer answers it.
// The rename has already happened: a failed read must not turn it into an
// error for the caller, so it falls back to the committed row.
func (s *Service) renameResponse(ctx context.Context, renamed store.Server) *pb.Server {
	readCtx, cancel := context.WithTimeout(ctx, renameCommitTimeout)
	defer cancel()
	out, err := s.GetServer(readCtx, &pb.GetServerRequest{Id: renamed.ID})
	if err != nil {
		log.Printf("RenameServer: read back %s: %v (answering from the committed row)", renamed.ID, err)
		return s.toPB(ctx, renamed)
	}
	return out
}

// auditRename writes a rename audit row on its own bounded context: the
// operation outlives the request, and so must its record.
func (s *Service) auditRename(ctx context.Context, serverID, accountID, action, detail string) {
	s.auditRenameBy(ctx, callerUser(ctx), serverID, accountID, action, detail)
}

// auditRenameBy is auditRename with an explicit acting user — the settler
// signs as reservedSystemUserID (it acts on no request).
func (s *Service) auditRenameBy(ctx context.Context, userID, serverID, accountID, action, detail string) {
	timeout := s.auditWriteTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	s.recordAuditWithUser(auditCtx, serverID, accountID, userID, action, detail)
}

// latched reports whether a move or a rename holds id in the in-flight set.
// main.go hands the SAME *servermove.Inflight to SetMoveWatcher and
// SetRenameLatch; both are consulted so neither wiring alone can open a gap.
func (s *Service) latched(id string) bool {
	if s.moves != nil && s.moves.Moving(id) {
		return true
	}
	if w, ok := s.renameLatch.(MoveWatcher); ok && w.Moving(id) {
		return true
	}
	return false
}

// renaming reports whether id is latched by a rename right now (M5, Task
// 17): a move and a rename share the SAME latch (RenameLatch == moveInflight
// in main.go), so Moving alone cannot tell the panel which operation actually
// holds an id. True from any of three sources: a fresh attempt in flight
// (renameInFlight, between the latch's Begin and settleRename — not yet
// stuck), an incomplete rename (renameStuck, ruling R4), or an intent
// restored at boot whose row could not be read yet (renameUnrecorded, Task
// 16b). Checked against BOTH ids of a record: the new id is latched exactly
// as long as the old one.
func (s *Service) renaming(id string) bool {
	s.renameStuckMu.Lock()
	defer s.renameStuckMu.Unlock()
	if s.renameInFlight[id] {
		return true
	}
	for oldID, rec := range s.renameStuck {
		if oldID == id || rec.newID == id {
			return true
		}
	}
	for _, in := range s.renameUnrecorded {
		if in.OldID == id || in.NewID == id {
			return true
		}
	}
	return false
}

// markRenaming marks ids as latched by a fresh rename attempt right now — the
// window between the latch's Begin and settleRename that renameStuck and
// renameUnrecorded do not cover on their own (a fresh attempt is not yet
// stuck). Guarded by renameStuckMu, the same mutex as renameStuck and
// renameUnrecorded (M5).
func (s *Service) markRenaming(ids ...string) {
	s.renameStuckMu.Lock()
	defer s.renameStuckMu.Unlock()
	if s.renameInFlight == nil {
		s.renameInFlight = map[string]bool{}
	}
	for _, id := range ids {
		s.renameInFlight[id] = true
	}
}

// unmarkRenaming is markRenaming's undo, for the two failure paths that end
// an attempt before it ever reaches runRenameLocked/settleRename (Begin
// succeeding on one id but not the other never marks in the first place, so
// only the recordRenameIntent failure path needs this).
func (s *Service) unmarkRenaming(ids ...string) {
	s.renameStuckMu.Lock()
	defer s.renameStuckMu.Unlock()
	for _, id := range ids {
		delete(s.renameInFlight, id)
	}
}

// renameStuckTarget reports the new id of an incomplete rename of oldID.
func (s *Service) renameStuckTarget(oldID string) (string, bool) {
	s.renameStuckMu.Lock()
	defer s.renameStuckMu.Unlock()
	if rec, ok := s.renameStuck[oldID]; ok {
		return rec.newID, true
	}
	return "", false
}

// claimStuckRename marks the incomplete rename oldID -> newID as being retried
// and returns a copy of its record; false when there is none or another retry
// already runs it.
func (s *Service) claimStuckRename(oldID, newID string) (stuckRename, bool) {
	s.renameStuckMu.Lock()
	defer s.renameStuckMu.Unlock()
	rec, ok := s.renameStuck[oldID]
	if !ok || rec.newID != newID || rec.busy {
		return stuckRename{}, false
	}
	rec.busy = true
	return *rec, true
}

// settleRename applies an attempt's outcome to the latch: a definitive one
// deletes the pair's intent, forgets any stuck record and releases both ids;
// an incomplete one records (or keeps) the pair with both ids still held, and
// keeps its intent.
//
// The intent goes BEFORE the latch: while an intent exists its pair is
// latched, so the settler — which only picks up intents it can latch itself —
// never mistakes a rename still finishing for a leftover.
func (s *Service) settleRename(srv store.Server, newID string, outcome renameOutcome) {
	if outcome == renameHeld {
		s.renameStuckMu.Lock()
		// M5: renameStuck (below) takes over covering this pair for
		// s.renaming — cleared in the SAME critical section, so a reader
		// never sees a window where neither map yet claims the id.
		delete(s.renameInFlight, srv.ID)
		delete(s.renameInFlight, newID)
		if s.renameStuck == nil {
			s.renameStuck = map[string]*stuckRename{}
		}
		// An existing record keeps its row (the node and account its intent
		// was written with), its restored flag and its alert bookkeeping; the
		// attempt only gives up its claim.
		if rec, ok := s.renameStuck[srv.ID]; ok && rec.newID == newID {
			rec.busy = false
		} else {
			s.renameStuck[srv.ID] = &stuckRename{newID: newID, srv: srv}
		}
		s.renameStuckMu.Unlock()
		return
	}
	s.forgetRenameIntent(srv.ID, newID)
	s.renameStuckMu.Lock()
	delete(s.renameStuck, srv.ID)
	delete(s.renameInFlight, srv.ID)
	delete(s.renameInFlight, newID)
	s.renameStuckMu.Unlock()
	s.renameLatch.End(srv.ID)
	s.renameLatch.End(newID)
}

// recordRenameIntent writes the pair's intent on a bounded context detached
// from the request (Task 16b).
func (s *Service) recordRenameIntent(ctx context.Context, srv store.Server, newID string) error {
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renameIntentTimeout)
	defer cancel()
	return s.names.InsertRenameIntent(ictx, srv.ID, newID, srv.NodeID, srv.AccountID)
}

// forgetRenameIntent deletes a settled pair's intent. Best-effort: a delete
// that fails leaves an intent nobody latches, which the next SettleHeldRenames
// pass picks up, latches and settles — for a settled pair that re-settle
// changes nothing on the node (the reverse and the adopt are both idempotent).
func (s *Service) forgetRenameIntent(oldID, newID string) {
	ctx, cancel := context.WithTimeout(context.Background(), renameIntentTimeout)
	defer cancel()
	if err := s.names.DeleteRenameIntent(ctx, oldID, newID); err != nil {
		log.Printf("RenameServer: %s -> %s settled, but its intent could not be deleted (%v) — the settler picks it up", oldID, newID, err)
	}
}

// landedStuckRename covers a retry of an incomplete rename whose commit had in
// fact landed: the row now lives under newID, so ownServer(oldID) is NotFound.
// Ownership is proven on the row under its new id (same account as before —
// a rename never changes it); the stuck record's copy of the old row carries
// the retry. Any other ownServer failure, or no matching record, stands.
func (s *Service) landedStuckRename(ctx context.Context, oldID, newID string, ownErr error) (store.Server, bool) {
	if status.Code(ownErr) != codes.NotFound {
		return store.Server{}, false
	}
	s.renameStuckMu.Lock()
	rec, ok := s.renameStuck[oldID]
	var before store.Server
	if ok && rec.newID == newID {
		before = rec.srv
	} else {
		ok = false
	}
	s.renameStuckMu.Unlock()
	if !ok {
		return store.Server{}, false
	}
	cur, err := s.ownServer(ctx, newID)
	if err != nil || cur.AccountID != before.AccountID {
		return store.Server{}, false
	}
	return before, true
}

// --- Task 16b: restart and settle -------------------------------------------

// LatchRenameIntents takes the latch for both ids of every intent. main runs
// it at boot, before the first reconcile and before anything accepts a join
// or a wake: until the settler has settled a pair, either id may name a
// container that is not where the database says (spec §5 "Удержание"). An id
// that is already latched stays latched — Begin on a set is idempotent.
func LatchRenameIntents(latch RenameLatch, intents []store.RenameIntent) {
	for _, in := range intents {
		latch.Begin(in.OldID)
		latch.Begin(in.NewID)
		log.Printf("HELD RENAME restored at boot: %s -> %s on node %s (started %s) — BOTH ids latched: no wake, start, reconcile, move or create of either until the settler finishes or undoes it",
			in.OldID, in.NewID, in.NodeID, in.StartedAt.UTC().Format(time.RFC3339))
	}
}

// RestoreHeldRenames records the intents main latched at boot as held
// renames, so an owner's retry of the same pair resumes it and
// SettleHeldRenames settles it. It does not take the latch again; an id main
// somehow did not latch is latched here, loudly — a held record without its
// latch is the one state that must never exist.
func (s *Service) RestoreHeldRenames(intents []store.RenameIntent) {
	if s.renameLatch == nil {
		log.Printf("RestoreHeldRenames: no rename latch wired — %d held rename(s) NOT restored", len(intents))
		return
	}
	for _, in := range intents {
		for _, id := range []string{in.OldID, in.NewID} {
			if !s.latched(id) {
				log.Printf("RestoreHeldRenames: %s (of %s -> %s) was not latched at boot — latching it now", id, in.OldID, in.NewID)
				s.renameLatch.Begin(id)
			}
		}
		s.restoreHeldRename(in)
	}
}

// restoreHeldRename records one latched intent on its own bounded context. A
// row that cannot be read leaves the pair latched and unrecorded; the settler
// retries the record every pass (fix round 1, M1) — never a record made up
// from a failed read, never a pair latched with nothing to settle it.
func (s *Service) restoreHeldRename(in store.RenameIntent) bool {
	ctx, cancel := context.WithTimeout(context.Background(), renameIntentTimeout)
	defer cancel()
	err := s.recordHeldRename(ctx, in, true)
	s.renameStuckMu.Lock()
	defer s.renameStuckMu.Unlock()
	if err != nil {
		log.Printf("RestoreHeldRenames: %s -> %s stays latched but unrecorded (%v) — the settler retries", in.OldID, in.NewID, err)
		if s.renameUnrecorded == nil {
			s.renameUnrecorded = map[string]store.RenameIntent{}
		}
		s.renameUnrecorded[in.OldID] = in
		return false
	}
	delete(s.renameUnrecorded, in.OldID)
	return true
}

// SettleHeldRenames finishes or undoes every held rename no retry is running
// right now (Task 16b). For each: claim it, take both sorted controller locks
// and settle the database exactly as an owner's retry does (renameLocked):
// committed → adopt (cache re-key, DNS, server.rename under the new id);
// known NOT committed → reverse the node, done only if the reverse returns
// nil (server.rename_rolled_back); an unreadable outcome or a failed reverse
// → still held, tried again next pass. A done pair's intent is deleted and
// both ids released (settleRename).
//
// It first picks up leftover intents — ones nobody latches, left by a
// definitive outcome whose intent delete failed — and settles them the same
// way.
func (s *Service) SettleHeldRenames(ctx context.Context) {
	if s.names == nil || s.renameLatch == nil || s.router == nil {
		return
	}
	s.renameStuckMu.Lock()
	unrecorded := make([]store.RenameIntent, 0, len(s.renameUnrecorded))
	for _, in := range s.renameUnrecorded {
		unrecorded = append(unrecorded, in)
	}
	s.renameStuckMu.Unlock()
	for _, in := range unrecorded {
		s.restoreHeldRename(in)
	}
	s.pickUpLeftoverIntents(ctx)
	s.renameStuckMu.Lock()
	held := make([]string, 0, len(s.renameStuck))
	for oldID := range s.renameStuck {
		held = append(held, oldID)
	}
	s.renameStuckMu.Unlock()
	slices.Sort(held)
	for _, oldID := range held {
		if ctx.Err() != nil {
			return
		}
		rec, ok := s.claimHeldRename(oldID)
		if !ok {
			continue // a retry runs it, or it settled meanwhile
		}
		_, _ = s.runRenameLocked(ctx, rec.srv, rec.newID, s.now(), renameSettle, rec)
		s.countHeldPass(oldID, rec.newID)
	}
}

// SetRenameAlert wires the operator alert for a pair that stays held (fix
// round 1, M6). main hands it the ops channel; nil sends nothing.
func (s *Service) SetRenameAlert(send func(subject, body string)) { s.renameAlert = send }

// countHeldPass records one settler pass that left oldID -> newID held and,
// on the renameHeldAlertPasses-th, sends ONE operator alert for the pair. A
// settled pair has no record, so its count starts over if it is ever held
// again.
func (s *Service) countHeldPass(oldID, newID string) {
	s.renameStuckMu.Lock()
	rec, ok := s.renameStuck[oldID]
	if !ok || rec.newID != newID {
		s.renameStuckMu.Unlock()
		return
	}
	rec.passes++
	if rec.passes < renameHeldAlertPasses || rec.alerted || s.renameAlert == nil {
		s.renameStuckMu.Unlock()
		return
	}
	rec.alerted = true
	subject := fmt.Sprintf("Rename held: %s -> %s on node %s", oldID, newID, rec.srv.NodeID)
	body := fmt.Sprintf("Still held after %d settler passes (one every %s): both %s and %s stay latched — no wake, start, move or create of either. Last error: %s. The settler keeps retrying; a conflict on the node or an unreachable node needs an operator.",
		rec.passes, RenameSettleInterval, oldID, newID, rec.lastDetail)
	send := s.renameAlert
	s.renameStuckMu.Unlock()
	send(subject, body)
}

// claimHeldRename claims the held record of oldID for the settler; false when
// there is none or a retry already runs it.
func (s *Service) claimHeldRename(oldID string) (stuckRename, bool) {
	s.renameStuckMu.Lock()
	defer s.renameStuckMu.Unlock()
	rec, ok := s.renameStuck[oldID]
	if !ok || rec.busy {
		return stuckRename{}, false
	}
	rec.busy = true
	return *rec, true
}

// pickUpLeftoverIntents latches and records every intent with no held record
// whose ids nobody latches. An intent whose ids ARE latched belongs to a
// rename in flight (it latches before it writes the intent and deletes the
// intent before it releases) and is left alone. The pair is re-read after the
// latch is taken: the rename that wrote it may have finished between the
// listing and the latch, and a finished rename must not be settled again.
func (s *Service) pickUpLeftoverIntents(ctx context.Context) {
	intents, err := s.listRenameIntents(ctx)
	if err != nil {
		log.Printf("SettleHeldRenames: list intents: %v", err)
		return
	}
	for _, in := range intents {
		if _, held := s.renameStuckTarget(in.OldID); held {
			continue
		}
		if !s.renameLatch.Begin(in.OldID) {
			continue
		}
		// M5 fix round 1, item 3: same opening edge as RenameServer's fresh
		// path — mark OldID right after its own Begin, before the second.
		s.markRenaming(in.OldID)
		if !s.renameLatch.Begin(in.NewID) {
			s.unmarkRenaming(in.OldID)
			s.renameLatch.End(in.OldID)
			continue
		}
		s.markRenaming(in.NewID)
		still, err := s.renameIntentRecorded(ctx, in)
		if err != nil || !still {
			if err != nil {
				log.Printf("SettleHeldRenames: re-read intent %s -> %s: %v", in.OldID, in.NewID, err)
			}
			s.unmarkRenaming(in.OldID, in.NewID)
			s.renameLatch.End(in.OldID)
			s.renameLatch.End(in.NewID)
			continue
		}
		if err := s.recordHeldRename(ctx, in, false); err != nil {
			log.Printf("SettleHeldRenames: leftover intent %s -> %s: %v — released, retried next pass", in.OldID, in.NewID, err)
			s.unmarkRenaming(in.OldID, in.NewID)
			s.renameLatch.End(in.OldID)
			s.renameLatch.End(in.NewID)
			continue
		}
		// recordHeldRename succeeded: the pair now lives in renameStuck, which
		// s.renaming already covers — unmark renameInFlight AFTER, mirroring
		// settleRename's ordering, so a reader never sees neither map claim
		// the id.
		s.unmarkRenaming(in.OldID, in.NewID)
		log.Printf("SettleHeldRenames: leftover intent %s -> %s on node %s (started %s) — latched and settled like a held rename",
			in.OldID, in.NewID, in.NodeID, in.StartedAt.UTC().Format(time.RFC3339))
	}
}

func (s *Service) listRenameIntents(ctx context.Context) ([]store.RenameIntent, error) {
	lctx, cancel := context.WithTimeout(ctx, renameIntentTimeout)
	defer cancel()
	return s.names.ListRenameIntents(lctx)
}

func (s *Service) renameIntentRecorded(ctx context.Context, want store.RenameIntent) (bool, error) {
	intents, err := s.listRenameIntents(ctx)
	if err != nil {
		return false, err
	}
	for _, in := range intents {
		if in.OldID == want.OldID && in.NewID == want.NewID {
			return true, nil
		}
	}
	return false, nil
}

// recordHeldRename adds a held record for an intent unless one exists. The
// caller holds both ids' latch. An unreadable row is an error: no record.
func (s *Service) recordHeldRename(ctx context.Context, in store.RenameIntent, restored bool) error {
	srv, err := s.heldRenameRow(ctx, in)
	if err != nil {
		return err
	}
	s.renameStuckMu.Lock()
	defer s.renameStuckMu.Unlock()
	if s.renameStuck == nil {
		s.renameStuck = map[string]*stuckRename{}
	}
	if _, ok := s.renameStuck[in.OldID]; ok {
		return nil
	}
	s.renameStuck[in.OldID] = &stuckRename{newID: in.NewID, srv: srv, restored: restored}
	return nil
}

// heldRenameRow rebuilds the pre-rename row a held record carries from what
// the database holds now, read with the not-found-aware FindServer. Not
// committed: the row under the old id. Committed: the row lives under the new
// id, and the old primary hostname is the held alias the commit added (the
// adopt path pins it in DNS). Neither: only the intent — the settle finds it
// stale. The node and account are ALWAYS the intent's: they are what the
// settle checks the rows against, and the node is where the node step ran —
// never retargeted from a row (fix round 1, deviation 4 reverted).
func (s *Service) heldRenameRow(ctx context.Context, in store.RenameIntent) (store.Server, error) {
	pin := func(srv store.Server) store.Server {
		srv.NodeID, srv.AccountID = in.NodeID, in.AccountID
		return srv
	}
	srv, ok, err := s.names.FindServer(ctx, in.OldID)
	if err != nil {
		return store.Server{}, fmt.Errorf("read %s: %w", in.OldID, err)
	}
	if ok {
		if srv.NodeID != in.NodeID || srv.AccountID != in.AccountID {
			log.Printf("RenameServer: held %s -> %s: the row says node %s account %s, the intent node %s account %s — the settle decides", in.OldID, in.NewID, srv.NodeID, srv.AccountID, in.NodeID, in.AccountID)
		}
		return pin(srv), nil
	}
	cur, ok, err := s.names.FindServer(ctx, in.NewID)
	if err != nil {
		return store.Server{}, fmt.Errorf("read %s: %w", in.NewID, err)
	}
	if ok {
		before := cur
		before.ID, before.Container = in.OldID, "mc_"+in.OldID
		before.Hostname = formerPrimaryHostname(cur, in.OldID)
		return pin(before), nil
	}
	return pin(store.Server{ID: in.OldID, Container: "mc_" + in.OldID}), nil
}

// formerPrimaryHostname finds oldID's held hostname among cur's aliases; ""
// when there is none (then ReconcileDNS converges the hold's record).
func formerPrimaryHostname(cur store.Server, oldID string) string {
	for _, a := range store.HeldHostnames(cur) {
		if label, _, _ := strings.Cut(a, "."); strings.EqualFold(label, oldID) {
			return a
		}
	}
	return ""
}
