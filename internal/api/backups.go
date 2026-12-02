package api

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"mchost/internal/backup"
	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
)

func toPBBackup(b backup.Backup) *pb.Backup {
	return &pb.Backup{Id: b.ID, ServerId: b.ServerID, CreatedAt: timestamppb.New(b.CreatedAt), SizeBytes: b.SizeBytes, Kind: b.Kind, Reason: b.Reason, KeptAt: keptAt(b)}
}

// toPBBackupMeta converts a cluster.BackupMeta to a pb.Backup. The node that
// took the backup does not know its kind — the caller that recorded it does.
func toPBBackupMeta(meta cluster.BackupMeta, kind string) *pb.Backup {
	return &pb.Backup{
		Id:        meta.ID,
		ServerId:  meta.ServerID,
		CreatedAt: timestamppb.New(time.Unix(meta.CreatedAtUnix, 0)),
		SizeBytes: meta.SizeBytes,
		Kind:      kind,
	}
}

// backupErr maps a backup.Manager error to a gRPC status: a missing/cross-tenant
// backup is NotFound (so a victim's backup is indistinguishable from absent),
// everything else is Internal.
func backupErr(verb string, err error) error {
	// Both forms of "not there": the bare sentinel from the LOCAL node, and the
	// gRPC status an agent node sends for the same fact (errors.Is is false for
	// that one — same split this function already documents for Canceled below).
	// Without the status arm, deleting or restoring an archive that is gone
	// answered "backup not found" on a control-node server and "internal error"
	// on every agent-node one, which is most of the fleet.
	if errors.Is(err, backup.ErrNotFound) || status.Code(err) == codes.NotFound {
		return status.Errorf(codes.NotFound, "%s: backup not found", verb)
	}
	// Mid node-move refusal from cluster.Router (whole-branch review,
	// IMPORTANT 3): a snapshot taken now lands on the source node the move is
	// about to wipe, and a restore would overwrite a world that is being
	// copied. Same single-source text the file RPCs use.
	if errors.Is(err, lifecycle.ErrServerMoving) {
		return status.Error(codes.FailedPrecondition, lifecycle.ErrServerMovingBusyText)
	}
	if isLowDisk(err) {
		log.Printf("backup %s: %v", verb, err)
		return status.Errorf(codes.FailedPrecondition, "%s: %s", verb, lowDiskText)
	}
	// Cancellation and deadlines are not "internal errors". Collapsing them
	// into one opaque status is why the ashsmp incident (2026-08-04) could
	// only be diagnosed by reading the box's control-plane log: the panel said
	// "internal error" while two complete archives sat on disk.
	//
	// BOTH forms have to be matched. The bare sentinels only ever arrive from
	// the LOCAL node; every agent-node server — most of the fleet, and the
	// incident's own eu-2 — reports through gRPC, where the error is a status
	// error and errors.Is(status.Error(codes.Canceled, ...), context.Canceled)
	// is FALSE. The incident's logged error was literally "rpc error: code =
	// Canceled desc = context canceled". Matching only the sentinels left the
	// defect unfixed for exactly the node class that produced it (whole-branch
	// review, I2).
	code := status.Code(err)
	if errors.Is(err, context.Canceled) || code == codes.Canceled {
		return status.Errorf(codes.Unavailable, "%s: interrupted before it finished", verb)
	}
	// Deliberately NOT codes.DeadlineExceeded — not even for an inbound
	// DeadlineExceeded, which is why this remaps rather than passes through.
	// That code is reserved for the handoff signal CreateBackup/RestoreBackup
	// return when the work outlived the request, and the panel renders it as
	// "still running, it will appear when it finishes". A genuine timeout
	// wearing the same code would tell the customer to wait for an archive that
	// is never coming.
	if errors.Is(err, context.DeadlineExceeded) || code == codes.DeadlineExceeded {
		return status.Errorf(codes.Unavailable, "%s: timed out before it finished", verb)
	}
	log.Printf("backup %s: %v", verb, err)
	return status.Error(codes.Internal, "internal error")
}

