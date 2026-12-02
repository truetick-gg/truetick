package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"mchost/internal/email"
	"mchost/internal/store"
)

// fakeReaperStore satisfies FreeReaperStore for tests. It writes through to
// the SAME fakeCache map the reaper reads from (ListServers) -- mirroring
// production, where Cache and FreeReaperStore are just two different facades
// over the same underlying Postgres servers table (registry.Cache.ListServers
// delegates straight to the store, and store.Store.SetServerReapWarned writes
// the same row), so a warn is immediately visible to the next sweep's read.
type fakeReaperStore struct {
	fc        *fakeCache
	err       error
	warnedIDs []string
	// now stamps reap_warned_at, as Postgres' now() does in prod. newReapSvc
	// points it at the service's injected clock, so a stamp and the sweep that
	// reads it agree on the time; nil falls back to the real clock.
	now func() time.Time
}

// SetServerStartRequested mirrors store.SetServerStartRequested: stamps a
// server that isn't running.
func (f *fakeReaperStore) SetServerStartRequested(_ context.Context, id string) error {
	if f.err != nil {
		return f.err
	}
	v, ok := f.fc.m[id]
	if !ok || v.State == "running" {
		return nil
	}
	t := time.Now()
	if f.now != nil {
		t = f.now()
	}
	v.StartRequestedAt = &t
	f.fc.m[id] = v
	return nil
}

func (f *fakeReaperStore) SetServerReapWarned(_ context.Context, id string) (store.Server, error) {
	f.warnedIDs = append(f.warnedIDs, id)
	if f.err != nil {
		return store.Server{}, f.err
	}
	v, ok := f.fc.m[id]
	if !ok {
		return store.Server{}, errors.New("not found")
	}
	t := time.Now()
	if f.now != nil {
		t = f.now()
	}
	v.ReapWarnedAt = &t
	f.fc.m[id] = v
	return v, nil
}

// newReapSvc wires a Service for the free-tier reaper tests (Task B5): fc
// backs both the Cache and (via fakeReaperStore) the reap warn-marker; now is
// the fixed clock ReapUnusedFreeServers reads instead of time.Now.
func newReapSvc(fc *fakeCache, fr *fakeRouter, fb *fakeBackupStore, frs *fakeReaperStore, fw *fakeWaitlist, fm *fakeMailer, fa *fakeAuth, now time.Time) *Service {
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, fb, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, fr)
	svc.SetFreeReaperStore(frs)
	svc.SetWaitlistStore(fw)
	svc.now = func() time.Time { return now }
	frs.now = func() time.Time { return svc.now() } // follows a test that moves svc.now
	return svc
}

const (
	day = 24 * time.Hour
)

// Case 1: a HIBERNATED free server idle 28 days (>= the 27-day warn
// threshold, < the 30-day reap threshold) gets warned exactly once -- a
// second sweep must not send the email twice for the same idle stretch.
func TestReapUnusedFreeServersWarnsIdle28Days(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-28 * day)
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "elmsmp", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive},
	}}
	fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
	fm := &fakeMailer{}
	frs := &fakeReaperStore{fc: fc}
	fr := &fakeRouter{}
	fb := &fakeBackupStore{}
	fw := &fakeWaitlist{}
	svc := newReapSvc(fc, fr, fb, frs, fw, fm, fa, now)

	svc.ReapUnusedFreeServers(context.Background())

	if len(fm.sent) != 1 || fm.sent[0].to != "owner@x.com" {
		t.Fatalf("sent = %+v, want one warn email to owner@x.com", fm.sent)
	}
	if len(frs.warnedIDs) != 1 || frs.warnedIDs[0] != "s1" {
		t.Fatalf("warnedIDs = %v, want [s1]", frs.warnedIDs)
	}
	if fr.deprovisioned != "" {
		t.Fatalf("must not deprovision at 28 days idle, deprovisioned=%q", fr.deprovisioned)
	}
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("server must still exist after a warn (not a reap)")
	}

	// Second sweep (still idle, now warned): must not send a second email.
	svc.ReapUnusedFreeServers(context.Background())
	if len(fm.sent) != 1 {
		t.Fatalf("after second sweep sent = %d emails, want still 1 (warn-once)", len(fm.sent))
	}
	if len(frs.warnedIDs) != 1 {
		t.Fatalf("after second sweep warnedIDs = %v, want still [s1] (not warned twice)", frs.warnedIDs)
	}
}

// Case 2: a HIBERNATED free server idle 31 days (>= the 30-day reap
// threshold) is backed up, deprovisioned, its row deleted, and the freed
// slot is offered to the waitlist (Task B4's notifyNextWaitlisted) -- but the
// reaped account's OWNER gets no email; only the waiting account does.
func TestReapUnusedFreeServersReapsIdle31Days(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-31 * day)
	warnedAt := now.Add(-4 * day) // warned for this idle stretch more than freeReapWarnLead ago
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "elmsmp", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive, ReapWarnedAt: &warnedAt},
	}}
	fa := &fakeAuth{users: map[string]store.User{
		"owner@x.com":  {AccountID: "a", Email: "owner@x.com"},
		"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"},
	}}
	fm := &fakeMailer{}
	fr := &fakeRouter{}
	fb := &fakeBackupStore{}
	frs := &fakeReaperStore{fc: fc}
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	svc := newReapSvc(fc, fr, fb, frs, fw, fm, fa, now)

	svc.ReapUnusedFreeServers(context.Background())

	// Must call the backup-preserving variant, never the plain (backup-wiping)
	// one -- the CRITICAL fix (Task B5 review): the old code called Deprovision
	// and destroyed the backup it had just taken above, before the nightly
	// offsite-mirror cron could ever copy it to R2.
	if fr.deprovisionedKeepBackup != "s1" {
		t.Fatalf("deprovisionedKeepBackup = %q, want s1", fr.deprovisionedKeepBackup)
	}
	if fr.deprovisioned != "" {
		t.Fatalf("plain (backup-wiping) Deprovision must never be called by the reaper, got %q", fr.deprovisioned)
	}
	if len(fb.inserted) != 1 || fb.inserted[0].ServerID != "s1" {
		t.Fatalf("backup inserted = %+v, want exactly one for s1", fb.inserted)
	}
	if _, ok := fc.m["s1"]; ok {
		t.Fatal("server row must be deleted after reap")
	}
	if len(fw.notifyCalled) != 1 || fw.notifyCalled[0] != 7 {
		t.Fatalf("notifyCalled = %v, want [7] (freed slot offered to the waitlist)", fw.notifyCalled)
	}
	if len(fm.sent) != 1 || fm.sent[0].to != "waiter@x.com" {
		t.Fatalf("sent = %+v, want exactly one email, to waiter@x.com (not the reaped owner)", fm.sent)
	}
}

