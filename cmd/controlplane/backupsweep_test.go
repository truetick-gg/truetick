package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"mchost/internal/backup"
	"mchost/internal/lifecycle"
	"mchost/internal/scheduler"
	"mchost/internal/store"
)

// Каждый пригодный сервер снапшотится ровно один раз, независимо от ноды:
// до фикса свип снимал снапшот локально и для удалённых серверов молча
// не создавал ничего.
func TestBackupSweepCoversEveryEligibleServer(t *testing.T) {
	servers := []store.Server{
		{ID: "local-1", NodeID: "na-1", State: "running"},
		{ID: "remote-1", NodeID: "eu-1", State: "hibernated"},
		{ID: "remote-2", NodeID: "na-2", State: "running"},
	}
	var mu sync.Mutex
	var got []string
	attempted, failed := runBackupSweep(context.Background(), servers, nil, nil, func(_ context.Context, id string) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, id)
		return nil
	})
	if attempted != 3 || failed != 0 {
		t.Fatalf("attempted=%d failed=%d, want 3/0", attempted, failed)
	}
	if len(got) != 3 {
		t.Fatalf("snapshotted %v, want all three", got)
	}
}

// Сервер в процессе установки пропускается: мира ещё нет.
func TestBackupSweepSkipsInstalling(t *testing.T) {
	servers := []store.Server{
		{ID: "s1", State: lifecycle.StateInstalling.DBString()},
		{ID: "s2", State: lifecycle.StateInstallFailed.DBString()},
		{ID: "s3", State: "running"},
	}
	var mu sync.Mutex
	var got []string
	attempted, failed := runBackupSweep(context.Background(), servers, nil, nil, func(_ context.Context, id string) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, id)
		return nil
	})
	if attempted != 1 || failed != 0 {
		t.Fatalf("attempted=%d failed=%d, want 1/0", attempted, failed)
	}
	if len(got) != 1 || got[0] != "s3" {
		t.Fatalf("snapshotted %v, want only s3", got)
	}
}

// Падение одного сервера не должно останавливать проход: иначе одна
// недоступная нода лишает снапшотов весь флот.
func TestBackupSweepContinuesAfterFailure(t *testing.T) {
	servers := []store.Server{
		{ID: "bad", State: "running"},
		{ID: "good", State: "running"},
	}
	var mu sync.Mutex
	var got []string
	attempted, failed := runBackupSweep(context.Background(), servers, nil, nil, func(_ context.Context, id string) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, id)
		if id == "bad" {
			return errors.New("node unreachable")
		}
		return nil
	})
	if len(got) != 2 {
		t.Fatalf("attempted %v, want both", got)
	}
	if attempted != 2 || failed != 1 {
		t.Fatalf("attempted=%d failed=%d, want 2/1", attempted, failed)
	}
}

// Одновременных снапшотов не больше двух: удалённый снапшот — это RPC + tar
// на чужой ноде, разом по всему флоту его снимать нельзя.
//
// runBackupSweep must not return until every launched goroutine has finished
// (it waits on a WaitGroup), so create's <-done can't be unblocked from the
// same goroutine that calls runBackupSweep -- that would deadlock forever
// (the call never returns to reach a following close(done)). Instead the
// sweep runs in its own goroutine, and this goroutine closes done once it has
// observed the concurrency bound being hit, then waits for the sweep to
// actually finish before reading max.
func TestBackupSweepBoundsConcurrency(t *testing.T) {
	var servers []store.Server
	for i := 0; i < 8; i++ {
		servers = append(servers, store.Server{ID: string(rune('a' + i)), State: "running"})
	}
	var mu sync.Mutex
	cur, max := 0, 0
	done := make(chan struct{})
	sweepFinished := make(chan struct{})
	go func() {
		defer close(sweepFinished)
		_, _ = runBackupSweep(context.Background(), servers, nil, nil, func(_ context.Context, _ string) error {
			mu.Lock()
			cur++
			if cur > max {
				max = cur
			}
			mu.Unlock()
			<-done
			mu.Lock()
			cur--
			mu.Unlock()
			return nil
		})
	}()
	// Give the first batch time to pile up against the concurrency bound
	// before releasing them.
	time.Sleep(50 * time.Millisecond)
	close(done)
	select {
	case <-sweepFinished:
	case <-time.After(5 * time.Second):
		t.Fatal("runBackupSweep did not return after done was closed -- wait-for-all contract broken")
	}
	if max > 2 {
		t.Fatalf("max concurrent = %d, want <= 2", max)
	}
}

// ── I1: backupSweepShouldPing ────────────────────────────────────────────────
// A sweep pass where every attempted server failed must not ping the
// dead-man-switch — before this, main.go called backupPing() unconditionally
// regardless of the (previously discarded) sweep outcome, so a systemic
// failure (every remote node unreachable, or every remote backup hitting the
// C2 timeout) reported as green.

func TestBackupSweepShouldPingAllSucceeded(t *testing.T) {
	if !backupSweepShouldPing(3, 0) {
		t.Fatal("should ping when every attempt succeeded")
	}
}

