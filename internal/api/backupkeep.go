package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"mchost/internal/backup"
	pb "mchost/internal/genpb/controlplane/v1"
)

// maxKeptBackups is how many backups one server may keep (ADR-0102 §4).
const maxKeptBackups = 3

// Keep's answers (R-N4 B9). keptLimitText and keptDeleteText are refusals
// the owner acts on; the panel shows them as they are.
var keptLimitText = fmt.Sprintf("this server already keeps %d backups, the most it can. Unkeep one first", maxKeptBackups)

const (
	keptDeleteText = "this backup is kept. Unkeep it first to delete it"
	keepBusyText   = "the server's backups are being updated. Try again in a moment"
	keptNeededText = "kept is required: true keeps the backup, false unkeeps it"
)

// backupRowLockWait bounds how long a background pass — the retention prune,
// the TTL janitor — waits for a server's backup-row lock. Both are
// best-effort and the next pass tries again; an unbounded wait behind a
// holder stuck on a slow node would stall the hourly pass for every server.
// A var so a test can hold the lock past it without waiting minutes.
var backupRowLockWait = 2 * time.Minute

// backupRowLocks serializes, per server, the decisions about a backup row's
// fate: keeping or unkeeping one (SetBackupKept) against every path that
// deletes rows — the retention prune in CreateAndRecordBackup, the TTL
// janitor (DeleteExpiredSnapshots) and DeleteBackup. Without it a backup kept
// between a prune's read of the rows and its delete was deleted anyway, after
// the owner had been told it was kept, and two keeps at once could both pass
// the limit of 3 (R-N4 B9). One control-plane process writes the backup rows,
// so a lock in memory is enough. It is held for a row read and write, or for a
// prune's deletes — never across a snapshot — and taken after the server's
// guard and lifecycle lock, never before either.
var backupRowLocks = &keyedLocks{locks: map[string]*keyedLock{}}

// keyedLocks is a set of mutexes by key whose waits end with their context.
// An entry lives only while someone holds or waits for it.
type keyedLocks struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	held chan struct{} // capacity 1: full while held
	refs int           // holders and waiters
}

// lock takes key's lock, or gives up with ctx's error — also when ctx has
// ended by the time the lock is had (a select between two ready cases picks
// either). The returned unlock is safe to call more than once.
func (k *keyedLocks) lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	l := k.locks[key]
	if l == nil {
		l = &keyedLock{held: make(chan struct{}, 1)}
		k.locks[key] = l
	}
	l.refs++
	k.mu.Unlock()
	select {
	case l.held <- struct{}{}:
		unlock := sync.OnceFunc(func() {
			<-l.held
			k.drop(key, l)
		})
		if err := ctx.Err(); err != nil {
			unlock()
			return nil, err
		}
		return unlock, nil
	case <-ctx.Done():
		k.drop(key, l)
		return nil, ctx.Err()
	}
}

func (k *keyedLocks) drop(key string, l *keyedLock) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if l.refs--; l.refs == 0 {
		delete(k.locks, key)
	}
}