// A reap whose row delete fails after the deprovision was asked for is half
// done, and every caller discards the deprovision's result, so nobody heard of
// it — the log called it "(not deprovisioned)" (orphan-guard review 3, M-5).
// It pages the operator, and offers no slot: nothing was freed. The page says
// only what the code knows (review 4, I-3; review 5, M-2): the deprovision's
// own answer, and an error there means it may not have run. The node named is
// where the deprovision was routed — the routing entry at the lock, both it
// and the row when a flip split them (review 5, M-1), never the list read's.
// It sends the operator to DeleteServer through the API, not SQL — the cache
// entry survives a failed row delete, and on the control node the reconciler
// re-provisions a row with no container — but first to move a kept backup
// still under the id out of it: DeleteServer removes <backupRoot>/<id> whole,
// and that is the copy the reap email promises (review 5, I-1).
func TestReapUnusedFreeServersPagesWhenTheRowOutlivesTheDeprovision(t *testing.T) {
	for _, c := range []struct {
		name     string
		deprErr  error
		wantText string
	}{
		{"deprovision answered", nil, "its container and data should be gone"},
		{"deprovision failed", errors.New("rpc timeout"), "may not have run"},
	} {
		now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		lastActive := now.Add(-31 * day)
		warnedAt := now.Add(-4 * day)
		listed := store.Server{ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive, ReapWarnedAt: &warnedAt}
		moved := listed
		moved.NodeID = "eu-2" // moved between the list read and the lock
		fc := &fakeCache{m: map[string]store.Server{"s1": listed}, getOverride: map[string]store.Server{"s1": moved},
			routed:    map[string]string{"s1": "eu-3"}, // a flip split the routing from the row
			deleteErr: errors.New("db down")}
		fr := &fakeRouter{deprovisionKeepBackupErr: c.deprErr}
		fw := &fakeWaitlist{region: map[string]string{"acc-2": "eu"}, order: []string{"acc-2"}, ids: map[string]int64{"acc-2": 7}}
		svc := newReapSvc(fc, fr, &fakeBackupStore{}, &fakeReaperStore{fc: fc}, fw, &fakeMailer{},
			&fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}, now)
		var pages []string
		svc.SetRenameAlert(func(subject, body string) { pages = append(pages, subject+"\n"+body) })

		svc.ReapUnusedFreeServers(context.Background())

		if fr.deprovisionedKeepBackup != "s1" {
			t.Fatalf("%s: deprovisionedKeepBackup = %q, want s1", c.name, fr.deprovisionedKeepBackup)
		}
		if _, ok := fc.m["s1"]; !ok {
			t.Fatalf("%s: the fake refused the delete, so the row must still be there", c.name)
		}
		if len(pages) != 1 {
			t.Fatalf("%s: want one page, got %q", c.name, pages)
		}
		for _, want := range []string{"s1", "eu-3 (routing; its row says eu-2)", "db down", c.wantText, "DeleteServer", "not SQL",
			"move it by hand to <backupRoot>/.orphans/s1-reaped-", "DeleteServer removes <backupRoot>/s1"} {
			if !strings.Contains(pages[0], want) {
				t.Fatalf("%s: the page must say %q, got:\n%s", c.name, want, pages[0])
			}
		}
		if c.deprErr != nil && !strings.Contains(pages[0], c.deprErr.Error()) {
			t.Fatalf("%s: the page must carry the deprovision's error, got:\n%s", c.name, pages[0])
		}
		if strings.Contains(pages[0], "eu-1") {
			t.Fatalf("%s: the page names the list read's node, not the one the lock-time re-read says:\n%s", c.name, pages[0])
		}
		if len(fw.notifyCalled) != 0 {
			t.Fatalf("%s: no slot was freed, so none may be offered: notifyCalled = %v", c.name, fw.notifyCalled)
		}
		if c.deprErr != nil && strings.Contains(pages[0], "restore and download fail") {
			t.Fatalf("%s: the deprovision may not have run, so the backups may still be under the id — the page may not claim restore fails:\n%s", c.name, pages[0])
		}
	}
}

