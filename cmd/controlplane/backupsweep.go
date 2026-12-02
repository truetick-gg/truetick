package main

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"mchost/internal/api"
	"mchost/internal/backup"
	"mchost/internal/lifecycle"
	"mchost/internal/scheduler"
	"mchost/internal/store"
)

// backupSweepConcurrency bounds how many snapshots run at once. A snapshot of a
// server on an agent node is an RPC plus a tar on that node, so the whole fleet
// must not be snapshotted simultaneously.
const backupSweepConcurrency = 2

// backupCheckEvery is how often the automatic-backup loop looks for servers
// that are due. It is how often the loop checks, not how often a server is
// backed up: a server is backed up only once its newest automatic backup is about
// dataPlane.backupInterval old (see backupDueSlack), so with the prod 24h
// interval a server whose backups succeed is backed up by the pass 24 hours
// after the one that backed it up last. A server whose attempts fail is
// retried with a growing wait (backupRetryWait).
const backupCheckEvery = time.Hour

// backupDueSlack is how far short of backupInterval a server's newest backup
// may be and still count as due. A backup's CreatedAt is when its tar
// finished, minutes after the pass that started it. Without the slack, the
// pass one interval later found it those minutes short, and the server waited
// for the pass after that. That made one automatic backup every 25 hours: 6.7
// a week, with the 7 kept reaching back 7.3 days. Half a check interval
// absorbs a tar of up to 30 minutes and keeps each server on the pass one
// interval after the one that last backed it up.
//
// The retry backoff takes the same slack (mayRetry), for the same reason and
// one more: main() creates the ticker when the loop starts and runs the first
// pass backupFirstPassDelay later, so the first tick comes 55 minutes after
// the first pass. A backup that failed there is retried at that tick, not an
// hour later.
const backupDueSlack = backupCheckEvery / 2

// backupFirstPassDelay is how long after process start the first pass runs.
// It is not zero because main() wires the agent nodes into the router
// (nodeReg.Reconcile) after this loop starts, and a pass before that fails
// every agent-node server with "unknown node". The delay also keeps a
// crash-looping or rolled-back process from starting multi-GB tars it will
// not live to finish. Five minutes is under the shortest gap between two
// promote tags so far (10.5 minutes, v2026.07.03-5 to v2026.07.03-6; tag
// times, not measured deploy times), so even back-to-back deploys leave the
// first pass time to start.
const backupFirstPassDelay = 5 * time.Minute

// backupDue reports whether a server needs an automatic backup at now, given
// the creation time of its newest automatic backup (zero newest = it has
// none; see newestAutoBackupAt). Its schedule lives in the backups table, so
// a restart forgets nothing. pass calls it with backupInterval less
// backupDueSlack.
func backupDue(now, newest time.Time, interval time.Duration) bool {
	return newest.IsZero() || now.Sub(newest) >= interval
}

// newestAutoBackupAt returns the creation time of the newest automatic backup
// (zero for none), whatever order the rows come in. Legacy rows count: most
// were taken by this loop before kinds were recorded. Manual, scheduled,
// pre-op, adopted and reaped backups do not (ADR-0102 §3): each now has its
// own retention bucket, so one taken today no longer stands in for the daily
// one — counted, a "Back up now" pushed the next daily backup back a day, and
// its daily bucket would lose that day.
func newestAutoBackupAt(rows []backup.Backup) time.Time {
	var newest time.Time
	for _, b := range rows {
		switch b.Kind {
		case backup.KindAuto, backup.KindLegacy, "":
		default:
			continue
		}
		if b.CreatedAt.After(newest) {
			newest = b.CreatedAt
		}
	}
	return newest
}