// lowDiskText is what the owner is told when the node refused to write a
// backup or a restore for lack of free disk (backup.ErrLowDisk). The node's
// numbers stay in the log: they are about the whole box, not this server.
const lowDiskText = "the node this server runs on doesn't have enough free disk for it right now, so it did not go ahead and the server's files are unchanged. Please contact support"

// snapshotLowDiskText is the answer, and the activity-log line, when an
// operation's safety snapshot was refused for lack of free disk: the restore,
// version change and world operations all say this instead of their "try
// again".
const snapshotLowDiskText = "could not take the safety snapshot of the current files first: " + lowDiskText

// isLowDisk reports backup.ErrLowDisk from either side of the cluster RPC: the
// bare error from the local node, the status an agent node sends
// (clustersvc.lowDiskStatus).
func isLowDisk(err error) bool {
	if errors.Is(err, backup.ErrLowDisk) {
		return true
	}
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.ResourceExhausted && strings.HasPrefix(st.Message(), backup.ErrLowDisk.Error())
}

// IsBackupUnchanged reports backup.ErrUnchanged from either side of the
// cluster RPC — the bare error from the local node, the status an agent node
// sends (clustersvc.NodeServer.CreateBackup): an automatic backup skipped
// because none of the server's files changed since its newest one (ADR-0107).
func IsBackupUnchanged(err error) bool {
	if errors.Is(err, backup.ErrUnchanged) {
		return true
	}
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.FailedPrecondition && st.Message() == backup.ErrUnchanged.Error()
}

// backupArchiveGone reports whether the node's answer to a delete means "there
// is no archive here", as opposed to "I could not delete it". Both forms are
// matched because the bare sentinel arrives from the LOCAL node and the status
// form from every agent node — the same split backupErr documents above.
func backupArchiveGone(err error) bool {
	return errors.Is(err, backup.ErrNotFound) || status.Code(err) == codes.NotFound
}