// The other half-done reap: the row is deleted, but the deprovision failed, so
// the container, world and kept backup may still sit under the id on the node —
// the backup going to worlds/<id> every night, where a new server under the id
// on another node writes too. The error was dropped with nothing said (review
// 5, M-3); it pages now. The slot is freed all the same: the row is gone.
func TestReapUnusedFreeServersPagesWhenTheDeprovisionFailsButTheRowGoes(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-31 * day)
	warnedAt := now.Add(-4 * day)
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive, ReapWarnedAt: &warnedAt},
	}}
	fr := &fakeRouter{deprovisionKeepBackupErr: errors.New("rpc timeout")}
	fw := &fakeWaitlist{region: map[string]string{"acc-2": "eu"}, order: []string{"acc-2"}, ids: map[string]int64{"acc-2": 7}}
	svc := newReapSvc(fc, fr, &fakeBackupStore{}, &fakeReaperStore{fc: fc}, fw, &fakeMailer{},
		&fakeAuth{users: map[string]store.User{
			"owner@x.com":  {AccountID: "a", Email: "owner@x.com"},
			"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"},
		}}, now)
	var pages []string
	svc.SetRenameAlert(func(subject, body string) { pages = append(pages, subject+"\n"+body) })

	svc.ReapUnusedFreeServers(context.Background())

	if _, ok := fc.m["s1"]; ok {
		t.Fatal("the row delete succeeded, so the row must be gone")
	}
	if len(pages) != 1 {
		t.Fatalf("want one page, got %q", pages)
	}
	for _, want := range []string{"s1", "eu-1", "rpc timeout", "may still be there under the id", "move it by hand to <backupRoot>/.orphans/s1-reaped-", "mc_s1"} {
		if !strings.Contains(pages[0], want) {
			t.Fatalf("the page must say %q, got:\n%s", want, pages[0])
		}
	}
	if len(fw.notifyCalled) != 1 {
		t.Fatalf("the row is gone, so its slot is offered: notifyCalled = %v", fw.notifyCalled)
	}
}

// TestReapUnusedFreeServersSkipsRecentlyWokenRace covers the second Important
// review fix for Task B5: the in-lock re-check must recompute idle time, not
// just Plan/State. A server that looked idle >=30 days in the sweep's list
// snapshot but has since been woken (bumping last_active_at) and
// re-hibernated by the time the lock is acquired -- so it still passes the
// Plan=="free" && State=="hibernated" check -- must NOT be reaped, because it
// is no longer actually idle long enough. fakeCache's getOverride lets
// GetServer return a fresher row than the one ListServers handed the outer
// loop, simulating exactly this race without real concurrency.
func TestReapUnusedFreeServersSkipsRecentlyWokenRace(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	staleLastActive := now.Add(-31 * day) // what the list snapshot saw
	freshLastActive := now.Add(-1 * day)  // what actually happened since (woken + re-hibernated)
	// The list snapshot was warned more than freeReapWarnLead ago, so the sweep
	// picks it for a reap. fresh keeps that warning, but it predates the wake,
	// so it is not the new stretch's warning either (warnedThisStretch): the
	// re-check refuses on both halves. The idle half alone is pinned by
	// TestReapUnusedFreeServersSkewedWarningCountsButNeverBeforeThirtyDays.
	warnedAt := now.Add(-4 * day)
	stale := store.Server{ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
		CreatedAt: staleLastActive.Add(-100 * day), LastActiveAt: &staleLastActive, ReapWarnedAt: &warnedAt}
	fresh := stale
	fresh.LastActiveAt = &freshLastActive
	fc := &fakeCache{
		m:           map[string]store.Server{"s1": stale},
		getOverride: map[string]store.Server{"s1": fresh},
	}
	fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
	fm := &fakeMailer{}
	fr := &fakeRouter{}
	fb := &fakeBackupStore{}
	frs := &fakeReaperStore{fc: fc}
	fw := &fakeWaitlist{}
	svc := newReapSvc(fc, fr, fb, frs, fw, fm, fa, now)

	svc.ReapUnusedFreeServers(context.Background())

	if fr.deprovisionedKeepBackup != "" || fr.deprovisioned != "" {
		t.Fatalf("must not deprovision a recently-woken server: keepBackup=%q plain=%q", fr.deprovisionedKeepBackup, fr.deprovisioned)
	}
	if len(fb.inserted) != 0 {
		t.Fatalf("must not take a backup for a recently-woken server: %+v", fb.inserted)
	}
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("recently-woken server row must survive the sweep")
	}
}

// Case 3: a free HIBERNATED server idle only 10 days is well under both
// thresholds -- completely untouched.
func TestReapUnusedFreeServersIgnoresRecentlyActive(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-10 * day)
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive},
	}}
	fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
	fm := &fakeMailer{}
	fr := &fakeRouter{}
	fb := &fakeBackupStore{}
	frs := &fakeReaperStore{fc: fc}
	fw := &fakeWaitlist{}
	svc := newReapSvc(fc, fr, fb, frs, fw, fm, fa, now)

	svc.ReapUnusedFreeServers(context.Background())

	if len(fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none (only 10 days idle)", fm.sent)
	}
	if len(frs.warnedIDs) != 0 {
		t.Fatalf("warnedIDs = %v, want none", frs.warnedIDs)
	}
	if fr.deprovisioned != "" {
		t.Fatalf("deprovisioned = %q, want none", fr.deprovisioned)
	}
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("server must still exist")
	}
}

// Case 4: a PAID (metered) server idle 40 days must NEVER be touched --
// reaping is a free-tier-only mechanism.
func TestReapUnusedFreeServersIgnoresPaidServer(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-40 * day)
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "metered", State: "hibernated",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive},
	}}
	fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
	fm := &fakeMailer{}
	fr := &fakeRouter{}
	fb := &fakeBackupStore{}
	frs := &fakeReaperStore{fc: fc}
	fw := &fakeWaitlist{}
	svc := newReapSvc(fc, fr, fb, frs, fw, fm, fa, now)

	svc.ReapUnusedFreeServers(context.Background())

	if len(fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none (paid server)", fm.sent)
	}
	if fr.deprovisioned != "" {
		t.Fatalf("deprovisioned = %q, want none (paid server)", fr.deprovisioned)
	}
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("paid server must never be reaped")
	}
}