// autoBackups is the automatic backup loop, the "daily auto-backups" the panel
// and help promise. Its fields are the production bindings, set in main().
//
// It replaces a bare 24-hour time.Ticker that had no pass at startup and kept
// nothing about its last run. Every prod deploy recreates the control-plane
// container, so every deploy restarted that 24-hour wait. Judging by the
// promote tag times, from 2026-08-26 to 08-31 the process never lived 24
// hours, and no automatic backup ran for about a week. The due time now comes
// from the backups table.
type autoBackups struct {
	// interval is dataPlane.backupInterval: a server is due once its newest
	// automatic backup is at least this old, less backupDueSlack.
	interval time.Duration
	servers  func(ctx context.Context) ([]store.Server, error)
	// backups lists a server's rows in the central backups table.
	backups func(ctx context.Context, serverID string) ([]backup.Backup, error)
	moving  func(serverID string) bool // nil-safe, see runBackupSweep
	create  func(ctx context.Context, serverID string) error
	adopt   func(ctx context.Context, serverIDs []string) int // orphan-archive adoption; nil = off
	ping    func()                                            // dead-man switch (ADR-0030); nil = off
	// expire removes the snapshots taken before an operation whose 72 hours
	// have run out (api.DeleteExpiredSnapshots, ADR-0102 §5); nil = off.
	expire func(ctx context.Context, now time.Time) int
	// backoff holds back a server whose automatic backups keep failing (see
	// backupRetryWait). run sets it; with nil, as in a bare pass, a failed
	// server is tried again on the very next pass.
	backoff *failedBackups
}

// run runs a pass when start fires (in prod, backupFirstPassDelay after
// process start) and then one per tick (every backupCheckEvery), until ctx is
// done. Each pass is given the time it fired at.
func (a autoBackups) run(ctx context.Context, start, ticks <-chan time.Time) {
	a.backoff = newFailedBackups()
	select {
	case <-ctx.Done():
		return
	case now := <-start:
		a.pass(ctx, now)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticks:
			a.pass(ctx, now)
		}
	}
}

// pass backs up every eligible server that is due at now, adopts orphaned
// archives, and pings the dead-man switch when backupPassShouldPing says so.
func (a autoBackups) pass(ctx context.Context, now time.Time) {
	servers, err := a.servers(ctx)
	if err != nil {
		// Nothing was backed up, so this is not a completed pass and must not
		// ping. Before, this error was dropped, and the empty list counted as a
		// pass with nothing to do, which reported green.
		log.Printf("backup sweep: list servers: %v", err)
		return
	}
	// fresh counts the servers whose newest automatic backup is younger than the
	// interval, heldBack the due servers that wait out a backoff instead of
	// being attempted. Only due writes them, and runBackupSweep calls due on
	// this goroutine, before it starts that server's snapshot.
	var fresh, heldBack int
	due := func(c context.Context, serverID string) (bool, error) {
		rows, err := a.backups(c, serverID)
		if err != nil {
			return false, err
		}
		if !backupDue(now, newestAutoBackupAt(rows), a.interval-backupDueSlack) {
			fresh++
			return false, nil
		}
		if a.backoff != nil && !a.backoff.mayRetry(serverID, now, a.interval) {
			heldBack++
			return false, nil // its last attempts failed; still waiting out the backoff
		}
		return true, nil
	}
	create := a.create
	if a.backoff != nil {
		create = func(c context.Context, serverID string) error {
			err := a.create(c, serverID)
			if errors.Is(err, scheduler.ErrSkipped) {
				// Neither a success nor a failure: recording it as a success
				// would wipe a failing server's backoff streak.
				return err
			}
			if wait := a.backoff.record(serverID, now, err, a.interval); err != nil {
				log.Printf("scheduled backup %s: failed, next try in %s", serverID, wait)
			}
			return err
		}
	}
	// unchanged counts the servers skipped because their files have not changed
	// (ADR-0107). Written by runBackupSweep's snapshot goroutines. In the log
	// line, so a fingerprint that always matches — every server "unchanged",
	// no backup anywhere — shows as a number, not as silence.
	var unchanged atomic.Int64
	counted := create
	create = func(c context.Context, serverID string) error {
		err := counted(c, serverID)
		if errors.Is(err, errFilesUnchanged) {
			unchanged.Add(1)
		}
		return err
	}
	attempted, failed := runBackupSweep(ctx, servers, a.moving, due, create)
	log.Printf("backup sweep: %d ok, %d failed, %d unchanged", attempted-failed, failed, unchanged.Load())
	if a.adopt != nil {
		ids := make([]string, 0, len(servers))
		for _, s := range servers {
			ids = append(ids, s.ID)
		}
		if n := a.adopt(ctx, ids); n > 0 {
			log.Printf("backup sweep: adopted %d orphaned archive(s)", n)
		}
	}
	if a.expire != nil {
		if n := a.expire(ctx, now); n > 0 {
			log.Printf("backup sweep: removed %d expired snapshot(s)", n)
		}
	}
	// Dead-man-switch (ADR-0030): see backupPassShouldPing.
	if a.ping != nil && backupPassShouldPing(attempted, failed, heldBack, fresh) {
		a.ping()
	}
}

