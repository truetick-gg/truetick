package api

import (
	"context"
	"errors"
	"fmt"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/backup"
	"mchost/internal/store"
)

// backupBudgetFactor: the backups a server's owner controls, plus its safety
// snapshots, may take up to three times its disk quota (ADR-0089 D05,
// ADR-0102 §5 — R-N4 batch B4).
const backupBudgetFactor = 3

// backupBudget is one server's backup space as a snapshot before an operation
// sees it: what counts against the budget now, the budget, and what the
// snapshot is expected to add — the size of its newest backup of any kind,
// the best estimate of its /data there is without reading the disk.
//
// The automatic daily and weekly backups do not count (the founder's call,
// 2026-09-25, on the B4+B5 review): they are the platform's own retention,
// bounded by it (7 + 4), and counting them let a server whose archive is over
// a quarter of its disk fill its budget by itself — a 16 GB server on eu-2
// would have been refused every restore and version change from mid-October.
// What counts is what the owner makes and can delete: manual, scheduled and
// recovered backups, the snapshots taken before operations, and any backup
// the owner kept (Keep, B9) — a kept daily backup has left the platform's
// bounded retention, and only its owner can make it go.
type backupBudget struct {
	UsedBytes, BudgetBytes, EstimateBytes int64
	// RestoredBytes is the part of UsedBytes the operation needs left in
	// place — the backup a restore reads: deleting it is no way to make room
	// for its snapshot.
	RestoredBytes int64
	rows          []backup.Backup // the server's rows, newest first
}

// fits reports whether the snapshot fits. A budget of 0 never refuses. That
// happens only where no disk quota resolves at all — tests and a Service
// without SetDiskQuota; a real config always falls back to the default disk
// tiers (config.diskTiers). Nor does a server with nothing counted but what
// the operation reads: its one snapshot may be larger than the budget (a
// world grown past its disk, a RAM downgrade, a lowered override), and a
// refusal would ask the owner to delete backups that are not there, or the
// one being restored — the budget bounds what accumulates, not the single
// copy an operation needs (B4+B5 delta reviews). Past that, deleting what the
// refusal points at always makes room — a kept backup once the account's
// owner unkeeps it: once only the restored backup is left, the snapshot fits.
func (b backupBudget) fits() bool {
	return b.BudgetBytes <= 0 || b.UsedBytes == b.RestoredBytes || b.UsedBytes+b.EstimateBytes <= b.BudgetBytes
}

// fitsKept reports whether keeping a backup of size bytes that does not count
// yet — a daily one — still leaves room for one safety snapshot (the size of
// the newest backup, as fits estimates it): a Keep must not be what refuses
// the owner's next restore or version change (B9 review, I1). A budget of 0
// never refuses. Unlike fits, a server with nothing counted yet gets no
// exception: its restore of another backup passes only while nothing counts,
// so a Keep that leaves no room would be what refuses it (B9 delta review,
// M2) — and a refused Keep takes nothing away: the backup stays, and can be
// downloaded. The room also covers a snapshot already under way when the
// Keep lands — a Keep takes no guard — so the two together stay within the
// budget.
func (b backupBudget) fitsKept(size int64) bool {
	return b.BudgetBytes <= 0 || b.UsedBytes+size+b.EstimateBytes <= b.BudgetBytes
}

// counts reports whether a backup is part of what the budget is made of: a
// kind of countsAgainstBudget's, or a kept one of any kind.
func counts(r backup.Backup) bool {
	return r.PinnedAt != nil || countsAgainstBudget(r.Kind)
}

// countsAgainstBudget reports the kinds of backup the budget is made of — a
// kept backup counts whatever its kind (counts).
func countsAgainstBudget(kind string) bool {
	switch kind {
	case backup.KindAuto, backup.KindLegacy, "":
		return false // the platform's automatic retention
	}
	return true
}

// backupBudgetFor reads srv's backup space from the central backup rows.
// keepID names the backup the operation reads (a restore's), "" for none.
func (s *Service) backupBudgetFor(ctx context.Context, srv store.Server, keepID string) (backupBudget, error) {
	rows, err := s.backupStore.ListBackups(ctx, srv.ID)
	if err != nil {
		return backupBudget{}, err
	}
	b := backupBudget{rows: rows}
	for i, r := range rows { // newest first
		if i == 0 {
			b.EstimateBytes = r.SizeBytes
		}
		if counts(r) {
			b.UsedBytes += r.SizeBytes
			if r.ID == keepID {
				b.RestoredBytes = r.SizeBytes
			}
		}
	}
	quotaMB := srv.DiskQuotaMB // an admin override wins, as everywhere else
	if quotaMB <= 0 {
		quotaMB = s.diskTiers.DiskForRAM(srv.RamMB, s.globalDiskMB)
	}
	b.BudgetBytes = backupBudgetFactor * quotaMB << 20
	return b, nil
}