// Case 5: a currently-running (awake) free server must never be reaped or
// warned, even if its last_active_at happens to look old (defensive:
// reaping only ever targets state=="hibernated").
func TestReapUnusedFreeServersIgnoresRunningServer(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-40 * day)
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "running",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive},
	}}
	fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
	fm := &fakeMailer{}
	fr := &fakeRouter{}
	fb := &fakeBackupStore{}
	frs := &fakeReaperStore{fc: fc}
	fw := &fakeWaitlist{}
	svc := newReapSvc(fc, fr, fb, frs, fw, fm, fa, now)

	svc.ReapUnusedFreeServers(context.Background())

	if len(fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none (server is running)", fm.sent)
	}
	if fr.deprovisioned != "" {
		t.Fatalf("deprovisioned = %q, want none (server is running)", fr.deprovisioned)
	}
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("running server must never be reaped")
	}
}

// Case 6: a backup failure on one candidate must NOT deprovision it (data
// safety: never delete un-backed-up data) but must NOT abort the rest of the
// sweep either -- the other candidate is still reaped.
func TestReapUnusedFreeServersBackupFailureSkipsOnlyThatServer(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-31 * day)
	warnedAt := now.Add(-4 * day) // both warned for this idle stretch more than freeReapWarnLead ago
	fc := &fakeCache{m: map[string]store.Server{
		"bad":  {ID: "bad", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated", CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive, ReapWarnedAt: &warnedAt},
		"good": {ID: "good", AccountID: "b", NodeID: "eu-1", Plan: "free", State: "hibernated", CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive, ReapWarnedAt: &warnedAt},
	}}
	fa := &fakeAuth{users: map[string]store.User{
		"a-owner@x.com": {AccountID: "a", Email: "a-owner@x.com"},
		"b-owner@x.com": {AccountID: "b", Email: "b-owner@x.com"},
	}}
	fm := &fakeMailer{}
	fr := &fakeRouter{backupErrByID: map[string]error{"bad": errors.New("disk full")}}
	fb := &fakeBackupStore{}
	frs := &fakeReaperStore{fc: fc}
	fw := &fakeWaitlist{}
	svc := newReapSvc(fc, fr, fb, frs, fw, fm, fa, now)

	svc.ReapUnusedFreeServers(context.Background())

	if _, ok := fc.m["bad"]; !ok {
		t.Fatal("server whose backup failed must NOT be deprovisioned/deleted (data safety)")
	}
	if _, ok := fc.m["good"]; ok {
		t.Fatal("the other server must still be reaped despite the first one's backup failure")
	}
	if fr.deprovisionedKeepBackup != "good" {
		t.Fatalf("deprovisionedKeepBackup = %q, want good (bad must be skipped)", fr.deprovisionedKeepBackup)
	}
	if fr.deprovisioned != "" {
		t.Fatalf("plain (backup-wiping) Deprovision must never be called by the reaper, got %q", fr.deprovisioned)
	}
	for _, b := range fb.inserted {
		if b.ServerID == "bad" {
			t.Fatal("must not record a backup row for the server whose backup failed")
		}
	}
}

// TestReapUnusedFreeServersNilStoreNoop covers the nil-safe no-op when the
// reaper store was never wired (mirrors SweepFreeWaitlist's nil-waitlist
// no-op) -- must not panic.
func TestReapUnusedFreeServersNilStoreNoop(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-40 * day)
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated", CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive},
	}}
	fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
	fm := &fakeMailer{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.now = func() time.Time { return now }
	// SetFreeReaperStore deliberately not called.

	svc.ReapUnusedFreeServers(context.Background()) // must not panic

	if len(fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none (no reaper store wired)", fm.sent)
	}
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("server must be untouched when the reaper store isn't wired")
	}
}

// reapRig is one HIBERNATED free server "s1" of account "a" (owner@x.com),
// last started at lastActive and warned for this idle stretch at warnedAt
// (nil: never warned), wired into a reaper Service whose clock reads now.
type reapRig struct {
	svc *Service
	fc  *fakeCache
	fr  *fakeRouter
	fb  *fakeBackupStore
	fm  *fakeMailer
	frs *fakeReaperStore
}

func newReapRig(now, lastActive time.Time, warnedAt *time.Time) reapRig {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", Hostname: "elmsmp", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive, ReapWarnedAt: warnedAt},
	}}
	fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
	r := reapRig{fc: fc, fr: &fakeRouter{}, fb: &fakeBackupStore{}, fm: &fakeMailer{}, frs: &fakeReaperStore{fc: fc}}
	r.svc = newReapSvc(fc, r.fr, r.fb, r.frs, &fakeWaitlist{}, r.fm, fa, now)
	return r
}

// A server idle past freeReapAfter whose warning never went out (no sweep
// ran between day 27 and day 30, which a deploy restarting the daily ticker
// made plausible) is warned now, not backed up and removed without an email.
func TestReapUnusedFreeServersWarnsUnwarnedIdle31DaysInsteadOfReaping(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	r := newReapRig(now, now.Add(-31*day), nil)

	r.svc.ReapUnusedFreeServers(context.Background())

	if len(r.fm.sent) != 1 || r.fm.sent[0].to != "owner@x.com" {
		t.Fatalf("sent = %+v, want one warn email to owner@x.com", r.fm.sent)
	}
	if len(r.frs.warnedIDs) != 1 || r.frs.warnedIDs[0] != "s1" {
		t.Fatalf("warnedIDs = %v, want [s1]", r.frs.warnedIDs)
	}
	if r.fr.deprovisionedKeepBackup != "" || r.fr.deprovisioned != "" {
		t.Fatalf("an unwarned server must not be deprovisioned: keepBackup=%q plain=%q", r.fr.deprovisionedKeepBackup, r.fr.deprovisioned)
	}
	if len(r.fb.inserted) != 0 {
		t.Fatalf("an unwarned server must not be backed up for a reap: %+v", r.fb.inserted)
	}
	if _, ok := r.fc.m["s1"]; !ok {
		t.Fatal("an unwarned server's row must survive the sweep")
	}
}