func TestBackupSweepShouldPingPartialFailure(t *testing.T) {
	if !backupSweepShouldPing(3, 1) {
		t.Fatal("should ping when at least one attempt succeeded")
	}
}

func TestBackupSweepShouldNotPingTotalFailure(t *testing.T) {
	if backupSweepShouldPing(3, 3) {
		t.Fatal("must NOT ping when every attempted backup failed")
	}
}

func TestBackupSweepShouldPingNothingEligible(t *testing.T) {
	if !backupSweepShouldPing(0, 0) {
		t.Fatal("should ping a vacuous pass (nothing eligible to back up)")
	}
}

// TestBackupSweepSkipsMovingServers is the automated half of the
// whole-branch review's IMPORTANT 3: the nightly sweep routes by serverID, so
// mid-move it snapshots the SOURCE node while inserting a CENTRAL backup row
// — and servermove has already enumerated the backup list by then, so that
// archive is never copied to the target and the source directory is deleted.
// The result is a row in the customer's backup list whose bytes are gone.
// A moving server is skipped entirely: not attempted, and therefore not
// counted as a failure against the dead-man-switch either.
func TestBackupSweepSkipsMovingServers(t *testing.T) {
	servers := []store.Server{
		{ID: "s1", State: "hibernated"},
		{ID: "s2", State: "hibernated"},
	}
	var mu sync.Mutex
	var got []string
	attempted, failed := runBackupSweep(context.Background(), servers,
		func(serverID string) bool { return serverID == "s2" },
		nil,
		func(_ context.Context, id string) error {
			mu.Lock()
			got = append(got, id)
			mu.Unlock()
			return nil
		})
	if len(got) != 1 || got[0] != "s1" {
		t.Fatalf("only the non-moving server may be snapshotted, got %v", got)
	}
	if attempted != 1 || failed != 0 {
		t.Fatalf("attempted=%d failed=%d, want 1/0 — a skipped server is not an attempt and not a failure", attempted, failed)
	}
}

// The nightly sweep takes the per-server op guard and skips servers that are
// mid-move. A user's SCHEDULED backup (Schedules tab, and RunScheduleNow) went
// straight to CreateAndRecordBackup with neither check (audit 2026-08-27).
//
// Both consequences are real:
//   - tarring a world while RestoreBackup is mid-swap (it does RemoveAll then
//     Rename) captures a half-deleted world — and that archive then counts
//     against retention, evicting a real one
//   - tarring during a node move produces a snapshot on the source box that the
//     move is about to deprovision: a row in the customer's backup list with
//     nothing behind it
func TestGuardedBackupSkipsWhenAnotherOpIsInFlight(t *testing.T) {
	ran := false
	released := false
	err := guardedBackup("s1",
		func(string) bool { return false },
		func(string) (func(), bool) { return nil, false }, // guard held by someone else
		func() error { ran = true; return nil },
	)
	// A skip, not a failure and not a success: the Schedules tab records it as
	// "skipped" (it read "ok" for a backup never taken — R-N4 B2 review, I1).
	if !errors.Is(err, scheduler.ErrSkipped) {
		t.Fatalf("a skipped backup must say it was skipped, got %v", err)
	}
	if ran {
		t.Error("backed up while another backup/restore was in flight on the same server")
	}
	if released {
		t.Error("released a guard it never acquired")
	}
}

func TestGuardedBackupSkipsMovingServer(t *testing.T) {
	ran := false
	acquired := false
	err := guardedBackup("s1",
		func(string) bool { return true }, // moving
		func(string) (func(), bool) { acquired = true; return func() {}, true },
		func() error { ran = true; return nil },
	)
	if !errors.Is(err, scheduler.ErrSkipped) {
		t.Fatalf("a skipped backup must say it was skipped, got %v", err)
	}
	if ran {
		t.Error("snapshotted a server mid-move — the source box is about to be deprovisioned")
	}
	if acquired {
		t.Error("took the op guard for a server it was not going to back up")
	}
}

// The Schedules tab end to end, through the same guardedBackupFunc main wires
// as the schedule's Backup action: a schedule that fires while another
// operation holds the server — or while it is moved or renamed — records
// "skipped" with the reason, not "ok" for a backup that was never taken
// (R-N4 B2 review, I1).
func TestScheduledBackupSkippedRecordsSkipped(t *testing.T) {
	for _, c := range []struct {
		name       string
		moving     bool
		guardFree  bool
		wantReason string
	}{
		{"guard held", false, false, "another backup, restore, rename or world change was running for this server"},
		{"moving or renaming", true, true, "the server was being moved to another node or renamed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ran := false
			a := scheduler.Actions{Backup: guardedBackupFunc(
				func(string) bool { return c.moving },
				func(string) (func(), bool) {
					if c.guardFree {
						return func() {}, true
					}
					return nil, false
				},
				func(context.Context, string) error { ran = true; return nil })}
			status, msg := scheduler.Execute(context.Background(), a, store.Schedule{Kind: scheduler.KindBackup, ServerID: "s1"})
			if status != "skipped" || msg != c.wantReason || ran {
				t.Fatalf("status=%q msg=%q ran=%v, want skipped with %q and no backup", status, msg, ran, c.wantReason)
			}
		})
	}
}