// CreateAndRecordBackup snapshots a server's data via the owning node, records
// the central-DB row, and prunes to retention. Shared by the CreateBackup RPC
// and the scheduled-backup worker (Ф3). Prune is best-effort (logged, non-fatal).
//
// meta.Path is forwarded into the row as-is: for a local-node server the
// owning node's adapter populates it (clusterBackupManager, cmd/controlplane),
// for a remote-node server it comes back empty (the wire BackupMeta carries
// no path — see cluster.BackupMeta's doc comment). Before Path existed on
// cluster.BackupMeta at all (C1, 2026-07-26 review), every row this function
// wrote — including every na-1 (local) server hit by the nightly sweep — was
// path-less, and backup.Manager.Restore/Open/Delete/prune then operated on an
// empty filesystem path.
//
// kind and reason are recorded on the row (backup.Kind*): every caller names
// the path it is, and the prune below keeps each kind in its own bucket
// (backup.DefaultRetention; retention is the daily count, 0 turns pruning off).
// autoCap, when set, sizes the automatic backups' cap for the server
// (ADR-0106, Service.AutoBackupCap); nil is no cap.
func CreateAndRecordBackup(ctx context.Context, router RouterPort, bs BackupStore, retention int, autoCap AutoBackupCap, serverID, kind, reason string) (cluster.BackupMeta, error) {
	meta, err := router.CreateBackup(ctx, serverID, kind)
	if err != nil {
		if !IsBackupUnchanged(err) { // not a failure: nothing to back up (ADR-0107)
			log.Printf("CreateAndRecordBackup: %q: %v", serverID, err)
		}
		return cluster.BackupMeta{}, err
	}
	row := backup.Backup{
		ID:        meta.ID,
		ServerID:  meta.ServerID,
		CreatedAt: time.Unix(meta.CreatedAtUnix, 0),
		SizeBytes: meta.SizeBytes,
		Path:      meta.Path,
		Kind:      kind,
		Reason:    reason,
	}
	if kind == backup.KindPreop {
		// Outside rotation: the TTL janitor removes it (ADR-0102 §5). Dated
		// by this process's clock, the one the janitor compares against —
		// not the node's, which took the archive.
		exp := time.Now().Add(backup.PreopTTL)
		row.ExpiresAt = &exp
	}
	if err := bs.InsertBackup(ctx, row); err != nil {
		log.Printf("CreateAndRecordBackup: insert %q: %v", serverID, err)
		return cluster.BackupMeta{}, err
	}
	// Control-side retention pruning: list all central-DB rows for this server
	// and drop the ones the per-kind buckets do not keep (ADR-0102 §2: 7 daily
	// plus 4 weekly automatic, 3 manual, 7 scheduled, 3 recovered; never a
	// snapshot taken before an operation — its TTL removes it — nor the
	// reaper's last one). Before, one pool of the newest 7 of any
	// kind: an hourly backup schedule left no daily backup older than 7 hours.
	// Each dropped row routes
	// through router.DeleteBackup (which deletes the file on the owning node —
	// local or remote) then bs.DeleteBackup (which removes the central-DB row).
	// This is the only path that correctly handles remote nodes: remoteNode.
	// PruneBackups was a no-op, causing rows to accumulate forever for EU servers
	// (Task 6 fix). Prune is best-effort: individual failures are logged but do
	// not fail the backup response.
	//
	// "Already gone" is NOT such a failure — it is the goal state with the file
	// half already done, so the row is dropped anyway. Keeping it made the row
	// immortal: nothing else deletes a row past retention, so every later backup
	// retried the same delete, logged the same line, and the owner kept seeing a
	// restore point that cannot restore (prod slatesmp, eu-4: eleven such rows,
	// 2026-09-06). A node that FAILED to delete keeps its row — dropping it
	// there would strand a real archive with no row left to delete it by.
	// A snapshot taken before an operation does not prune: it sits in no
	// bucket, so its insert cannot push one over, and pruning here could take
	// the very backup a restore is about to read — a Recovered one over its
	// bucket after adoption, or a row a node earlier failed to delete (B4+B5
	// review, I1). Other buckets over their counts are pruned by the next
	// backup of any other kind.
	//
	// A kept backup is in no bucket (Prunable skips it), and the read and the
	// deletes run under the server's backup-row lock: a Keep answered between
	// them would otherwise be undone by this loop (R-N4 B9).
	//
	// The automatic backups also answer to a size cap (ADR-0106): counts alone
	// let one large world fill its node's disk with 11 archives.
	if retention > 0 && kind != backup.KindPreop {
		pruneBackups(ctx, router, bs, retention, autoCap, serverID)
	}
	return meta, nil
}

// AutoBackupCap returns the size cap, in bytes, on a server's automatic
// backups (ADR-0106); 0 is no cap.
type AutoBackupCap func(ctx context.Context, serverID string) int64

// autoBackupCapFactor: a server's automatic backups may take up to three times
// its disk quota (ADR-0106) — the same factor as the owner's backup space
// (backupBudgetFactor), which they do not count toward.
const autoBackupCapFactor = 3

// AutoBackupCap is the AutoBackupCap of this service's servers: 3× the disk
// quota, resolved the way the backup budget resolves it. A server that cannot
// be read gets no cap — the prune then keeps what the counts keep, as before.
func (s *Service) AutoBackupCap(ctx context.Context, serverID string) int64 {
	srv, ok := s.cache.GetServer(ctx, serverID)
	if !ok {
		return 0
	}
	quotaMB := srv.DiskQuotaMB // an admin override wins, as everywhere else
	if quotaMB <= 0 {
		quotaMB = s.diskTiers.DiskForRAM(srv.RamMB, s.globalDiskMB)
	}
	return autoBackupCapFactor * quotaMB << 20
}