// Warned for this idle stretch one day ago: its owner has had one of the
// three days the warning gives, so the server is not reaped yet -- idle 31
// days or not -- and is not warned a second time either.
func TestReapUnusedFreeServersKeepsServerWarnedOneDayAgo(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	warnedAt := now.Add(-1 * day)
	r := newReapRig(now, now.Add(-31*day), &warnedAt)

	r.svc.ReapUnusedFreeServers(context.Background())

	if r.fr.deprovisionedKeepBackup != "" || r.fr.deprovisioned != "" {
		t.Fatalf("a server warned 1 day ago must not be deprovisioned: keepBackup=%q plain=%q", r.fr.deprovisionedKeepBackup, r.fr.deprovisioned)
	}
	if len(r.fb.inserted) != 0 {
		t.Fatalf("a server warned 1 day ago must not be backed up for a reap: %+v", r.fb.inserted)
	}
	if _, ok := r.fc.m["s1"]; !ok {
		t.Fatal("a server warned 1 day ago must survive the sweep")
	}
	if len(r.fm.sent) != 0 || len(r.frs.warnedIDs) != 0 {
		t.Fatalf("already warned for this idle stretch: sent=%+v warnedIDs=%v, want neither", r.fm.sent, r.frs.warnedIDs)
	}
}

// Warned for this idle stretch four days ago and idle 31 days: both halves of
// the reap condition hold, so it is backed up and removed.
func TestReapUnusedFreeServersReapsServerWarnedFourDaysAgo(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	warnedAt := now.Add(-4 * day)
	r := newReapRig(now, now.Add(-31*day), &warnedAt)

	r.svc.ReapUnusedFreeServers(context.Background())

	if r.fr.deprovisionedKeepBackup != "s1" {
		t.Fatalf("deprovisionedKeepBackup = %q, want s1", r.fr.deprovisionedKeepBackup)
	}
	if len(r.fb.inserted) != 1 || r.fb.inserted[0].ServerID != "s1" {
		t.Fatalf("backup inserted = %+v, want exactly one for s1", r.fb.inserted)
	}
	if _, ok := r.fc.m["s1"]; ok {
		t.Fatal("server row must be deleted after the reap")
	}
	if len(r.fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none (already warned; no waitlist here)", r.fm.sent)
	}
}

// Where the three days end: a minute short of 72 hours after the warning the
// server is kept, at 72 hours it is reaped.
func TestReapUnusedFreeServersReapsExactlyThreeDaysAfterTheWarning(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		warnedAgo time.Duration
		reaped    bool
	}{
		{"a minute short of 72h", 72*time.Hour - time.Minute, false},
		{"exactly 72h", 72 * time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			warnedAt := now.Add(-tc.warnedAgo)
			r := newReapRig(now, now.Add(-31*day), &warnedAt)

			r.svc.ReapUnusedFreeServers(context.Background())

			if _, exists := r.fc.m["s1"]; exists == tc.reaped {
				t.Fatalf("warned %v ago: row exists=%v, want reaped=%v", tc.warnedAgo, exists, tc.reaped)
			}
		})
	}
}

// The list read saw a warning four days old, but the row reapFreeServer
// re-reads under the server lock carries none. The re-read row is kept idle
// 31 days, so only the warning half of the re-check can refuse it: the
// in-lock check must apply the whole reap condition, not just the idle half.
func TestReapUnusedFreeServersInLockRecheckRefusesUnwarnedRow(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	warnedAt := now.Add(-4 * day)
	r := newReapRig(now, now.Add(-31*day), &warnedAt)
	unwarned := r.fc.m["s1"]
	unwarned.ReapWarnedAt = nil
	r.fc.getOverride = map[string]store.Server{"s1": unwarned}

	r.svc.ReapUnusedFreeServers(context.Background())

	if r.fr.deprovisionedKeepBackup != "" || r.fr.deprovisioned != "" {
		t.Fatalf("the in-lock re-check must refuse an unwarned row: keepBackup=%q plain=%q", r.fr.deprovisionedKeepBackup, r.fr.deprovisioned)
	}
	if len(r.fb.inserted) != 0 {
		t.Fatalf("the in-lock re-check must refuse before the backup: %+v", r.fb.inserted)
	}
	if _, ok := r.fc.m["s1"]; !ok {
		t.Fatal("the row must survive when the in-lock re-check refuses")
	}
}