// The automatic sweep counts a skip as neither a success nor a failure
// (R-N4 B2 delta review, M-2). Counted as a success, one server whose backup
// failed plus one that was merely busy pinged the dead-man switch green with
// no backup taken, and the skip wiped the busy server's own failure streak,
// bringing its next retry forward.
func TestBackupPassCountsASkipAsNothing(t *testing.T) {
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	servers, backups := fixedFleet(
		[]store.Server{{ID: "failing", State: "hibernated"}, {ID: "busy", State: "hibernated"}},
		map[string][]backup.Backup{})
	pinged := 0
	busyErr := errBackupTest // the busy server's first pass fails, its second is skipped
	a := autoBackups{
		interval: 24 * time.Hour,
		servers:  servers,
		backups:  backups,
		backoff:  newFailedBackups(),
		ping:     func() { pinged++ },
		create: func(_ context.Context, id string) error {
			if id == "busy" {
				return busyErr
			}
			return errBackupTest
		},
	}
	a.pass(context.Background(), now)
	if pinged != 0 {
		t.Fatalf("pinged %d time(s) on a pass where every backup failed", pinged)
	}

	// An hour later both may retry; the busy one is skipped this time.
	busyErr = scheduler.Skip("another operation holds the server")
	a.pass(context.Background(), now.Add(time.Hour))
	if pinged != 0 {
		t.Fatal("pinged green on a pass that took no backup: the skip counted as a success")
	}
	if fb := a.backoff.m["busy"]; fb.n != 1 || !fb.last.Equal(now) {
		t.Fatalf("busy server's failure streak = %+v, want the one failure of the first pass kept (a skip is not a success)", fb)
	}
}

// runBackupSweep itself: a skip is neither attempted nor failed.
func TestRunBackupSweepDoesNotCountASkip(t *testing.T) {
	servers := []store.Server{{ID: "ok", State: "hibernated"}, {ID: "busy", State: "hibernated"}}
	attempted, failed := runBackupSweep(context.Background(), servers, nil, nil, func(_ context.Context, id string) error {
		if id == "busy" {
			return scheduler.Skip("another operation holds the server")
		}
		return nil
	})
	if attempted != 1 || failed != 0 {
		t.Fatalf("attempted=%d failed=%d, want 1 and 0 (the skip counted as neither)", attempted, failed)
	}
}

func TestGuardedBackupRunsAndAlwaysReleases(t *testing.T) {
	released := 0
	ran := false
	err := guardedBackup("s1",
		func(string) bool { return false },
		func(string) (func(), bool) { return func() { released++ }, true },
		func() error { ran = true; return nil },
	)
	if err != nil || !ran {
		t.Fatalf("ran=%v err=%v, want ran with no error", ran, err)
	}
	if released != 1 {
		t.Errorf("guard released %d times, want 1", released)
	}
}

// A failing backup must still release the guard, or that server can never be
// backed up or restored again until the process restarts.
func TestGuardedBackupReleasesOnFailure(t *testing.T) {
	released := 0
	err := guardedBackup("s1",
		func(string) bool { return false },
		func(string) (func(), bool) { return func() { released++ }, true },
		func() error { return errBackupTest },
	)
	if err == nil {
		t.Fatal("the failure was swallowed")
	}
	if released != 1 {
		t.Errorf("guard released %d times after a failure, want 1", released)
	}
}

var errBackupTest = errors.New("snapshot failed")

// ── automatic backups: due by age, pass at startup, check every hour ────────
// The "daily auto-backups" the panel promises used to be a bare 24-hour
// time.Ticker with no pass at startup and nothing persisted about the last
// run. Every prod deploy recreates the control-plane container and so restarted
// that 24-hour wait. Judging by the promote tag times, from 2026-08-26 to 08-31
// the process never lived 24 hours, and no automatic backup ran for roughly a
// week (again 09-18 -> 09-22, about 4 days). The schedule now lives in the
// backups table itself: a pass shortly after startup and then every hour backs
// up each server whose newest backup is at least backupInterval old, or which
// has none.