// SetBackupKept keeps a backup (Keep, ADR-0102 §4, R-N4 B9) or unkeeps it. A
// kept backup is outside rotation and the 72-hour snapshot expiry, and
// DeleteBackup refuses it until it is unkept; deleting the server still
// deletes it with the rest, and the free plan's reap of an idle server takes
// it off the list with the server (its archives are set aside for the
// operator — DeprovisionKeepBackup; only support can recover them).
// Up to maxKeptBackups a server; the account's owner only, as the destructive
// operations are: a member could otherwise pin backups the owner pays the
// space of, and the owner decides what outlives rotation. Kept backups count
// toward the server's backup space whatever their kind, so keeping a daily
// backup — which does not count until kept — is refused, with the numbers,
// when it would not leave room for the safety snapshot a restore takes
// (fitsKept) — rather than the owner's next restore being refused instead.
//
// kept is required: an empty body must not unkeep a backup by default.
// Setting the state a backup already has changes nothing and records nothing.
// Unkeeping returns the backup to rotation: the next daily, manual or
// scheduled backup of the server may prune it, and a snapshot past its 72
// hours goes at the janitor's next hourly pass.
func (s *Service) SetBackupKept(ctx context.Context, r *pb.SetBackupKeptRequest) (*pb.Backup, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
		return nil, err
	}
	if r.Kept == nil {
		return nil, status.Error(codes.InvalidArgument, keptNeededText)
	}
	want := r.GetKept()
	if s.backupStore == nil {
		return nil, status.Error(codes.Unimplemented, "backups are not configured")
	}
	unlock, err := backupRowLocks.lock(ctx, r.Id)
	if err != nil {
		return nil, status.Error(codes.Unavailable, keepBusyText)
	}
	defer unlock()
	bud, err := s.backupBudgetFor(ctx, srv, "")
	if err != nil {
		log.Printf("SetBackupKept %s: list: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	var b backup.Backup
	found, kept := false, 0
	for _, row := range bud.rows {
		if row.ID == r.BackupId {
			b, found = row, true
		}
		if row.PinnedAt != nil {
			kept++
		}
	}
	if !found {
		return nil, status.Error(codes.NotFound, "keep backup: backup not found")
	}
	if want == (b.PinnedAt != nil) {
		return toPBBackup(b), nil
	}
	var at *time.Time
	if want {
		if kept >= maxKeptBackups {
			return nil, status.Error(codes.FailedPrecondition, keptLimitText)
		}
		if !counts(b) && !bud.fitsKept(b.SizeBytes) {
			if bud.UsedBytes == 0 {
				// Nothing counted to delete: the backup and the snapshot's
				// room alone are more than the space.
				return nil, status.Errorf(codes.FailedPrecondition,
					"not enough backup space to keep this backup: it is %s, and about %s (the size of its newest backup) must stay free for the safety snapshot a restore or a version change takes first. Together that is more than the %s this server's backups may take (3× its disk), so download it to keep a copy instead",
					humanBytes(b.SizeBytes), humanBytes(bud.EstimateBytes), humanBytes(bud.BudgetBytes))
			}
			return nil, status.Errorf(codes.FailedPrecondition,
				"not enough backup space to keep this backup: this server's manual, scheduled, recovered and kept backups and snapshots use %s of the %s they may take (3× its disk; the automatic daily and weekly backups don't count unless kept), this one is %s, and about %s (the size of its newest backup) must stay free for the safety snapshot a restore or a version change takes first. Delete ones you don't need on the Backups tab (a kept one after Unkeep) and try again",
				humanBytes(bud.UsedBytes), humanBytes(bud.BudgetBytes), humanBytes(b.SizeBytes), humanBytes(bud.EstimateBytes))
		}
		now := time.Now().UTC()
		at = &now
	}
	if err := s.backupStore.SetBackupPinned(ctx, r.Id, b.ID, at); err != nil {
		if errors.Is(err, backup.ErrNotFound) {
			return nil, status.Error(codes.NotFound, "keep backup: backup not found")
		}
		log.Printf("SetBackupKept %s/%s: %v", r.Id, b.ID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	b.PinnedAt = at
	action := "backup.unkeep"
	if want {
		action = "backup.keep"
	}
	// The row is written: the line must not die with a caller that left.
	s.recordAuditDetached(ctx, r.Id, action, backupAuditName(b))
	return toPBBackup(b), nil
}

// backupAuditName names a backup in the activity log the way the Backups list
// shows it: its time, in UTC, to the minute (web/lib/formatDate).
func backupAuditName(b backup.Backup) string {
	return b.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
}

// keptAt is a kept backup's PinnedAt for the API; nil when it isn't kept.
func keptAt(b backup.Backup) *timestamppb.Timestamp {
	if b.PinnedAt == nil {
		return nil
	}
	return timestamppb.New(*b.PinnedAt)
}
