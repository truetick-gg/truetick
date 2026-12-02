package api

import (
	"context"
	"errors"
	"log"
	"time"

	"mchost/internal/backup"
)

// ExpiredSnapshotStore is the TTL janitor's view of the backups table
// (satisfied by *store.Store).
type ExpiredSnapshotStore interface {
	ListExpiredSnapshots(ctx context.Context, now time.Time) ([]backup.Backup, error)
	GetBackup(ctx context.Context, id string) (backup.Backup, error)
	DeleteBackup(ctx context.Context, id string) error
}

// DeleteExpiredSnapshots removes the snapshots taken before an operation whose
// 72 hours have run out (ADR-0102 §5, R-N4 B5): the archive through its owning
// node, then the row. Nothing else removes them — they sit outside rotation —
// so without this pass every restore and version change would leave a
// full-size archive behind for good. It runs on the automatic backup loop's
// hourly pass and returns how many it removed.
//
// A server whose guard is held (a backup, restore, rename or world change
// running) keeps its snapshot until the next pass: a restore may be reading
// that very archive. So does a server being moved between nodes or renamed
// (moving, the same latch every other automatic backup path checks): a node
// move does not take the guard, and deleting on the source mid-move either
// strands a copy on the target — adopted there afterwards as "Recovered" — or
// aborts the move when the archive it is about to copy is gone (B4+B5 review,
// I2). A kept snapshot is never listed, and one kept after the list is read
// again before its delete and stays (Keep, R-N4 B9). A node that fails to
// delete keeps the row, to be tried again; an archive
// that is already gone drops the row — the same rule as the retention prune in
// CreateAndRecordBackup. Rows are taken oldest first, at most 500 a pass: one
// that can never be deleted (its node gone) is tried again every pass, and only
// 500 of those at the head would stall the rest — far beyond today's fleet.
func DeleteExpiredSnapshots(ctx context.Context, router RouterPort, st ExpiredSnapshotStore, tryAcquire func(serverID string) (func(), bool), moving func(serverID string) bool, now time.Time) int {
	rows, err := st.ListExpiredSnapshots(ctx, now)
	if err != nil {
		log.Printf("snapshot janitor: list: %v", err)
		return 0
	}
	deleted := 0
	stalled := map[string]bool{} // servers whose backup-row lock was not had this pass
	for _, b := range rows {
		if stalled[b.ServerID] || moving != nil && moving(b.ServerID) {
			continue // the next pass tries again
		}
		done, stall := deleteExpiredSnapshot(ctx, router, st, tryAcquire, moving, b)
		if done {
			deleted++
		}
		if stall {
			stalled[b.ServerID] = true // its other snapshots would wait as long
		}
	}
	return deleted
}

// deleteExpiredSnapshot removes one expired snapshot; stalled reports that
// its server's backup-row lock was not had within backupRowLockWait.
func deleteExpiredSnapshot(ctx context.Context, router RouterPort, st ExpiredSnapshotStore, tryAcquire func(string) (func(), bool), moving func(string) bool, b backup.Backup) (done, stalled bool) {
	release, ok := tryAcquire(b.ServerID)
	if !ok {
		return false, false // busy: the next pass tries again
	}
	defer release()
	// Again under the guard: a move does not take it, and one that started
	// since the check above would lose this archive on its source.
	if moving != nil && moving(b.ServerID) {
		return false, false
	}
	// And under the server's backup-row lock, read again: the owner may have
	// kept this snapshot since the list (Keep, R-N4 B9) — a kept one stays. A
	// lock not had within backupRowLockWait waits for the next pass, and so do
	// the server's other snapshots this pass.
	lockCtx, cancel := context.WithTimeout(ctx, backupRowLockWait)
	unlock, err := backupRowLocks.lock(lockCtx, b.ServerID)
	cancel()
	if err != nil {
		log.Printf("snapshot janitor: %s: its backups are busy (%v); the next pass tries again", b.ServerID, err)
		return false, true
	}
	defer unlock()
	cur, err := st.GetBackup(ctx, b.ID)
	if err != nil {
		if !errors.Is(err, backup.ErrNotFound) {
			log.Printf("snapshot janitor: read %s/%s: %v", b.ServerID, b.ID, err)
		}
		return false, false // gone already, or unreadable: the next pass tries again
	}
	if cur.PinnedAt != nil || cur.ServerID != b.ServerID {
		return false, false
	}
	if err := router.DeleteBackup(ctx, b.ServerID, b.ID); err != nil {
		if !backupArchiveGone(err) {
			log.Printf("snapshot janitor: delete %s/%s on its node: %v", b.ServerID, b.ID, err)
			return false, false
		}
		log.Printf("snapshot janitor: %s/%s: archive already gone, dropping the row", b.ServerID, b.ID)
	}
	if err := st.DeleteBackup(ctx, b.ID); err != nil {
		log.Printf("snapshot janitor: delete row %s/%s: %v", b.ServerID, b.ID, err)
		return false, false
	}
	return true, false
}