// reap_warned_at is stamped only after a successful send, so a server whose
// warning fails to send, or that has no mailer to send it, stays unwarned and
// is never reaped, however long it sits idle and however many sweeps run.
func TestReapUnusedFreeServersNeverReapsWhenTheWarningCannotBeSent(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-40 * day)

	t.Run("send fails", func(t *testing.T) {
		r := newReapRig(now, lastActive, nil)
		r.fm.err = errors.New("smtp down")

		r.svc.ReapUnusedFreeServers(context.Background())
		r.svc.now = func() time.Time { return now.Add(4 * day) }
		r.svc.ReapUnusedFreeServers(context.Background())

		if len(r.fm.sent) != 2 {
			t.Fatalf("send attempts = %d, want 2 (a failed warning is retried by the next sweep)", len(r.fm.sent))
		}
		if len(r.frs.warnedIDs) != 0 {
			t.Fatalf("warnedIDs = %v, want none (the send never succeeded)", r.frs.warnedIDs)
		}
		if r.fr.deprovisionedKeepBackup != "" || r.fr.deprovisioned != "" || len(r.fb.inserted) != 0 {
			t.Fatalf("a server never warned must not be reaped: keepBackup=%q plain=%q backups=%+v", r.fr.deprovisionedKeepBackup, r.fr.deprovisioned, r.fb.inserted)
		}
		if _, ok := r.fc.m["s1"]; !ok {
			t.Fatal("a server never warned must survive every sweep")
		}
	})

	t.Run("no mailer", func(t *testing.T) {
		fc := &fakeCache{m: map[string]store.Server{
			"s1": {ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
				CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive},
		}}
		fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
		fr := &fakeRouter{}
		fb := &fakeBackupStore{}
		frs := &fakeReaperStore{fc: fc}
		svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, fb, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "https://truetick.gg", nil, 0, fr)
		svc.SetFreeReaperStore(frs)
		svc.SetWaitlistStore(&fakeWaitlist{})
		svc.now = func() time.Time { return now }

		svc.ReapUnusedFreeServers(context.Background())
		svc.now = func() time.Time { return now.Add(4 * day) }
		svc.ReapUnusedFreeServers(context.Background())

		if len(frs.warnedIDs) != 0 {
			t.Fatalf("warnedIDs = %v, want none (no mailer, no warning)", frs.warnedIDs)
		}
		if fr.deprovisionedKeepBackup != "" || fr.deprovisioned != "" || len(fb.inserted) != 0 {
			t.Fatalf("a server never warned must not be reaped: keepBackup=%q plain=%q backups=%+v", fr.deprovisionedKeepBackup, fr.deprovisioned, fb.inserted)
		}
		if _, ok := fc.m["s1"]; !ok {
			t.Fatal("a server never warned must survive every sweep")
		}
	})
}

// The warning's "wake it before <date>" is the earliest the reaper can act:
// three days after the email, since the reap waits 72 hours after the
// warning and a warning only goes out at 27+ days idle. Now is Aug 1, so
// that is Aug 4. lastActive + 30 days is not that date: it is Aug 3, a day
// early, for a warning on time, and Jul 31, already past, for one that goes
// out late, at 31 days idle.
func TestReapUnusedFreeServersWarningNamesADateThreeDaysAfterTheEmail(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		idle    time.Duration
		notDate string // lastActive + 30 days
	}{
		{"on time, idle 28 days", 28 * day, "Aug 3, 2026"},
		{"late, idle 31 days", 31 * day, "Jul 31, 2026"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReapRig(now, now.Add(-tc.idle), nil)

			r.svc.ReapUnusedFreeServers(context.Background())

			if len(r.fm.sent) != 1 {
				t.Fatalf("sent = %+v, want one warn email", r.fm.sent)
			}
			if body := r.fm.sent[0].body; !strings.Contains(body, "Aug 4, 2026") || strings.Contains(body, tc.notDate) {
				t.Fatalf("warn email must name Aug 4, 2026, not %s:\n%s", tc.notDate, body)
			}
		})
	}
}

// email.FreeReapRule states this file's rule to owners (the free-hours email
// and the Discord DM) and is typed by hand in a package that cannot import
// this one, so it must quote this file's own numbers.
func TestFreeReapRuleQuotesTheReapersOwnNumbers(t *testing.T) {
	for _, want := range []string{
		fmt.Sprintf("nobody starts for %d days", int(freeReapAfter/day)),
		fmt.Sprintf("at least %d days before", int(freeReapWarnLead/day)),
	} {
		if !strings.Contains(email.FreeReapRule, want) {
			t.Fatalf("email.FreeReapRule = %q, want it to say %q (internal/api/freereaper.go)", email.FreeReapRule, want)
		}
	}
}

// wakingMailer wakes s1 while its first warning is being sent: after every
// read the sweep made, before the stamp. The row changes exactly as
// SetServerState(running) changes it -- state, last_active_at = the wake,
// reap_warned_at cleared -- so the stamp then lands on the new idle stretch.
type wakingMailer struct {
	fakeMailer
	fc     *fakeCache
	wakeAt time.Time
}

func (m *wakingMailer) Send(to, subject, textBody, htmlBody string) error {
	if len(m.sent) == 0 {
		v := m.fc.m["s1"]
		wake := m.wakeAt
		v.State, v.LastActiveAt, v.ReapWarnedAt = "running", &wake, nil
		m.fc.m["s1"] = v
	}
	return m.fakeMailer.Send(to, subject, textBody, htmlBody)
}

// A player wakes the server while its warning is being sent, so the stamp
// lands on the new idle stretch. That stamp is not the new stretch's
// warning: 30 days after the wake the server is warned again, not removed
// with no warning for that stretch (the review's zz_reaprace_repro_test.go).
func TestReapUnusedFreeServersStampThatRacedOntoANewStretchDoesNotCount(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	r := newReapRig(now, now.Add(-28*day), nil)
	wm := &wakingMailer{fc: r.fc, wakeAt: now}
	r.svc.mailer = wm

	r.svc.ReapUnusedFreeServers(context.Background()) // warns; the wake lands mid-send, the stamp after it
	s1 := r.fc.m["s1"]
	s1.State = "hibernated" // played a while, went back to sleep, nobody came back
	r.fc.m["s1"] = s1

	later := now.Add(30*day + time.Hour) // 30 days after the wake; this stretch has had no warning
	r.svc.now = func() time.Time { return later }
	r.svc.ReapUnusedFreeServers(context.Background())

	if _, ok := r.fc.m["s1"]; !ok || r.fr.deprovisionedKeepBackup != "" || len(r.fb.inserted) != 0 {
		t.Fatalf("reaped 30 days after a wake with no warning for that idle stretch: row kept=%v keepBackup=%q backups=%+v", ok, r.fr.deprovisionedKeepBackup, r.fb.inserted)
	}
	if len(wm.sent) != 2 {
		t.Fatalf("sent %d warnings, want 2: one for each idle stretch", len(wm.sent))
	}
	if got := r.fc.m["s1"].ReapWarnedAt; got == nil || !got.Equal(later) {
		t.Fatalf("reap_warned_at = %v, want the new stretch's own warning at %v", got, later)
	}
}