func TestBackupDue(t *testing.T) {
	now := time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, tc := range []struct {
		name   string
		newest time.Time
		want   bool
	}{
		{"no backup at all", time.Time{}, true},
		{"older than the interval", now.Add(-25 * time.Hour), true},
		{"exactly one interval old", now.Add(-day), true},
		{"a second short of the interval", now.Add(-day + time.Second), false},
		{"taken an hour ago", now.Add(-time.Hour), false},
	} {
		if got := backupDue(now, tc.newest, day); got != tc.want {
			t.Errorf("%s: backupDue = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Only automatic (and legacy) backups set the daily clock (ADR-0102 §3): a
// "Back up now" an hour ago no longer postpones the daily backup. Counted, it
// did — and with each kind in its own retention bucket, the daily bucket would
// have lost that day.
func TestAutoBackupClockCountsOnlyAutomaticBackups(t *testing.T) {
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	servers, backups := fixedFleet(
		[]store.Server{{ID: "owner-busy", State: "hibernated"}, {ID: "legacy-fresh", State: "hibernated"}},
		map[string][]backup.Backup{
			"owner-busy": {
				{ID: "d", ServerID: "owner-busy", CreatedAt: now.Add(-25 * time.Hour), Kind: backup.KindAuto},
				{ID: "m", ServerID: "owner-busy", CreatedAt: now.Add(-time.Hour), Kind: backup.KindManual},
				{ID: "s", ServerID: "owner-busy", CreatedAt: now.Add(-2 * time.Hour), Kind: backup.KindScheduled},
				{ID: "p", ServerID: "owner-busy", CreatedAt: now.Add(-3 * time.Hour), Kind: backup.KindPreop},
				{ID: "a", ServerID: "owner-busy", CreatedAt: now.Add(-4 * time.Hour), Kind: backup.KindAdopted},
				{ID: "r", ServerID: "owner-busy", CreatedAt: now.Add(-5 * time.Hour), Kind: backup.KindReaped},
			},
			"legacy-fresh": {{ID: "l", ServerID: "legacy-fresh", CreatedAt: now.Add(-time.Hour), Kind: backup.KindLegacy}},
		})
	rec := &createRecorder{}
	a := autoBackups{interval: 24 * time.Hour, servers: servers, backups: backups, create: rec.create}
	a.pass(context.Background(), now)
	if got := rec.sorted(); !reflect.DeepEqual(got, []string{"owner-busy"}) {
		t.Fatalf("backed up %v, want [owner-busy]: its newest automatic backup is 25 h old (the newer manual, scheduled, pre-op, recovered and reaped ones do not count), while legacy-fresh's legacy one an hour ago does", got)
	}
}

// createRecorder records the servers a pass snapshots. create runs on the
// sweep's goroutines, hence the mutex.
type createRecorder struct {
	mu  sync.Mutex
	ids []string
}

func (r *createRecorder) create(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, id)
	return nil
}

func (r *createRecorder) sorted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string(nil), r.ids...)
	sort.Strings(out)
	return out
}

// fixedFleet serves a fixed server list and a fixed backups table (rows
// newest-first, as store.ListBackups returns them).
func fixedFleet(servers []store.Server, rows map[string][]backup.Backup) (func(context.Context) ([]store.Server, error), func(context.Context, string) ([]backup.Backup, error)) {
	return func(context.Context) ([]store.Server, error) { return servers, nil },
		func(_ context.Context, id string) ([]backup.Backup, error) { return rows[id], nil }
}

func waitForPass(t *testing.T, passDone <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-passDone:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

// The control plane was just redeployed. One server's newest backup is 25
// hours old (the previous process was restarted before its 24-hour ticker ever
// fired), one was backed up an hour ago, one has never been backed up. The
// first pass must run without waiting for any tick and back up exactly the
// two that are due.
func TestSweepRunsAtStartup(t *testing.T) {
	now := time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC)
	servers, backups := fixedFleet(
		[]store.Server{
			{ID: "stale", NodeID: "eu-4", State: "running"},
			{ID: "fresh", NodeID: "na-1", State: "hibernated"},
			{ID: "never", NodeID: "eu-1", State: "hibernated"},
		},
		map[string][]backup.Backup{
			"stale": {{ID: "b-stale", ServerID: "stale", CreatedAt: now.Add(-25 * time.Hour)}},
			"fresh": {{ID: "b-fresh", ServerID: "fresh", CreatedAt: now.Add(-time.Hour)}},
		})
	rec := &createRecorder{}
	passDone := make(chan struct{}, 1)
	a := autoBackups{
		interval: 24 * time.Hour,
		servers:  servers,
		backups:  backups,
		create:   rec.create,
		adopt:    func(context.Context, []string) int { passDone <- struct{}{}; return 0 },
	}
	start := make(chan time.Time, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	// nil ticks: the hourly ticker never fires in this test — the first pass
	// must not wait for it.
	go func() { defer close(done); a.run(ctx, start, nil) }()
	defer func() { cancel(); <-done }()

	start <- now
	waitForPass(t, passDone, "no pass ran at startup: the first automatic backup waited for a tick, which every deploy resets")
	if got := rec.sorted(); !reflect.DeepEqual(got, []string{"never", "stale"}) {
		t.Fatalf("startup pass backed up %v, want exactly [never stale] (the one backed up an hour ago is not due)", got)
	}
}

// A server backed up 23 hours before startup is not due at the startup pass.
// An hour later it is, and the hourly tick must catch it then, not a whole
// backupInterval later.
func TestSweepRunsAgainOnEveryTick(t *testing.T) {
	start := time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC)
	servers, backups := fixedFleet(
		[]store.Server{{ID: "s1", State: "running"}},
		map[string][]backup.Backup{"s1": {{ID: "b1", ServerID: "s1", CreatedAt: start.Add(-23 * time.Hour)}}})
	rec := &createRecorder{}
	passDone := make(chan struct{}, 2)
	a := autoBackups{
		interval: 24 * time.Hour,
		servers:  servers,
		backups:  backups,
		create:   rec.create,
		adopt:    func(context.Context, []string) int { passDone <- struct{}{}; return 0 },
	}
	startCh, ticks := make(chan time.Time, 1), make(chan time.Time, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.run(ctx, startCh, ticks) }()

	startCh <- start
	waitForPass(t, passDone, "no pass ran at startup")
	if got := rec.sorted(); len(got) != 0 {
		t.Fatalf("backed up %v 23 hours after its last backup, want no backup yet", got)
	}
	ticks <- start.Add(time.Hour)
	waitForPass(t, passDone, "the hourly tick did not run a pass")
	if got := rec.sorted(); !reflect.DeepEqual(got, []string{"s1"}) {
		t.Fatalf("hourly pass backed up %v, want [s1] (now 24 hours since its last backup)", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not stop after its context was cancelled")
	}
}

// A server that is not due is skipped, not attempted: the pass summary and
// the dead-man switch count only real attempts.
func TestBackupSweepAttemptsOnlyDueServers(t *testing.T) {
	servers := []store.Server{{ID: "due", State: "running"}, {ID: "fresh", State: "running"}}
	rec := &createRecorder{}
	attempted, failed := runBackupSweep(context.Background(), servers, nil,
		func(_ context.Context, id string) (bool, error) { return id == "due", nil },
		rec.create)
	if got := rec.sorted(); !reflect.DeepEqual(got, []string{"due"}) {
		t.Fatalf("snapshotted %v, want only [due]", got)
	}
	if attempted != 1 || failed != 0 {
		t.Fatalf("attempted=%d failed=%d, want 1/0: a server that is not due is not an attempt", attempted, failed)
	}
}

// A server whose backup history cannot be read is not snapshotted blind. With
// the database down, every hourly pass would otherwise tar every server into
// an archive whose row cannot be written. It counts as a failed attempt, so a
// pass that could read nobody's history does not ping the dead-man switch.
func TestBackupPassCountsUnreadableHistoryAsFailure(t *testing.T) {
	rec := &createRecorder{}
	pinged := 0
	a := autoBackups{
		interval: 24 * time.Hour,
		servers: func(context.Context) ([]store.Server, error) {
			return []store.Server{{ID: "s1", State: "running"}}, nil
		},
		backups: func(context.Context, string) ([]backup.Backup, error) { return nil, errors.New("db down") },
		create:  rec.create,
		ping:    func() { pinged++ },
	}
	a.pass(context.Background(), time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC))
	if got := rec.sorted(); len(got) != 0 {
		t.Fatalf("snapshotted %v without knowing whether it was due", got)
	}
	if pinged != 0 {
		t.Fatal("pinged the dead-man switch after a pass whose only attempt failed")
	}
}

// A pass that cannot list the servers backed up nothing. It must not report
// green. Before, main.go dropped this error, and the empty list counted as a
// pass with nothing to do, which pings.
func TestBackupPassListFailureDoesNotPing(t *testing.T) {
	rec := &createRecorder{}
	pinged := 0
	a := autoBackups{
		interval: 24 * time.Hour,
		servers:  func(context.Context) ([]store.Server, error) { return nil, errors.New("db down") },
		backups:  func(context.Context, string) ([]backup.Backup, error) { return nil, nil },
		create:   rec.create,
		ping:     func() { pinged++ },
	}
	a.pass(context.Background(), time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC))
	if pinged != 0 {
		t.Fatal("pinged the dead-man switch after a pass that could not list the servers")
	}
}