// backupPassShouldPing is the dead-man-switch rule (ADR-0030) for one pass of
// the automatic loop. attempted and failed are what runBackupSweep returned;
// heldBack counts the due servers left to wait out a backoff, and fresh the
// servers whose newest automatic backup is younger than the interval.
//
// A pass that attempted something pings unless every attempt failed: that is
// not a completed backup pass (I1, cluster-aware backups review 2026-07-26;
// backupSweepShouldPing). A pass that attempted nothing pings, with one
// exception: every server it looked at was due and waiting out a backoff.
// Nobody's backup is fresh then, and every recent attempt failed. That is a
// fleet-wide outage seen between retries, not a pass with nothing to do.
// Before this rule, such passes pinged. With the backoff they are most passes
// of an outage, and HC_PING_BACKUP stayed green while no backup succeeded
// anywhere (review of the due-by-age loop, 2026-09-23).
//
// Freshness is read from the backups table, not from this process's memory,
// so a restart keeps it. It counts automatic backups only (newestAutoBackupAt),
// so an owner's own backup cannot vouch for this loop.
// One server whose backups always fail, among servers whose backups succeed,
// still does not alarm: the others stay fresh. Each of its failures is
// logged. The switch says the loop runs and backups succeed somewhere; it
// does not say every server has a fresh backup.
func backupPassShouldPing(attempted, failed, heldBack, fresh int) bool {
	if attempted > 0 {
		return backupSweepShouldPing(attempted, failed)
	}
	return heldBack == 0 || fresh > 0
}