// logCapDrops logs the backups the size cap (ADR-0106) — not the counts —
// takes out of rotation: they are a customer's restore points, deleted by a
// rule the owner did not set, and the line is how the box shows it happened.
func logCapDrops(serverID string, policy backup.Retention, rows, prunable []backup.Backup) {
	capBytes := policy.AutoBytes
	if capBytes <= 0 {
		return
	}
	policy.AutoBytes = 0 // a copy: what the counts alone would prune
	byCount := map[string]bool{}
	for _, b := range policy.Prunable(rows) {
		byCount[b.ID] = true
	}
	var ids []string
	var bytes int64
	for _, b := range prunable {
		if !byCount[b.ID] {
			ids = append(ids, b.ID)
			bytes += b.SizeBytes
		}
	}
	if len(ids) > 0 {
		log.Printf("CreateAndRecordBackup: prune %q: automatic backups over the size cap (%s): %d, %s: %v", serverID, humanBytes(capBytes), len(ids), humanBytes(bytes), ids)
	}
}

// pruneBackups is CreateAndRecordBackup's retention prune, under serverID's
// backup-row lock (backupRowLocks). A lock not had within backupRowLockWait
// (or before ctx ends) skips the prune: the next backup prunes.
func pruneBackups(ctx context.Context, router RouterPort, bs BackupStore, retention int, autoCap AutoBackupCap, serverID string) {
	policy := backup.DefaultRetention(retention)
	if autoCap != nil {
		// Read before the lock, which a Keep waits on: the cap is the
		// server's quota, not its rows.
		policy.AutoBytes = autoCap(ctx, serverID)
	}
	lockCtx, cancel := context.WithTimeout(ctx, backupRowLockWait)
	unlock, err := backupRowLocks.lock(lockCtx, serverID)
	cancel()
	if err != nil {
		log.Printf("CreateAndRecordBackup: prune %q: %v", serverID, err)
		return
	}
	defer unlock()
	rows, err := bs.ListBackups(ctx, serverID)
	if err != nil {
		log.Printf("CreateAndRecordBackup: list for prune %q: %v", serverID, err)
		return
	}
	prunable := policy.Prunable(rows)
	logCapDrops(serverID, policy, rows, prunable)
	for _, old := range prunable {
		if err := router.DeleteBackup(ctx, serverID, old.ID); err != nil {
			if !backupArchiveGone(err) {
				log.Printf("CreateAndRecordBackup: prune router delete %q/%q: %v", serverID, old.ID, err)
				continue
			}
			log.Printf("CreateAndRecordBackup: prune %q/%q: archive already gone, dropping the row", serverID, old.ID)
		}
		if err := bs.DeleteBackup(ctx, old.ID); err != nil {
			log.Printf("CreateAndRecordBackup: prune store delete %q/%q: %v", serverID, old.ID, err)
		}
	}
}

// s.backupHandoffWait (Service field, service.go) is how long CreateBackup and
// RestoreBackup wait before they stop holding the request open and let the
// operation finish on its own. The panel aborts long operations at 120s
// (web/lib/api.ts LONG_OP_TIMEOUT_MS); staying under that means the client gets
// OUR answer — codes.DeadlineExceeded, rendered as "still running" — rather
// than its own abort. It is a Service field rather than a package const so
// tests can reach the handoff branch at all (whole-branch review, I4).