// Most hourly passes find nothing due. Every server has a backup younger
// than backupInterval, which is the healthy state, and the dead-man switch
// must hear about it. Otherwise it would alarm on 23 passes out of 24.
func TestBackupPassPingsWhenEveryServerIsFresh(t *testing.T) {
	now := time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC)
	servers, backups := fixedFleet(
		[]store.Server{{ID: "s1", State: "running"}},
		map[string][]backup.Backup{"s1": {{ID: "b1", ServerID: "s1", CreatedAt: now.Add(-time.Hour)}}})
	rec := &createRecorder{}
	pinged := 0
	a := autoBackups{interval: 24 * time.Hour, servers: servers, backups: backups, create: rec.create, ping: func() { pinged++ }}
	a.pass(context.Background(), now)
	if got := rec.sorted(); len(got) != 0 {
		t.Fatalf("backed up %v, want nothing (every server is fresh)", got)
	}
	if pinged != 1 {
		t.Fatalf("pinged %d times, want 1: nothing due is a healthy pass", pinged)
	}
}

// A server whose automatic backup keeps failing (a node disk that fills up
// mid-tar, a file tar cannot read) must not be re-tarred on every hourly pass.
// That would be 24 multi-GB attempts a day on a node that also runs other
// customers' servers, where the old daily sweep made one. After each failure
// the server waits twice as long as the last time: it is tried at +0h, +1h,
// +3h and +7h, and at no pass in between.
func TestFailingAutoBackupBacksOff(t *testing.T) {
	t0 := time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC)
	servers, backups := fixedFleet(
		[]store.Server{{ID: "broken", State: "running"}},
		map[string][]backup.Backup{"broken": {{ID: "b0", ServerID: "broken", CreatedAt: t0.Add(-48 * time.Hour)}}})
	var mu sync.Mutex
	attempts := 0
	passDone := make(chan struct{}, 1)
	a := autoBackups{
		interval: 24 * time.Hour,
		servers:  servers,
		backups:  backups,
		create: func(context.Context, string) error {
			mu.Lock()
			defer mu.Unlock()
			attempts++
			return errors.New("write /srv/mchost/backups/broken/x.tar.gz.part: no space left on device")
		},
		adopt: func(context.Context, []string) int { passDone <- struct{}{}; return 0 },
	}
	start, ticks := make(chan time.Time, 1), make(chan time.Time, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.run(ctx, start, ticks) }()
	defer func() { cancel(); <-done }()

	// Attempts so far after the pass at t0 + i hours.
	for i, want := range []int{1, 2, 2, 3, 3, 3, 3, 4} {
		at := t0.Add(time.Duration(i) * time.Hour)
		if i == 0 {
			start <- at
		} else {
			ticks <- at
		}
		waitForPass(t, passDone, fmt.Sprintf("no pass ran at +%dh", i))
		mu.Lock()
		got := attempts
		mu.Unlock()
		if got != want {
			t.Fatalf("after the pass at +%dh: %d attempts, want %d (tried at +0h, +1h, +3h, +7h only)", i, got, want)
		}
	}
}