// runBackupSweep snapshots every eligible server via create, bounded to
// backupSweepConcurrency at a time. A server mid-install is skipped (no settled
// world yet), a server mid node-move is skipped (moving, nil-safe — see the
// comment at that check), a server that is not due is skipped (due, nil = every
// eligible server is due), and a failure on one server never stops the pass —
// one unreachable node must not cost the rest of the fleet its snapshots.
//
// It returns attempted (eligible servers the pass tried) and failed (how many
// of those errored), so the caller can log a one-line summary and decide
// whether the pass counts as "completed" for the dead-man-switch (see
// backupSweepShouldPing). Before this, the function always returned nil and
// main.go ignored even that, so a pass where every remote node was
// unreachable still reported success (I1, cluster-aware backups review
// 2026-07-26). A server whose due check errors is counted as attempted and
// failed, and is not snapshotted. A server whose create returns
// scheduler.ErrSkipped (another operation holds it) is not counted at all:
// counted as attempted and not failed, it read as a success, so one failing
// server plus one busy server pinged the dead-man switch green with no backup
// taken (R-N4 B2 delta review, M-2). It stays due for the next pass.
func runBackupSweep(ctx context.Context, servers []store.Server, moving func(serverID string) bool, due func(ctx context.Context, serverID string) (bool, error), create func(context.Context, string) error) (attempted, failed int) {
	sem := make(chan struct{}, backupSweepConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	skipped := 0
	for _, s := range servers {
		if s.State == lifecycle.StateInstalling.DBString() || s.State == lifecycle.StateInstallFailed.DBString() {
			continue
		}
		// A server mid node-move is skipped, not attempted: this sweep routes
		// by serverID, so it would snapshot the SOURCE node while inserting a
		// CENTRAL row — and servermove enumerated the backup list before this
		// archive existed, so the bytes never reach the target and the source
		// directory is deleted right after. That is a row in the customer's
		// backup list with nothing behind it (whole-branch review, IMPORTANT
		// 3). Skipping rather than counting a failure keeps the dead-man
		// switch honest too: nothing went wrong, this server simply is not
		// snapshottable this pass.
		if moving != nil && moving(s.ID) {
			log.Printf("scheduled backup %s: skipped, node move in flight", s.ID)
			continue
		}
		if due != nil {
			isDue, err := due(ctx, s.ID)
			if err != nil {
				// Do not back it up blind. With the database down, every
				// hourly pass would tar every server into an archive whose row
				// cannot be written. Count it as a failure so a pass that can
				// read nobody's history does not report green.
				log.Printf("scheduled backup %s: cannot read its backup history: %v", s.ID, err)
				attempted++
				mu.Lock() // failed is also written by the snapshot goroutines
				failed++
				mu.Unlock()
				continue
			}
			if !isDue {
				continue
			}
		}
		attempted++
		wg.Add(1)
		sem <- struct{}{}
		go func(id string) {
			defer wg.Done()
			defer func() { <-sem }()
			err := create(ctx, id)
			if err == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(err, scheduler.ErrSkipped) {
				skipped++ // guardedBackup logged why
				return
			}
			log.Printf("scheduled backup %s: %v", id, err)
			failed++
		}(s.ID)
	}
	wg.Wait()
	return attempted - skipped, failed
}

// backupSweepShouldPing reports whether a completed sweep pass should ping
// the backup dead-man-switch. It is false only when the pass attempted at
// least one snapshot and every single one failed — that is not a completed
// backup pass (e.g. every remote node unreachable, or every remote backup
// hitting the C2 timeout), and pinging anyway would report the outage as
// green. A vacuous pass (nothing eligible to back up) still pings: there is
// nothing to have failed.
func backupSweepShouldPing(attempted, failed int) bool {
	return attempted == 0 || failed < attempted
}

// guardedBackup runs do() for serverID only when it is safe to snapshot it:
// not mid-move, and not while another operation holds the per-server op guard
// (a backup, restore, rename or world change). It always releases a guard it
// acquired.
//
// It exists so the two paths that take scheduled snapshots share one rule. The
// nightly sweep had these checks inline; the user's Schedules tab (and
// RunScheduleNow) called CreateAndRecordBackup directly with neither (audit
// 2026-08-27), which meant:
//
//   - a snapshot could run while RestoreBackup was mid-swap (RemoveAll then
//     Rename), capturing a half-deleted world — and that archive then counted
//     against retention, evicting a real backup
//   - a snapshot could run during a node move, producing an archive on the
//     source box the move is about to deprovision: a row in the customer's
//     backup list with nothing behind it
//
// A skip returns scheduler.ErrSkipped, not nil: the Schedules tab records it
// as "skipped" (it read "ok" for a backup that was never taken — R-N4 B2
// review, I1), and the automatic sweep counts it as neither a success nor a
// failure (runBackupSweep).
func guardedBackup(
	serverID string,
	moving func(string) bool,
	tryAcquire func(string) (func(), bool),
	do func() error,
) error {
	if moving != nil && moving(serverID) {
		// moveInflight is also the rename latch (main.go), so "moving" covers
		// a rename in flight too.
		log.Printf("scheduled backup %s: skipped, server is being moved between nodes or renamed", serverID)
		return scheduler.Skip("the server was being moved to another node or renamed")
	}
	release, ok := tryAcquire(serverID)
	if !ok {
		log.Printf("scheduled backup %s: skipped, another operation holds the server's guard", serverID)
		return scheduler.Skip("another backup, restore, rename or world change was running for this server")
	}
	defer release()
	return do()
}

// guardedBackupFunc is guardedBackup as the snapshot step of the two automatic
// paths: the daily sweep (moving nil — runBackupSweep already filters moving
// servers) and backup schedules, on time or with Run now (moving =
// moveInflight.Moving). The guard belongs around the single snapshot, not the
// whole pass: a sweep snapshot and a user's CreateBackup/RestoreBackup on the
// SAME server at the same time is exactly what opGuard exists to prevent (two
// concurrent multi-GB tars on one node). A skip comes back as
// scheduler.ErrSkipped for the caller to record: "skipped" on a schedule,
// neither done nor failed in the sweep, where the server stays due and the
// next pass (an hour later) tries it again.
func guardedBackupFunc(moving func(string) bool, tryAcquire func(string) (func(), bool), backup func(context.Context, string) error) func(context.Context, string) error {
	return func(ctx context.Context, id string) error {
		return guardedBackup(id, moving, tryAcquire, func() error { return backup(ctx, id) })
	}
}

// backupRetryWait is how long a server waits for its next automatic backup
// attempt after n failed attempts in a row: backupCheckEvery after the first,
// twice as long after each further one, and never longer than interval.
//
// Without it a backup that cannot succeed (a node disk that fills up mid-tar,
// a file tar cannot read) would be retried on every hourly pass: 24 multi-GB
// tars a day on a node that also runs other customers' servers, where the old
// daily sweep made one. With it such a server is retried after 1, 2, 4, 8 and
// 16 hours and from then on once per interval. A transient failure, such as
// an agent restarting mid-backup, is still retried an hour later.
func backupRetryWait(n int, interval time.Duration) time.Duration {
	wait := backupCheckEvery
	// Stops doubling at the cap, so a long run of failures cannot overflow
	// time.Duration into a negative wait.
	for i := 1; i < n && wait < interval; i++ {
		wait *= 2
	}
	return min(wait, interval)
}

// failedBackups remembers, per server, how many automatic backups have failed
// in a row and when the last one was tried, for backupRetryWait. It is kept
// in memory on purpose: a restart forgets it, which costs at most one early
// retry per failing server.
type failedBackups struct {
	mu sync.Mutex // record runs on the sweep's snapshot goroutines
	m  map[string]failedBackup
}

type failedBackup struct {
	n    int       // failed attempts in a row
	last time.Time // time of the pass that made the last one
}

func newFailedBackups() *failedBackups {
	return &failedBackups{m: map[string]failedBackup{}}
}

// mayRetry reports whether serverID may be tried at now: it has no failure on
// record, or the wait after its last one has passed, less backupDueSlack so
// that the retry lands on the pass that far after the failure even when that
// pass comes a few minutes early.
func (f *failedBackups) mayRetry(serverID string, now time.Time, interval time.Duration) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	fb, ok := f.m[serverID]
	return !ok || now.Sub(fb.last) >= backupRetryWait(fb.n, interval)-backupDueSlack
}