// The sweep chose to warn from its list read, but a player woke the server
// since: the row the warn path reads right before sending is running. No
// "will be removed" email goes to a server someone is playing on.
func TestReapUnusedFreeServersNoWarningForAServerWokenSinceTheListRead(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	r := newReapRig(now, now.Add(-28*day), nil)
	woken := r.fc.m["s1"]
	wake := now.Add(-time.Minute)
	woken.State, woken.LastActiveAt = "running", &wake
	r.fc.getOverride = map[string]store.Server{"s1": woken}

	r.svc.ReapUnusedFreeServers(context.Background())

	if len(r.fm.sent) != 0 || len(r.frs.warnedIDs) != 0 {
		t.Fatalf("a server woken since the list read got a warning: sent=%+v warnedIDs=%v", r.fm.sent, r.frs.warnedIDs)
	}
}

// The whole cycle on one clock: the sweep warns at 28 days idle and names the
// moment the reap becomes possible; a sweep an hour before that keeps the
// server, a sweep at that moment removes it.
func TestReapUnusedFreeServersWarnsThenReapsSeventyTwoHoursLater(t *testing.T) {
	now := time.Date(2026, 8, 1, 13, 37, 0, 0, time.UTC)
	r := newReapRig(now, now.Add(-28*day), nil)

	r.svc.ReapUnusedFreeServers(context.Background())
	if len(r.fm.sent) != 1 || !strings.Contains(r.fm.sent[0].body, "Aug 4, 2026 13:37 UTC") {
		t.Fatalf("want one warning naming Aug 4, 2026 13:37 UTC, got %+v", r.fm.sent)
	}

	r.svc.now = func() time.Time { return now.Add(71 * time.Hour) }
	r.svc.ReapUnusedFreeServers(context.Background())
	if _, ok := r.fc.m["s1"]; !ok {
		t.Fatal("reaped 71 hours after the warning, before the 72 it names")
	}
	if len(r.fm.sent) != 1 {
		t.Fatalf("warned again at +71h: %d emails", len(r.fm.sent))
	}

	r.svc.now = func() time.Time { return now.Add(72 * time.Hour) }
	r.svc.ReapUnusedFreeServers(context.Background())
	if _, ok := r.fc.m["s1"]; ok || r.fr.deprovisionedKeepBackup != "s1" {
		t.Fatalf("not reaped at the moment the warning named: row kept=%v keepBackup=%q", ok, r.fr.deprovisionedKeepBackup)
	}
}

// A warning stamped a little short of 27 days into the stretch by the
// database's clock (skew against this process's) is still this stretch's
// warning, so it is not sent again. And 72 hours after it the server is
// still kept until it has been idle the full 30 days.
func TestReapUnusedFreeServersSkewedWarningCountsButNeverBeforeThirtyDays(t *testing.T) {
	lastActive := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	warnedAt := lastActive.Add(27*day - 30*time.Minute)
	r := newReapRig(warnedAt.Add(72*time.Hour), lastActive, &warnedAt) // idle 30 days less 30 minutes

	r.svc.ReapUnusedFreeServers(context.Background())
	if len(r.fm.sent) != 0 {
		t.Fatalf("a warning 30 minutes short of day 27 is this stretch's warning, but it was sent again: %+v", r.fm.sent)
	}
	if _, ok := r.fc.m["s1"]; !ok {
		t.Fatal("reaped at 30 days less 30 minutes idle")
	}

	r.svc.now = func() time.Time { return lastActive.Add(30 * day) }
	r.svc.ReapUnusedFreeServers(context.Background())
	if _, ok := r.fc.m["s1"]; ok {
		t.Fatal("not reaped at 30 days idle, 72 hours after this stretch's warning")
	}
}

// A backup or restore of the server is running (the automatic loop, the
// owner's button, a schedule): a reap now would deprovision /data under its
// tar. The sweep skips the server, reaps it on a pass after the backup is
// done, and leaves the guard free behind it.
func TestReapUnusedFreeServersSkipsAServerWhileItsBackupRuns(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	warnedAt := now.Add(-4 * day)
	r := newReapRig(now, now.Add(-31*day), &warnedAt)
	release, ok := r.svc.BackupOpTryAcquire("s1")
	if !ok {
		t.Fatal("precondition: nothing holds the backup guard yet")
	}

	r.svc.ReapUnusedFreeServers(context.Background())
	if _, ok := r.fc.m["s1"]; !ok || r.fr.deprovisionedKeepBackup != "" || len(r.fb.inserted) != 0 {
		t.Fatalf("reaped while a backup was running: row kept=%v keepBackup=%q backups=%+v", ok, r.fr.deprovisionedKeepBackup, r.fb.inserted)
	}

	release()
	r.svc.ReapUnusedFreeServers(context.Background())
	if _, ok := r.fc.m["s1"]; ok || r.fr.deprovisionedKeepBackup != "s1" {
		t.Fatalf("not reaped on the pass after the backup finished: row kept=%v keepBackup=%q", ok, r.fr.deprovisionedKeepBackup)
	}
	rel, ok := r.svc.BackupOpTryAcquire("s1")
	if !ok {
		t.Fatal("the reap left the backup guard held")
	}
	rel()
}