// readSnapshotBudget is backupBudgetFor for an operation about to take its
// safety snapshot: a store failure refuses the operation — without the numbers
// the snapshot cannot be promised — and a snapshot that would not fit refuses
// it with them. op names the operation in the answer. It cannot see the node's
// disk: a server with no data directory, whose snapshot will be skipped, is
// refused like any other when its counted backups fill the budget — deleting
// some lets it through.
func (s *Service) readSnapshotBudget(ctx context.Context, srv store.Server, op, keepID string) (backupBudget, error) {
	b, err := s.backupBudgetFor(ctx, srv, keepID)
	if err != nil {
		log.Printf("snapshot budget %s: %v", srv.ID, err)
		return b, status.Error(codes.Internal, "could not read the server's backups to check their space; nothing was changed. Try again")
	}
	if !b.fits() {
		return b, status.Errorf(codes.FailedPrecondition,
			"not enough backup space for the safety snapshot taken before %s: this server's manual, scheduled, recovered and kept backups and snapshots use %s of the %s they may take (3× its disk; the automatic daily and weekly backups don't count unless kept), and the snapshot needs about %s (the size of its newest backup). Delete ones you don't need on the Backups tab (a kept one once the account's owner unkeeps it) and try again",
			op, humanBytes(b.UsedBytes), humanBytes(b.BudgetBytes), humanBytes(b.EstimateBytes))
	}
	return b, nil
}

// checkSnapshotBudget refuses an operation whose safety snapshot would not fit
// in the server's backup space, before the operation starts (ADR-0102 §5: the
// refusal is decided before the answer "started", and an operation never goes
// ahead without its snapshot).
func (s *Service) checkSnapshotBudget(ctx context.Context, srv store.Server, op string) error {
	if s.backupStore == nil {
		return nil
	}
	_, err := s.readSnapshotBudget(ctx, srv, op, "")
	return err
}

// checkRestoreSnapshot is checkSnapshotBudget for a restore, which also checks
// the backup to restore is one of this server's before a full-size snapshot is
// taken for it: a stale or foreign id is refused as not found — the answer the
// node would give — instead of costing a 72-hour archive first.
func (s *Service) checkRestoreSnapshot(ctx context.Context, srv store.Server, backupID string) error {
	b, err := s.readSnapshotBudget(ctx, srv, "restoring", backupID)
	if err != nil {
		return err
	}
	for _, r := range b.rows {
		if r.ID == backupID {
			return nil
		}
	}
	return status.Error(codes.NotFound, "restore: backup not found")
}

// humanBytes is n in MB below a GB, else in GB with one decimal — 1024-based,
// like the sizes the Backups list prints (in MB, web/components/Backups.tsx).
func humanBytes(n int64) string {
	const mb, gb = 1 << 20, 1 << 30
	if n >= gb {
		return fmt.Sprintf("%.1f GB", float64(n)/gb)
	}
	return fmt.Sprintf("%.0f MB", float64(n)/mb)
}

// takesSnapshots reports whether this service takes safety snapshots before
// operations: a backup store is wired and retention is not switched off (-1)
// — the gate the version change's pre-change backup has always had.
func (s *Service) takesSnapshots() bool {
	return s.backupStore != nil && s.backupRetention >= 0
}

// restoreSnapshotFailedText is the answer — and the activity-log entry — when
// the safety snapshot before a restore fails: the restore does not go ahead.
const restoreSnapshotFailedText = "could not take the safety snapshot of the current files before restoring. Nothing was restored; try again"

// snapshotHasNoData reports backup.ErrNoData from either side of the cluster
// RPC — the bare error from the local node, the status an agent node sends
// (clustersvc.NodeServer.CreateBackup) — for a server with no data directory:
// its safety snapshot has nothing to save.
func snapshotHasNoData(err error) bool {
	if errors.Is(err, backup.ErrNoData) {
		return true
	}
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.FailedPrecondition && st.Message() == backup.ErrNoData.Error()
}