// The wait after the n-th failure in a row: one check interval, doubling per
// further failure, never longer than backupInterval itself, so a server that
// can never be backed up is still tried about once a day like before. A
// shift that runs past the cap would overflow time.Duration and turn the wait
// negative, which would mean "retry on every pass" again.
func TestBackupRetryWait(t *testing.T) {
	day := 24 * time.Hour
	for _, tc := range []struct {
		n        int
		interval time.Duration
		want     time.Duration
	}{
		{1, day, time.Hour},
		{2, day, 2 * time.Hour},
		{3, day, 4 * time.Hour},
		{4, day, 8 * time.Hour},
		{5, day, 16 * time.Hour},
		{6, day, day},
		{7, day, day},
		{100, day, day},
		{1, 30 * time.Minute, 30 * time.Minute},
	} {
		if got := backupRetryWait(tc.n, tc.interval); got != tc.want {
			t.Errorf("backupRetryWait(%d, %s) = %s, want %s", tc.n, tc.interval, got, tc.want)
		}
	}
}

// A success forgets the failures: the next failure waits one check interval
// again, not the doubled wait the earlier run of failures had built up. And
// the count belongs to one server: another server's failures never delay it.
func TestFailedBackupsForgetOnSuccess(t *testing.T) {
	t0 := time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC)
	day := 24 * time.Hour
	boom := errors.New("snapshot failed")
	f := newFailedBackups()

	if !f.mayRetry("s1", t0, day) {
		t.Fatal("a server that never failed must be tried")
	}
	f.record("s1", t0, boom, day)
	f.record("s1", t0.Add(time.Hour), boom, day) // second failure in a row: next wait 2h
	if f.mayRetry("s1", t0.Add(2*time.Hour), day) {
		t.Fatal("tried again one hour after its second failure in a row, want a two-hour wait")
	}
	if !f.mayRetry("other", t0.Add(2*time.Hour), day) {
		t.Fatal("another server's failures delayed a server that never failed")
	}

	f.record("s1", t0.Add(3*time.Hour), nil, day)
	if !f.mayRetry("s1", t0.Add(3*time.Hour), day) {
		t.Fatal("a server that just succeeded must not be held back")
	}
	f.record("s1", t0.Add(4*time.Hour), boom, day) // first failure since the success
	if !f.mayRetry("s1", t0.Add(5*time.Hour), day) {
		t.Fatal("the first failure after a success must wait one check interval, not the wait built up before the success")
	}
}

// ── the dead-man switch through a fleet-wide outage ─────────────────────────

// fleetSim is a fleet and its central backups table, for driving run()
// through many passes. A create fails for a server in failing. For any other
// server it adds a row whose CreatedAt is tarTime after the pass that made it:
// CreatedAt is when the tar finished, not when the pass started it. Rows
// persist from one drive to the next, as the table does across a restart.
type fleetSim struct {
	tarTime time.Duration
	ends    chan struct{} // one per finished pass

	mu      sync.Mutex
	clock   time.Time // the time of the pass in progress
	servers []store.Server
	rows    map[string][]backup.Backup // newest first, as store.ListBackups returns them
	failing map[string]bool
	events  []string // in order: "create <id>" per attempt, "end" as a pass finishes, "ping"
}

func newFleetSim(tarTime time.Duration) *fleetSim {
	return &fleetSim{tarTime: tarTime, ends: make(chan struct{}, 1), rows: map[string][]backup.Backup{}, failing: map[string]bool{}}
}

// add puts a server in the fleet with one backup, taken at newest.
func (f *fleetSim) add(id string, newest time.Time) {
	f.servers = append(f.servers, store.Server{ID: id, State: "hibernated"})
	f.rows[id] = []backup.Backup{{ID: id + "-0", ServerID: id, CreatedAt: newest}}
}

func (f *fleetSim) log(event string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
}

func (f *fleetSim) listServers(context.Context) ([]store.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.Server(nil), f.servers...), nil
}