func (s *Service) CreateBackup(ctx context.Context, r *pb.CreateBackupRequest) (*pb.Backup, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	release, ok := s.ops.TryAcquire(r.Id)
	if !ok {
		return nil, opBusyErr()
	}
	// The snapshot must outlive this request: an 18 GB world takes minutes
	// and the caller's context dies at 120s. Before this, the cancellation
	// travelled all the way to the agent, InsertBackup never ran, and a
	// complete archive was left on disk that the panel could not see and
	// retention never pruned (ashsmp, 2026-08-04).
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.backupOpTimeout)
	type result struct {
		meta cluster.BackupMeta
		err  error
	}
	done := make(chan result, 1)
	go func() {
		defer cancel()
		defer release()
		m, err := CreateAndRecordBackup(opCtx, s.router, s.backupStore, s.backupRetention, s.AutoBackupCap, r.Id, backup.KindManual, "")
		if err != nil {
			// Nobody is holding the request any more, so the log is the only
			// place this failure can surface. A snapshot that dies after the
			// client walked away is otherwise completely silent.
			log.Printf("CreateBackup %q: detached snapshot failed: %v", r.Id, err)
		}
		done <- result{meta: m, err: err}
	}()

	// Each recordAudit call below builds its OWN auditCtx, immediately before
	// use, INSIDE its select case — not once, hoisted above this select
	// (review finding, round 3). context.WithTimeout anchors its deadline at
	// CREATION time, not at first use: a single auditCtx created here would
	// already be dead by the time recordAudit runs, on both branches — after
	// backupHandoffWait (100s) on the handoff path, or after however long the
	// real snapshot takes on the fast path, which per the comment above is
	// "minutes" for the realistic case this task series exists for. That
	// silently kills the audit write every time it matters. Building it fresh
	// at point of use is the fix; DO NOT hoist this back above the select.
	//
	// auditCtx drops the caller's cancellation (review finding, round 1): the
	// fast path can now complete — and needs to log — AFTER the caller has
	// already walked away, which was impossible before this task (a
	// cancelled ctx used to fail CreateAndRecordBackup outright, so
	// recordAudit was never reached with a dead context; now the snapshot
	// runs on opCtx and can succeed while ctx is already Err() != nil). Using
	// the raw ctx here would make InsertAudit's pgx Exec fail immediately and
	// get silently swallowed — the audit trail for exactly the scenario this
	// task exists to fix (backup succeeded despite the customer walking
	// away) would vanish. Metadata (x-account-id/x-user-id) survives
	// WithoutCancel, only the cancellation signal is stripped.
	//
	// It also needs its OWN bound (review finding, round 2): InsertAudit is a
	// plain pgx Exec with no timeout of its own, so an unbounded auditCtx
	// would let a slow/contended DB hang the RPC handler goroutine forever —
	// on the handoff branch, that defeats backupHandoffWait itself, the exact
	// guarantee this task series exists to provide. s.auditWriteTimeout
	// defaults to 5s (NewService), matching the codebase's existing
	// convention for this class of best-effort write (cmd/controlplane/main.go's
	// context.WithTimeout(context.Background(), 5*time.Second) call sites) —
	// do not widen this to s.backupOpTimeout, whose 30-minute ceiling is for
	// the snapshot itself, not a single-row audit insert. Deliberately not
	// wired into config/yaml — internal safety bound, not an operator knob.
	select {
	case res := <-done:
		if res.err != nil {
			return nil, backupErr("create", res.err)
		}
		auditCtx, cancelAudit := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
		defer cancelAudit()
		s.recordAudit(auditCtx, r.Id, "backup.create", "")
		return toPBBackupMeta(res.meta, backup.KindManual), nil
	case <-time.After(s.backupHandoffWait):
		auditCtx, cancelAudit := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
		defer cancelAudit()
		s.recordAudit(auditCtx, r.Id, "backup.create", "handed off")
		// codes.DeadlineExceeded (HTTP 504) is the DELIBERATE handoff signal,
		// the one code the panel reads as "still running; it will appear when
		// it finishes". backupErr above must therefore never produce it for a
		// failure — see its comments.
		return nil, status.Error(codes.DeadlineExceeded,
			"backup still running; it will appear in the backup list when it finishes")
	}
}