// record notes the outcome of an attempt made by the pass that fired at at. A
// success forgets the server's failures. A failure adds one and returns how
// long the server now waits before its next try.
func (f *failedBackups) record(serverID string, at time.Time, err error, interval time.Duration) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.m, serverID)
		return 0
	}
	fb := f.m[serverID]
	fb.n++
	fb.last = at
	f.m[serverID] = fb
	return backupRetryWait(fb.n, interval)
}

// sweepBackupFunc is the backup the daily sweep takes: recorded as
// backup.KindAuto. scheduledBackupFunc is the one a backup schedule takes, on
// time or with "Run now": backup.KindScheduled. Both are named, not inline in
// main(), so the kind each path records is under test (ADR-0102: per-kind
// retention buckets by it).
//
// A server whose files have not changed since its newest automatic backup is
// not backed up again (ADR-0107): the sweep hears scheduler.ErrSkipped —
// neither a success, which would reset a failing server's backoff, nor a
// failure — and asks again next pass, so the first change brings the backup.
// errFilesUnchanged is the sweep's skip for a server whose files have not
// changed since its newest automatic backup (ADR-0107): scheduler.ErrSkipped,
// and told apart from the other skips so a pass can count it.
var errFilesUnchanged = scheduler.Skip("the server's files have not changed since its newest automatic backup")

func sweepBackupFunc(router api.RouterPort, st api.BackupStore, retention int, autoCap api.AutoBackupCap) func(context.Context, string) error {
	record := recordBackupFunc(router, st, retention, autoCap, backup.KindAuto)
	return func(ctx context.Context, id string) error {
		err := record(ctx, id)
		if api.IsBackupUnchanged(err) {
			return errFilesUnchanged
		}
		return err
	}
}

func scheduledBackupFunc(router api.RouterPort, st api.BackupStore, retention int, autoCap api.AutoBackupCap) func(context.Context, string) error {
	return recordBackupFunc(router, st, retention, autoCap, backup.KindScheduled)
}

func recordBackupFunc(router api.RouterPort, st api.BackupStore, retention int, autoCap api.AutoBackupCap, kind string) func(context.Context, string) error {
	return func(ctx context.Context, id string) error {
		_, err := api.CreateAndRecordBackup(ctx, router, st, retention, autoCap, id, kind, "")
		return err
	}
}