func (f *fleetSim) listBackups(_ context.Context, id string) ([]backup.Backup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]backup.Backup(nil), f.rows[id]...), nil
}

func (f *fleetSim) create(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "create "+id)
	if f.failing[id] {
		return errors.New("write /srv/mchost/backups/" + id + "/x.tar.gz.part: no space left on device")
	}
	b := backup.Backup{ID: fmt.Sprintf("%s-%d", id, len(f.rows[id])), ServerID: id, CreatedAt: f.clock.Add(f.tarTime)}
	f.rows[id] = append([]backup.Backup{b}, f.rows[id]...)
	return nil
}

// simPass is what one pass did: how many backups it attempted, and whether it
// pinged the dead-man switch.
type simPass struct {
	at       time.Time
	attempts int
	pinged   bool
}

// drive runs a over this fleet as a freshly started process would: one pass
// at each of times, the first as the start pass and the rest as ticks. It
// returns what each pass did.
func (f *fleetSim) drive(t *testing.T, a autoBackups, times []time.Time) []simPass {
	t.Helper()
	a.servers, a.backups, a.create = f.listServers, f.listBackups, f.create
	a.adopt = func(context.Context, []string) int { f.log("end"); f.ends <- struct{}{}; return 0 }
	a.ping = func() { f.log("ping") }
	f.mu.Lock()
	from := len(f.events)
	f.mu.Unlock()

	func() {
		start, ticks := make(chan time.Time, 1), make(chan time.Time, 1)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); a.run(ctx, start, ticks) }()
		// A pass pings after its adopt call, and run returns only after that
		// pass, so once done is closed every ping is in the log.
		defer func() { cancel(); <-done }()
		for i, at := range times {
			f.mu.Lock()
			f.clock = at
			f.mu.Unlock()
			if i == 0 {
				start <- at
			} else {
				ticks <- at
			}
			waitForPass(t, f.ends, "no pass ran at "+at.Format(time.RFC3339))
		}
	}()

	f.mu.Lock()
	defer f.mu.Unlock()
	var passes []simPass
	var cur simPass
	for _, e := range f.events[from:] {
		switch e {
		case "end":
			cur.at = times[len(passes)]
			passes = append(passes, cur)
			cur = simPass{}
		case "ping":
			passes[len(passes)-1].pinged = true
		default:
			cur.attempts++
		}
	}
	return passes
}

// hourly is n pass times an hour apart, from first.
func hourly(first time.Time, n int) []time.Time {
	out := make([]time.Time, n)
	for i := range out {
		out[i] = first.Add(time.Duration(i) * time.Hour)
	}
	return out
}

// afterStart is the pass times of a process started at started, as main()
// wires the loop: the start pass backupFirstPassDelay later, then a tick every
// backupCheckEvery from a ticker created at process start.
func afterStart(started time.Time, n int) []time.Time {
	out := []time.Time{started.Add(backupFirstPassDelay)}
	for i := 1; i < n; i++ {
		out = append(out, started.Add(time.Duration(i)*backupCheckEvery))
	}
	return out
}

// Every automatic backup fails, fleet-wide: every node's backup disk is full,
// say. The dead-man switch must go quiet and stay quiet. With the retry
// backoff, most hourly passes find every due server still waiting out its
// backoff and attempt nothing. When such a pass pinged, as a pass with
// nothing to do does, HC_PING_BACKUP stayed green while no backup succeeded
// anywhere: with every create failing, a 1h/6h check was down in 0 of 120
// hours (review of this branch).
func TestBackupSwitchStaysQuietWhileEveryBackupFails(t *testing.T) {
	t0 := time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC)
	f := newFleetSim(7 * time.Minute)
	// The shape the first pass after a release leaves behind: every server's
	// newest backup within an hour of the others', all still fresh at t0.
	for i, id := range []string{"a", "b", "c", "d"} {
		f.add(id, t0.Add(-22*time.Hour+time.Duration(i)*15*time.Minute))
		f.failing[id] = true
	}
	passes := f.drive(t, autoBackups{interval: 24 * time.Hour}, hourly(t0, 49)) // the start pass and 48 ticks
	if !passes[0].pinged {
		t.Fatal("the start pass found every backup fresh and did not ping")
	}
	first := -1
	for i, p := range passes {
		if p.attempts > 0 {
			first = i
			break
		}
	}
	if first < 0 {
		t.Fatal("no backup was ever attempted: the fixture never came due")
	}
	for i := first; i < len(passes); i++ {
		if passes[i].pinged {
			t.Fatalf("pinged at +%dh with every backup failing since +%dh: the switch reads green through a fleet-wide outage", i, first)
		}
	}
}