func (s *Service) ListBackups(ctx context.Context, r *pb.ListBackupsRequest) (*pb.ListBackupsResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	bs, err := s.backupStore.ListBackups(ctx, r.Id)
	if err != nil {
		log.Printf("ListBackups: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListBackupsResponse{}
	for _, b := range bs {
		out.Backups = append(out.Backups, toPBBackup(b))
	}
	return out, nil
}

// restoreStoppedFirstText is the single source of the refusal a customer sees
// when a restore is attempted on a server that is not fully stopped. Shared by
// RestoreBackup's early rejection and its in-lock re-check so the two can never
// drift into telling the customer two different things about the same refusal.
const restoreStoppedFirstText = "stop the server before restoring"

// restoreBlockedByState reports whether a server in this state must not be
// restored onto: a restore replaces the whole data dir, so anything that is
// running or in transition would be reading/writing the directory being swapped.
func restoreBlockedByState(state string) bool {
	switch state {
	case "running", "starting", "stopping":
		return true
	}
	return false
}

// RestoreBackup wipes <dataRoot>/<id> (RemoveAll + extract), which for a
// large world takes minutes — the same reason CreateBackup detaches its
// snapshot from the request (ashsmp, 2026-08-04). The restore is handed off
// to a detached goroutine on the same opCtx/backupHandoffWait pattern; the
// per-server lock is still acquired for the WHOLE restore (M-2: a wake-on-join
// start must not boot a container onto the directory being replaced), it just
// moves into the goroutine so it is held across the handoff instead of only
// across the request.
func (s *Service) RestoreBackup(ctx context.Context, r *pb.RestoreBackupRequest) (*pb.RestoreBackupResponse, error) {
	// Ownership check and state gate run FIRST — above TryAcquire and above the
	// blocking lock — mirroring CreateBackup's ensureServer call (whole-branch
	// review, I1).
	//
	// s.ctl.WithServerLock BLOCKS. While another holder owns this server's lock
	// (a wake-on-join start, ResetWorld, DeleteServerWorld, the world-import
	// handler, an install), the goroutine below sits in the lock queue, `done`
	// never fires, and s.backupHandoffWait elapses — so the handler answers the
	// 504 handoff and the panel renders "Restore started. …the server will be
	// usable again once it finishes" for a restore that has NOT started, whose
	// caller was never ownership-checked, and which may still end in
	// FailedPrecondition. Announcing work that never began is a rule-5 honesty
	// defect, not a UX wart.
	//
	// The ordering is also what CLAUDE.md rule 7 is for: with TryAcquire first,
	// any caller reaching this RPC could claim ANOTHER account's per-server
	// guard slot before a single ownership check ran, locking the real owner out
	// of their own backups.
	//
	// This is an EARLY REJECTION, not the authority: the identical check inside
	// the lock below stays exactly where it is. Only the in-lock one is
	// race-safe — between here and there the server can start, and only the lock
	// holder's view of the state can be trusted.
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if restoreBlockedByState(srv.State) {
		return nil, status.Error(codes.FailedPrecondition, restoreStoppedFirstText)
	}
	release, ok := s.ops.TryAcquire(r.Id)
	if !ok {
		return nil, opBusyErr()
	}
	// The safety snapshot must fit in the server's backup space, and that is
	// decided here — before the answer "started" (ADR-0102 §5, R-N4 B5): a
	// refusal reaches the owner at once, with the numbers, and nothing was
	// touched. Under the guard, so no other backup, restore or world change
	// of this server changes the numbers between this check and the
	// snapshot. A Keep can — it takes no guard — but a Keep that adds to the
	// numbers leaves room for one snapshot besides (fitsKept, R-N4 B9), so
	// the two together stay within the space.
	if s.takesSnapshots() {
		if err := s.checkRestoreSnapshot(ctx, srv, r.BackupId); err != nil {
			release()
			return nil, err
		}
	}
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.backupOpTimeout)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		defer release()
		// audited is set once this restore's outcome is already in the
		// server's activity log, so the failure record below does not repeat it.
		audited := false
		// The per-server lock is held for the whole restore on purpose: a
		// wake-on-join start must not boot the container onto the directory
		// being replaced (M-2). It is released when this goroutine returns
		// (lifecycle.controller.WithServerLock defers the unlock, so every
		// return path below — including the FailedPrecondition/ownership
		// error paths — releases it, not just the success path).
		err := s.ctl.WithServerLock(r.Id, func() error {
			// The race-safe authority. The identical check above the guard is
			// only an early rejection — the server's state can change between
			// the two, and this one runs with the lock held, so it is the one
			// that decides. Do not delete it in favour of the hoisted copy.
			srv, err := s.ownServer(opCtx, r.Id)
			if err != nil {
				return err
			}
			if restoreBlockedByState(srv.State) {
				return status.Error(codes.FailedPrecondition, restoreStoppedFirstText)
			}
			// The safety snapshot of the files the restore replaces, kept 72
			// hours as "Before restore": restoring it undoes the restore
			// (ADR-0102 §5, R-N4 B5). Taken under the lock, after the state
			// check, so it is of the stopped server the restore will
			// overwrite. No snapshot, no restore — the operation never goes
			// ahead without one. The refusal can land after the handoff, when
			// the panel already said "Restore started", so it is also written
			// to the server's activity log, where the owner can read it.
			//
			// A server with no data directory on its node is the exception
			// (the node says so: backup.ErrNoData): there is nothing to save,
			// and refusing would leave a server whose
			// files are gone (a failed earlier restore, a lost directory) with
			// no way back to any backup — before B5 the restore recreated the
			// directory. It is restored without a snapshot, and that is
			// written to the activity log too.
			// snapshotID is the safety snapshot this restore took, "" for none.
			snapshotID := ""
			if s.takesSnapshots() {
				if meta, err := CreateAndRecordBackup(opCtx, s.router, s.backupStore, s.backupRetention, s.AutoBackupCap, r.Id, backup.KindPreop, backup.ReasonRestore); err == nil {
					snapshotID = meta.ID
				} else {
					auditCtx, cancelAudit := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
					defer cancelAudit()
					if !snapshotHasNoData(err) {
						log.Printf("RestoreBackup %s: safety snapshot: %v", r.Id, err)
						text := restoreSnapshotFailedText
						if isLowDisk(err) {
							text = snapshotLowDiskText
						}
						s.recordAudit(auditCtx, r.Id, "backup.restore_refused", text)
						audited = true
						return status.Error(codes.FailedPrecondition, text)
					}
					log.Printf("RestoreBackup %s: no data directory, nothing to snapshot; restoring without one", r.Id)
					s.recordAudit(auditCtx, r.Id, "backup.restore_without_snapshot", "the server had no data directory on its node, so there was nothing to save before the restore")
				}
			}
			// Its own deadline, fresh after the snapshot: on a large world the
			// snapshot alone can take much of backupOpTimeout, and the restore
			// must not inherit what is left of it.
			restoreCtx, cancelRestore := context.WithTimeout(context.WithoutCancel(ctx), s.backupOpTimeout)
			defer cancelRestore()
			if err := s.router.RestoreBackup(restoreCtx, r.Id, r.BackupId); err != nil {
				// The owning agent refused: the container runs (bak-01) —
				// woken on the node before this process heard of it, so the
				// check above passed. Same fact, same words as that check.
				if status.Code(err) == codes.FailedPrecondition {
					log.Printf("RestoreBackup %s: node refused: %v", r.Id, err)
					return status.Error(codes.FailedPrecondition, restoreStoppedFirstText)
				}
				// The node had room for the snapshot but not for the copy the
				// restore extracts next to the world (backup.ErrLowDisk). The
				// world is untouched, so the snapshot of it saves nothing — and
				// left for its 72 hours it holds a full world's size on a disk
				// already too full, refusing other servers' backups (eu-2,
				// 2026-10-16: 34 GB). It goes.
				if isLowDisk(err) {
					log.Printf("RestoreBackup %s: %v", r.Id, err)
					text := "restore: " + lowDiskText
					if snapshotID != "" {
						dropCtx, cancelDrop := context.WithTimeout(context.WithoutCancel(ctx), s.backupOpTimeout)
						defer cancelDrop()
						if derr := s.router.DeleteBackup(dropCtx, r.Id, snapshotID); derr != nil && !backupArchiveGone(derr) {
							log.Printf("RestoreBackup %s: removing the unneeded safety snapshot %s: %v", r.Id, snapshotID, derr)
						} else if derr := s.backupStore.DeleteBackup(dropCtx, snapshotID); derr != nil {
							log.Printf("RestoreBackup %s: removing the unneeded safety snapshot's row %s: %v", r.Id, snapshotID, derr)
						} else {
							text += " (the safety snapshot taken for it was removed again)"
						}
					}
					auditCtx, cancelAudit := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
					defer cancelAudit()
					s.recordAudit(auditCtx, r.Id, "backup.restore_refused", text)
					audited = true
					return status.Error(codes.FailedPrecondition, text)
				}
				return backupErr("restore", err)
			}
			// Built HERE, immediately before use — not hoisted above the
			// restore. context.WithTimeout anchors its deadline at CREATION,
			// not first use: a context created before the restore (which can
			// take minutes on the fast path, or up to backupHandoffWait on the
			// handoff path) would already be dead by the time recordAudit
			// runs, and InsertAudit's pgx Exec would fail immediately and be
			// silently swallowed — losing the audit record for exactly the
			// restore this task series exists to make survive. Same fix,
			// same reasoning as CreateBackup's select block above.
			auditCtx, cancelAudit := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
			defer cancelAudit()
			s.recordAudit(auditCtx, r.Id, "backup.restore", "")
			audited = true
			return nil
		})
		// Every restore that did not complete leaves a line in the server's
		// activity log with the reason the caller got. Past the handoff —
		// the normal case on a large world, now that a snapshot comes first —
		// the panel has already said "Restore started" and nothing else would
		// ever tell the owner, while a fresh "Before restore" row makes an
		// aborted restore look finished.
		if err != nil && !audited {
			log.Printf("RestoreBackup %s: %v", r.Id, err)
			auditCtx, cancelAudit := context.WithTimeout(context.WithoutCancel(ctx), s.auditWriteTimeout)
			s.recordAudit(auditCtx, r.Id, "backup.restore_failed", status.Convert(err).Message())
			cancelAudit()
		}
		// Free before the answer, as runAfterSnapshot does: release is safe
		// to call twice, and a caller's next guarded call must not hear "busy".
		release()
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			return nil, err
		}
		return &pb.RestoreBackupResponse{}, nil
	case <-time.After(s.backupHandoffWait):
		return nil, status.Error(codes.DeadlineExceeded,
			"restore still running; the server will be usable once it finishes")
	}
}