// When the in-lock re-check refuses the reap, no slot opened, so the waitlist
// must not hear that one did: notifyNextWaitlisted emails the oldest waiting
// account and marks it notified without checking for a free slot.
func TestReapUnusedFreeServersRefusedReapOffersNoSlot(t *testing.T) {
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	lastActive := now.Add(-31 * day)
	warnedAt := now.Add(-4 * day)
	listed := store.Server{ID: "s1", AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
		CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive, ReapWarnedAt: &warnedAt}
	woken := listed // woken and back asleep since the list read: new stretch, warning cleared
	wake := now.Add(-time.Hour)
	woken.LastActiveAt, woken.ReapWarnedAt = &wake, nil
	fc := &fakeCache{m: map[string]store.Server{"s1": listed}, getOverride: map[string]store.Server{"s1": woken}}
	fa := &fakeAuth{users: map[string]store.User{
		"owner@x.com":  {AccountID: "a", Email: "owner@x.com"},
		"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"},
	}}
	fm := &fakeMailer{}
	fr := &fakeRouter{}
	fw := &fakeWaitlist{region: map[string]string{"acc-2": "eu"}, order: []string{"acc-2"}, ids: map[string]int64{"acc-2": 7}}
	svc := newReapSvc(fc, fr, &fakeBackupStore{}, &fakeReaperStore{fc: fc}, fw, fm, fa, now)

	svc.ReapUnusedFreeServers(context.Background())

	if fr.deprovisionedKeepBackup != "" {
		t.Fatalf("precondition: the re-check must refuse this reap, keepBackup=%q", fr.deprovisionedKeepBackup)
	}
	if len(fw.notifyCalled) != 0 {
		t.Fatalf("notifyCalled = %v, want none: the reap was refused, no slot opened", fw.notifyCalled)
	}
	for _, m := range fm.sent {
		if m.to == "waiter@x.com" {
			t.Fatalf("the waitlist was told a slot opened though the reap was refused: %+v", m)
		}
	}
}

// captureLog sends the standard logger to a buffer for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &logged
}

// unwarnedRig is three hibernated free servers of one owner, never warned,
// idle 34, 31 and 28 days, whose warnings all fail to send. It records every
// operator alert, through the hook main.go wires to the ops channel.
func unwarnedRig(now time.Time) (svc *Service, alerts *[]string) {
	fc := &fakeCache{m: map[string]store.Server{}}
	for id, idle := range map[string]time.Duration{"late": 34 * day, "new": 31 * day, "near": 28 * day} {
		lastActive := now.Add(-idle)
		fc.m[id] = store.Server{ID: id, Hostname: id, AccountID: "a", NodeID: "eu-1", Plan: "free", State: "hibernated",
			CreatedAt: lastActive.Add(-100 * day), LastActiveAt: &lastActive}
	}
	fa := &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com"}}}
	svc = newReapSvc(fc, &fakeRouter{}, &fakeBackupStore{}, &fakeReaperStore{fc: fc}, &fakeWaitlist{}, &fakeMailer{err: errors.New("smtp down")}, fa, now)
	alerts = &[]string{}
	svc.SetRenameAlert(func(subject, body string) { *alerts = append(*alerts, subject+"\n"+body) })
	return svc, alerts
}

// A warning that cannot be sent keeps a free server, and its slot, forever,
// and the waitlist waits behind it. Each pass says so in one line naming
// every server idle past 30 days with no warning for its stretch, and pages
// the operator once one of them is 3 days past that.
func TestReapUnusedFreeServersReportsServersItCannotWarn(t *testing.T) {
	logged := captureLog(t)
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	svc, alerts := unwarnedRig(now)

	svc.ReapUnusedFreeServers(context.Background())

	summary := "ReapUnusedFreeServers: 2 free server(s) idle 30+ days have no reap warning for this idle stretch, so none of them can be reaped and each keeps its slot: late (34 days idle), new (31 days idle)"
	if n := strings.Count(logged.String(), summary); n != 1 {
		t.Fatalf("want the summary line once, got %d; log:\n%s", n, logged.String())
	}
	if len(*alerts) != 1 || !strings.Contains((*alerts)[0], "late (34 days idle)") {
		t.Fatalf("want one operator alert naming late (34 days idle), got %q", *alerts)
	}
}

// Past 30 days but not yet 3 days past: the summary line, no page.
func TestReapUnusedFreeServersPagesOnlyOnceAServerIsThreeDaysPast(t *testing.T) {
	logged := captureLog(t)
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	svc, alerts := unwarnedRig(now)
	delete(svc.cache.(*fakeCache).m, "late")

	svc.ReapUnusedFreeServers(context.Background())

	if !strings.Contains(logged.String(), "1 free server(s) idle 30+ days have no reap warning for this idle stretch, so none of them can be reaped and each keeps its slot: new (31 days idle)") {
		t.Fatalf("summary line missing; log:\n%s", logged.String())
	}
	if len(*alerts) != 0 {
		t.Fatalf("paged the operator for a server 1 day past 30: %q", *alerts)
	}
}

// With no mailer configured no warning can go out, so no free server is ever
// reaped. That must show in the log, not happen silently.
func TestReapUnusedFreeServersLogsThatItHasNoMailer(t *testing.T) {
	logged := captureLog(t)
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	svc, _ := unwarnedRig(now)
	svc.mailer = nil

	svc.ReapUnusedFreeServers(context.Background())

	if !strings.Contains(logged.String(), `warnFreeServerReap: "new": no mailer configured, so no warning goes out and the server will not be reaped`) {
		t.Fatalf("no log line for the missing mailer; log:\n%s", logged.String())
	}
}
