package api

import (
	"context"
	"errors"
	"log"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
)

// snapshotOp is a world change that removes a server's files — reset world,
// delete world, world import — run the way a restore runs since R-N4 B7
// (ADR-0102 §5): its safety snapshot must fit in the server's backup space,
// which is decided before the answer; then, detached from the request and
// under the lifecycle lock, its preconditions are checked again, the server's
// current files are snapshotted ("Before …", kept 72 hours outside rotation)
// and only then is the change made. No snapshot, no change — except on a
// server with no data directory on its node, which has nothing to save. A
// change that outlives backupHandoffWait is answered DeadlineExceeded with
// stillRunning; its outcome is in the server's activity log either way.
type snapshotOp struct {
	serverID string
	// accountID is the account the activity-log lines are written for; empty
	// means the caller's. A route with no caller in its context — the world
	// import's, authorized by the panel — names the server's account.
	accountID string
	// reason is the snapshot's backup.Reason*: what it is taken before.
	reason string
	// audit is the operation's activity-log action on success. Its other
	// outcomes: audit+"_refused" — the snapshot failed, nothing was changed;
	// audit+"_failed" — it did not complete, with the reason;
	// audit+"_without_snapshot" — nothing to save, it went ahead.
	audit string
	// auditDetail is the success line's detail, read once change is done.
	auditDetail func() string
	// auditSuffix ends every activity-log line's detail: an admin's operation
	// on the owner's server says so, whatever its outcome.
	auditSuffix string
	// snapshotFailed is the answer, and the activity-log line, when the
	// snapshot fails.
	snapshotFailed string
	// stillRunning is the answer when the change outlives the handoff wait.
	stillRunning string
	// check runs under the lifecycle lock before the snapshot: the race-safe
	// authority on the operation's preconditions — the early checks before
	// the guard only spare the caller a wait.
	check func(ctx context.Context) error
	// change makes the change, under the lock, after the snapshot, with a
	// deadline of its own.
	change func(ctx context.Context) error
	// abandon, when set, releases what the operation prepared before it was
	// run — a world import's staged files — once it ends without its change
	// made: refused, failed, or its snapshot not taken. It runs before the
	// guard is let go, so nothing new is prepared under it meanwhile.
	abandon func(ctx context.Context)
}

// notTheServer marks a check's refusal of a server that is gone, or is not the
// one the operation was for (a server deleted and made again under its name):
// its activity-log line would land on a dead id or on another owner's server,
// so runAfterSnapshot writes none. It answers as the status it wraps.
type notTheServer struct{ err error }

func (e notTheServer) Error() string              { return e.err.Error() }
func (e notTheServer) Unwrap() error              { return e.err }
func (e notTheServer) GRPCStatus() *status.Status { return status.Convert(e.err) }

// runAfterSnapshot runs op detached from the request, holding the server's op
// guard until op is done; release is the guard claimDestructiveOp took for it,
// called when op ends. ctx is the request's: its values — the
// caller — carry into the detached work, its cancellation does not.
func (s *Service) runAfterSnapshot(ctx context.Context, release func(), op snapshotOp) error {
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.backupOpTimeout)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		defer release()
		// audited is set once the outcome is in the activity log, so the
		// failure line below does not repeat it.
		audited := false
		// Every audit context is made where it is used: a deadline anchored
		// earlier would already be spent by a long snapshot (see RestoreBackup).
		auditCtx := func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
		}
		record := func(ctx context.Context, action, detail string) {
			detail += op.auditSuffix
			if op.accountID != "" {
				s.recordAuditFor(ctx, op.serverID, op.accountID, action, detail)
				return
			}
			s.recordAudit(ctx, op.serverID, action, detail)
		}
		err := s.ctl.WithServerLock(op.serverID, func() error {
			if err := op.check(opCtx); err != nil {
				return err
			}
			if s.takesSnapshots() {
				if _, err := CreateAndRecordBackup(opCtx, s.router, s.backupStore, s.backupRetention, s.AutoBackupCap, op.serverID, backup.KindPreop, op.reason); err != nil {
					actx, cancelAudit := auditCtx()
					defer cancelAudit()
					if !snapshotHasNoData(err) {
						log.Printf("%s %s: safety snapshot: %v", op.audit, op.serverID, err)
						// "Try again" is no answer to a full node: a retry
						// meets the same disk.
						text := op.snapshotFailed
						if isLowDisk(err) {
							text = snapshotLowDiskText
						}
						record(actx, op.audit+"_refused", text)
						audited = true
						return status.Error(codes.FailedPrecondition, text)
					}
					log.Printf("%s %s: no data directory, nothing to snapshot; going ahead without one", op.audit, op.serverID)
					record(actx, op.audit+"_without_snapshot", "the server had no data directory on its node, so there was nothing to save first")
				}
			}
			// Its own deadline, fresh after the snapshot, which alone can take
			// much of backupOpTimeout on a large world.
			changeCtx, cancelChange := context.WithTimeout(context.WithoutCancel(ctx), s.backupOpTimeout)
			defer cancelChange()
			if err := op.change(changeCtx); err != nil {
				return err
			}
			actx, cancelAudit := auditCtx()
			defer cancelAudit()
			record(actx, op.audit, op.auditDetail())
			audited = true
			return nil
		})
		// Past the handoff the caller was told the change is running, and
		// nothing else would tell the owner it did not happen.
		var gone notTheServer
		if err != nil && !audited && !errors.As(err, &gone) {
			log.Printf("%s %s: %v", op.audit, op.serverID, err)
			actx, cancelAudit := auditCtx()
			record(actx, op.audit+"_failed", status.Convert(err).Message())
			cancelAudit()
		}
		if err != nil && op.abandon != nil {
			// The answer first: on an agent the abandon waits for the
			// server's lock, which a boot holds through its readiness loop,
			// and past the handoff the caller would hear "still running" for
			// an operation already refused (B7b delta review 2, minor 1). What
			// the caller handed over stays held until the abandon is done — the
			// guard, and for a world import the account's import slot, so a
			// retry meanwhile is told an import for the account is still in
			// progress: its staged files are still on disk. A fresh deadline:
			// the operation's own may be spent.
			done <- err
			actx, cancelAbandon := context.WithTimeout(context.WithoutCancel(ctx), s.backupOpTimeout)
			op.abandon(actx)
			cancelAbandon()
			release()
			return
		}
		// Free before the answer: a caller that goes on to the next guarded
		// call on this server the moment it hears back must not be told it is
		// still busy. release is safe to call twice; the defer stays for a
		// panic.
		release()
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(s.backupHandoffWait):
		return status.Error(codes.DeadlineExceeded, op.stillRunning)
	}
}