// DeleteBackup deletes a backup that is not kept: a kept one (SetBackupKept)
// is refused until it is unkept — by the owner, who alone keeps and unkeeps,
// so a member can't delete what the owner kept. The check and the delete run
// under the server's backup-row lock, so a Keep answered meanwhile is not
// deleted after it (R-N4 B9).
//
// Only one of this server's own rows is deleted: an id that is not among them
// is not found, without asking the node — the row delete below goes by a bare
// id, so the node's own check was all that kept another server's row out of
// reach. A node that answers "not found" for a row of this server keeps the
// row, as before: that answer does not prove the archive is gone (an agent
// says it when its backup root is missing or a stat failed — R-N4 B4+B5).
func (s *Service) DeleteBackup(ctx context.Context, r *pb.DeleteBackupRequest) (*pb.DeleteBackupResponse, error) {
	if err := s.ensureServer(ctx, r.Id); err != nil {
		return nil, err
	}
	unlock, err := backupRowLocks.lock(ctx, r.Id)
	if err != nil {
		return nil, status.Error(codes.Unavailable, keepBusyText)
	}
	defer unlock()
	rows, err := s.backupStore.ListBackups(ctx, r.Id)
	if err != nil {
		log.Printf("DeleteBackup: list %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	var row *backup.Backup
	for i := range rows {
		if rows[i].ID == r.BackupId {
			row = &rows[i]
		}
	}
	if row == nil {
		return nil, status.Error(codes.NotFound, "delete backup: backup not found")
	}
	if row.PinnedAt != nil {
		return nil, status.Error(codes.FailedPrecondition, keptDeleteText)
	}
	if err := s.router.DeleteBackup(ctx, r.Id, r.BackupId); err != nil {
		return nil, backupErr("delete backup", err)
	}
	if err := s.backupStore.DeleteBackup(ctx, r.BackupId); err != nil {
		log.Printf("DeleteBackup: store delete %q: %v", r.BackupId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.recordAudit(ctx, r.Id, "backup.delete", "")
	return &pb.DeleteBackupResponse{}, nil
}