// One server's backups always fail (a file tar cannot read) and the rest
// succeed. The loop is not down, and a pass with nothing to attempt still
// pings: the other servers' backups are fresh. The same must hold right after
// a restart, which forgets every failure count and every success. Freshness
// comes from the rows in the backups table, not from the memory of the
// process that made them. A last-success time kept in memory would read
// "none" after every deploy, and the switch would stay silent until the next
// backup succeeded: most of a day when, as here, the rest were all backed up
// shortly before the deploy.
func TestBackupSwitchStaysGreenWithOneBrokenServer(t *testing.T) {
	t0 := time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC)
	f := newFleetSim(7 * time.Minute)
	f.add("broken", t0.Add(-48*time.Hour))
	f.failing["broken"] = true
	// The rest come due together at t0 and are backed up in the same pass:
	// the shape the first pass after a release leaves behind.
	for _, id := range []string{"a", "b", "c"} {
		f.add(id, t0.Add(-30*time.Hour))
	}
	check := func(what string, passes []simPass) {
		t.Helper()
		for _, p := range passes {
			if p.attempts == 0 && !p.pinged {
				t.Fatalf("%s: the pass at %s attempted nothing and did not ping, though only one server's backups fail", what, p.at.Format(time.RFC3339))
			}
		}
	}
	// Through the rest's second automatic backup.
	check("first process", f.drive(t, autoBackups{interval: 24 * time.Hour}, hourly(t0, 26)))
	// A deploy restarts the process half an hour after the last pass.
	check("after a restart", f.drive(t, autoBackups{interval: 24 * time.Hour}, afterStart(t0.Add(25*time.Hour+30*time.Minute), 49)))
}

// The whole ping rule, case by case. The last case is the one the retry
// backoff made common: nothing attempted because every due server is waiting
// out its backoff, and no server has a fresh backup.
func TestBackupPassShouldPing(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		attempted, failed, heldBack, fresh int
		want                               bool
	}{
		{"every attempt succeeded", 3, 0, 0, 0, true},
		{"some attempts failed", 3, 1, 2, 0, true},
		{"every attempt failed", 3, 3, 0, 5, false},
		{"nothing due: every server fresh", 0, 0, 0, 4, true},
		{"nothing eligible at all", 0, 0, 0, 0, true},
		{"one server backing off, the others fresh", 0, 0, 1, 3, true},
		{"every server backing off, none fresh", 0, 0, 4, 0, false},
	} {
		if got := backupPassShouldPing(tc.attempted, tc.failed, tc.heldBack, tc.fresh); got != tc.want {
			t.Errorf("%s: backupPassShouldPing(%d, %d, %d, %d) = %v, want %v", tc.name, tc.attempted, tc.failed, tc.heldBack, tc.fresh, got, tc.want)
		}
	}
}

// ── the daily cadence ───────────────────────────────────────────────────────

// A backup's CreatedAt is when its tar finished, minutes after the pass that
// started it. The pass one interval after that one must still find the
// server due. Otherwise every server slips to the pass after that, and "once
// a day" becomes once every 25 hours: 6.7 automatic backups a week, with the
// 7 kept reaching back 7.3 days.
func TestAutoBackupsKeepADailyCadence(t *testing.T) {
	t0 := time.Date(2026, 9, 22, 13, 3, 0, 0, time.UTC)
	f := newFleetSim(7 * time.Minute)
	f.add("s1", t0.Add(-25*time.Hour))
	passes := f.drive(t, autoBackups{interval: 24 * time.Hour}, hourly(t0, 4*24+1))
	var got []int
	for i, p := range passes {
		if p.attempts > 0 {
			got = append(got, i)
		}
	}
	if want := []int{0, 24, 48, 72, 96}; !reflect.DeepEqual(got, want) {
		t.Fatalf("backed up at +%vh, want once every 24 hours: +%vh", got, want)
	}
}

// main() creates the hourly ticker when the loop starts and runs the first
// pass backupFirstPassDelay later, so the first tick comes 55 minutes after
// the first pass. A backup that failed in the first pass is logged as "next
// try in 1h0m0s", and it must be retried at that tick, not at the one after
// it, 1h55m after the failure.
func TestFirstPassFailureIsRetriedAtTheFirstTick(t *testing.T) {
	started := time.Date(2026, 9, 22, 13, 0, 0, 0, time.UTC)
	f := newFleetSim(7 * time.Minute)
	f.add("s1", started.Add(-48*time.Hour))
	f.failing["s1"] = true
	passes := f.drive(t, autoBackups{interval: 24 * time.Hour}, afterStart(started, 3)) // 13:05, 14:00, 15:00
	for i, want := range []int{1, 1, 0} {
		if passes[i].attempts != want {
			t.Fatalf("pass at %s: %d attempts, want %d (tried at 13:05, retried at the 14:00 tick, then waiting two hours)", passes[i].at.Format("15:04"), passes[i].attempts, want)
		}
	}
}

// Snapshots taken before an operation sit outside rotation; the hourly pass is
// what removes them once their 72 hours run out (ADR-0102 §5, R-N4 B5) — as of
// the time the pass fired, whether or not anything was due.
func TestBackupPassExpiresSnapshots(t *testing.T) {
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	servers, backups := fixedFleet(nil, nil)
	var at []time.Time
	a := autoBackups{interval: 24 * time.Hour, servers: servers, backups: backups,
		create: func(context.Context, string) error { return nil },
		expire: func(_ context.Context, t time.Time) int { at = append(at, t); return 2 },
	}
	a.pass(context.Background(), now)
	if len(at) != 1 || !at[0].Equal(now) {
		t.Fatalf("expire called at %v, want once at the pass time %v", at, now)
	}
}
