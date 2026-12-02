package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mchost/internal/store"
)

// paidReapFixture is one paid server s1 on account "a" (owner owner@x.com,
// role "user"), hibernated, last started idle ago, warned warnedAgo ago
// (0 = never), on a sweep clock at now — after paidReapFrom unless a test
// moves it.
type paidReapFixture struct {
	fc  *fakeCache
	fr  *fakeRouter
	fb  *fakeBackupStore
	frs *fakeReaperStore
	fw  *fakeWaitlist
	fm  *fakeMailer
	fa  *fakeAuth
	svc *Service
}

func newPaidReapFixture(t *testing.T, plan string, idle, warnedAgo time.Duration, now time.Time) *paidReapFixture {
	t.Helper()
	lastActive := now.Add(-idle)
	srv := store.Server{ID: "s1", Hostname: "oldsmp", AccountID: "a", NodeID: "eu-1", Plan: plan, State: "hibernated",
		CreatedAt: lastActive.Add(-10 * day), LastActiveAt: &lastActive}
	if warnedAgo > 0 {
		w := now.Add(-warnedAgo)
		srv.ReapWarnedAt = &w
	}
	f := &paidReapFixture{
		fc: &fakeCache{m: map[string]store.Server{"s1": srv}},
		fr: &fakeRouter{}, fb: &fakeBackupStore{}, fw: &fakeWaitlist{}, fm: &fakeMailer{},
		fa: &fakeAuth{users: map[string]store.User{"owner@x.com": {AccountID: "a", Email: "owner@x.com", Role: "user", EmailVerified: true}}},
	}
	f.frs = &fakeReaperStore{fc: f.fc}
	f.svc = newReapSvc(f.fc, f.fr, f.fb, f.frs, f.fw, f.fm, f.fa, now)
	return f
}

func (f *paidReapFixture) reaped() bool {
	_, ok := f.fc.m["s1"]
	return !ok
}

var afterPaidReapFrom = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

// A metered server asleep 54 days gets the one warning — the paid email, not
// the free tier's — and stays; a second pass sends nothing.
func TestReapIdlePaidServersWarnsAt53Days(t *testing.T) {
	f := newPaidReapFixture(t, "metered", 54*day, 0, afterPaidReapFrom)

	f.svc.ReapIdlePaidServers(context.Background())
	f.svc.ReapIdlePaidServers(context.Background())

	if len(f.fm.sent) != 1 || f.fm.sent[0].to != "owner@x.com" {
		t.Fatalf("sent = %+v, want one warning to owner@x.com", f.fm.sent)
	}
	if f.fm.sent[0].subject != "Your server will be removed for inactivity" {
		t.Fatalf("subject = %q, want the paid warning", f.fm.sent[0].subject)
	}
	// The date in it is the earliest reap: 7 days after the email.
	if want := afterPaidReapFrom.Add(7 * day).Format("Jan 2, 2006 15:04 UTC"); !strings.Contains(f.fm.sent[0].body, want) {
		t.Fatalf("body %q does not name %q", f.fm.sent[0].body, want)
	}
	if f.reaped() || f.fr.deprovisionedKeepBackup != "" {
		t.Fatal("a warning must not remove the server")
	}
}

// 52 days asleep: nothing yet.
func TestReapIdlePaidServersLeaves52Days(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 52*day, 0, afterPaidReapFrom)
	f.svc.ReapIdlePaidServers(context.Background())
	if len(f.fm.sent) != 0 || f.reaped() {
		t.Fatalf("sent = %+v, reaped = %v; want neither at 52 days", f.fm.sent, f.reaped())
	}
}

// 61 days asleep and warned 8 days ago: backed up (kept), deprovisioned with
// the backup kept, row deleted — and no waitlist re-offer, that is the free
// tier's.
func TestReapIdlePaidServersReapsAt60DaysAWeekAfterTheWarning(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)

	f.svc.ReapIdlePaidServers(context.Background())

	if !f.reaped() {
		t.Fatal("row must be deleted")
	}
	if f.fr.deprovisionedKeepBackup != "s1" || f.fr.deprovisioned != "" {
		t.Fatalf("deprovisionedKeepBackup = %q, deprovisioned = %q; want the backup-keeping variant only", f.fr.deprovisionedKeepBackup, f.fr.deprovisioned)
	}
	if len(f.fb.inserted) != 1 || f.fb.inserted[0].ServerID != "s1" {
		t.Fatalf("backup inserted = %+v, want one for s1", f.fb.inserted)
	}
	if len(f.fw.notifyCalled) != 0 {
		t.Fatalf("notifyCalled = %v, want none for a paid server", f.fw.notifyCalled)
	}
	if len(f.fm.sent) != 0 {
		t.Fatalf("sent = %+v, want no email at the reap", f.fm.sent)
	}
}

// Warned 6 days ago: the 7-day lead isn't over, so it stays even at 61 days.
func TestReapIdlePaidServersWaitsSevenDaysAfterTheWarning(t *testing.T) {
	f := newPaidReapFixture(t, "metered", 61*day, 6*day, afterPaidReapFrom)
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() {
		t.Fatal("reaped 6 days after the warning; the lead is 7")
	}
}

// Asleep 90 days and never warned (it crossed 53 days before paidReapFrom):
// the first pass warns, it does not remove.
func TestReapIdlePaidServersWarnsFirstEvenLongPastSixtyDays(t *testing.T) {
	f := newPaidReapFixture(t, "metered", 90*day, 0, afterPaidReapFrom)
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() {
		t.Fatal("removed without a warning")
	}
	if len(f.fm.sent) != 1 {
		t.Fatalf("sent = %d emails, want 1", len(f.fm.sent))
	}
}

// Before paidReapFrom (the Terms §5 day) the sweep does nothing — not even the
// warning, which already says the server will be removed.
func TestReapIdlePaidServersDoesNothingBeforeTheTermsDay(t *testing.T) {
	f := newPaidReapFixture(t, "metered", 90*day, 8*day, paidReapFrom.Add(-time.Minute))
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() || len(f.fm.sent) != 0 {
		t.Fatalf("reaped = %v, sent = %d; want nothing before %s", f.reaped(), len(f.fm.sent), paidReapFrom)
	}
}

// A platform admin's servers are the founder's to remove: no warning, no reap.
func TestReapIdlePaidServersSkipsAPlatformAdminsServers(t *testing.T) {
	for _, warnedAgo := range []time.Duration{0, 8 * day} {
		f := newPaidReapFixture(t, "flat", 61*day, warnedAgo, afterPaidReapFrom)
		u := f.fa.users["owner@x.com"]
		u.Role = "admin"
		f.fa.users["owner@x.com"] = u
		f.svc.ReapIdlePaidServers(context.Background())
		if f.reaped() || len(f.fm.sent) != 0 {
			t.Fatalf("warnedAgo %v: reaped = %v, sent = %d; want an admin's server left alone", warnedAgo, f.reaped(), len(f.fm.sent))
		}
	}
}

// An owner the reaper cannot resolve is skipped, never removed on a guess.
func TestReapIdlePaidServersSkipsAnUnresolvableOwner(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	f.fa.users = map[string]store.User{}
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() {
		t.Fatal("removed a server whose owner could not be resolved")
	}
}

// The paid sweep leaves free and running servers alone, and the free sweep
// leaves paid ones alone.
func TestReapSweepsStayInTheirPlans(t *testing.T) {
	f := newPaidReapFixture(t, "free", 61*day, 8*day, afterPaidReapFrom)
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() || len(f.fm.sent) != 0 {
		t.Fatal("the paid sweep touched a free server")
	}

	f = newPaidReapFixture(t, "metered", 61*day, 8*day, afterPaidReapFrom)
	srv := f.fc.m["s1"]
	srv.State = "running"
	f.fc.m["s1"] = srv
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() || len(f.fm.sent) != 0 {
		t.Fatal("the paid sweep touched a running server")
	}

	f = newPaidReapFixture(t, "metered", 61*day, 8*day, afterPaidReapFrom)
	f.svc.ReapUnusedFreeServers(context.Background())
	if f.reaped() || len(f.fm.sent) != 0 {
		t.Fatal("the free sweep touched a paid server")
	}
}

// A paid server woken since the list read is not removed: the in-lock re-read
// sees the new idle stretch.
func TestReapIdlePaidServersInLockRecheckSeesAWake(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	listed := f.fc.m["s1"]
	woke := afterPaidReapFrom.Add(-time.Hour)
	cur := listed
	cur.LastActiveAt = &woke
	cur.ReapWarnedAt = nil
	f.fc.m["s1"] = cur
	f.svc.reapIdleServer(context.Background(), paidReapPolicy, listed)
	if f.reaped() {
		t.Fatal("removed a server woken an hour ago")
	}
}

// The day the code waits for is the day /terms and the announcement name;
// web/test/claims-sentinel.test.ts holds the other side.
func TestPaidReapNumbers(t *testing.T) {
	if paidReapAfter-paidReapWarnAfter != 7*day {
		t.Fatalf("warn lead = %v, the email and Terms say 7 days", paidReapAfter-paidReapWarnAfter)
	}
	if paidReapAfter != 60*day {
		t.Fatalf("paidReapAfter = %v, Terms say 60 days", paidReapAfter)
	}
	if got := paidReapFrom.Format("2006-01-02"); got != "2026-12-01" {
		t.Fatalf("paidReapFrom = %s", got)
	}
}

// An owner who pressed Start and was refused (node full, low disk, empty
// wallet) has not abandoned the server: the paid clock restarts at the
// request (start_requested_at), not only at a start that came up.
func TestReapIdlePaidServersCountsFromARefusedStart(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	srv := f.fc.m["s1"]
	asked := afterPaidReapFrom.Add(-2 * day)
	srv.StartRequestedAt = &asked
	f.fc.m["s1"] = srv
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() || len(f.fm.sent) != 0 {
		t.Fatalf("reaped = %v, sent = %d; a Start two days ago must restart the 60 days", f.reaped(), len(f.fm.sent))
	}
}

// The free reaper keeps its own clock: a refused free start (hours used up)
// does not keep a free slot forever.
func TestFreeReapIgnoresStartRequests(t *testing.T) {
	f := newPaidReapFixture(t, "free", 31*day, 4*day, afterPaidReapFrom)
	srv := f.fc.m["s1"]
	asked := afterPaidReapFrom.Add(-2 * day)
	srv.StartRequestedAt = &asked
	f.fc.m["s1"] = srv
	f.svc.ReapUnusedFreeServers(context.Background())
	if !f.reaped() {
		t.Fatal("the free reaper must count from the last run only")
	}
}

// A frozen account's servers are under review and can't be started: left alone.
func TestReapIdlePaidServersSkipsAFrozenAccount(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	f.svc.SetAdminOpsStore(&fakeAdminOpsStore{frozen: true})
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() {
		t.Fatal("removed a frozen account's server")
	}
	f = newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	f.svc.SetAdminOpsStore(&fakeAdminOpsStore{frozenErr: errors.New("db down")})
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() {
		t.Fatal("removed a server whose frozen state could not be read")
	}
}

// The final backup holds files, not the managed database: a server with one
// is left alone.
func TestReapIdlePaidServersSkipsAServerWithAManagedDatabase(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	ds := newFakeDatabaseStore()
	ds.m["s1"] = store.ServerDatabase{ServerID: "s1", DBName: "s_s1", DBUser: "u_s1"}
	f.svc.SetDatabaseStore(ds)
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() || len(f.fm.sent) != 0 {
		t.Fatalf("reaped = %v, sent = %d; want a server with a database left alone", f.reaped(), len(f.fm.sent))
	}
	// Without one, the same server goes.
	f = newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	f.svc.SetDatabaseStore(newFakeDatabaseStore())
	f.svc.ReapIdlePaidServers(context.Background())
	if !f.reaped() {
		t.Fatal("a server without a database must still be removed")
	}
}

// A node move in flight: the deprovision would remove the source under the copy.
func TestReapIdlePaidServersSkipsAServerBeingMoved(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	f.svc.SetMoveWatcher(fakeMoveWatcher{"s1": true})
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() || f.fr.deprovisionedKeepBackup != "" {
		t.Fatal("removed a server mid-move")
	}
}

// A Velocity proxy that anchors a network is never removed: its row delete
// would cascade the whole network away.
func TestReapIdlePaidServersSkipsANetworkAnchor(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	fn := newFakeNetworks()
	f.fc.nets = fn.nets
	fn.servers = f.fc.m
	f.svc.SetNetworksStore(fn)
	seedNetwork(t, f.fc, fn, "a", "s1", "eu")
	srv := f.fc.m["s1"]
	lastActive := afterPaidReapFrom.Add(-61 * day)
	warned := afterPaidReapFrom.Add(-8 * day)
	srv.Plan, srv.State, srv.Hostname = "flat", "hibernated", "proxy"
	srv.CreatedAt, srv.LastActiveAt, srv.ReapWarnedAt = lastActive.Add(-day), &lastActive, &warned
	f.fc.m["s1"] = srv
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() || f.fr.deprovisionedKeepBackup != "" {
		t.Fatal("removed a network's anchor proxy")
	}
}

// After the row is gone the reap does what DeleteServer does: the
// per-server collaborator state goes too.
func TestReapIdlePaidServersRunsTheDeleteHooks(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	var forgot []string
	f.svc.SetOnServerDeleted(func(id string) { forgot = append(forgot, id) })
	f.svc.ReapIdlePaidServers(context.Background())
	if !f.reaped() || len(forgot) != 1 || forgot[0] != "s1" {
		t.Fatalf("reaped = %v, onServerDeleted = %v; want [s1]", f.reaped(), forgot)
	}
}

// One pass sends at most paidReapWarnsPerPass warnings; the rest go out on
// the next passes, each with its own 7-day lead.
func TestReapIdlePaidServersCapsWarningsPerPass(t *testing.T) {
	f := newPaidReapFixture(t, "metered", 54*day, 0, afterPaidReapFrom)
	base := f.fc.m["s1"]
	for i := 0; i < paidReapWarnsPerPass+5; i++ {
		srv := base
		srv.ID = fmt.Sprintf("x%02d", i)
		f.fc.m[srv.ID] = srv
	}
	f.svc.ReapIdlePaidServers(context.Background())
	if len(f.fm.sent) != paidReapWarnsPerPass {
		t.Fatalf("first pass sent %d warnings, want %d", len(f.fm.sent), paidReapWarnsPerPass)
	}
	f.svc.ReapIdlePaidServers(context.Background())
	if len(f.fm.sent) != paidReapWarnsPerPass+6 {
		t.Fatalf("after the second pass %d warnings, want all %d", len(f.fm.sent), paidReapWarnsPerPass+6)
	}
}

// A server that ran for months and stopped yesterday is one day idle: the
// paid clock counts from the stop (last_stopped_at), not from the start that
// began the run (idle-removal review, C1).
func TestReapIdlePaidServersCountsFromTheLastStop(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 90*day, 0, afterPaidReapFrom)
	srv := f.fc.m["s1"]
	stopped := afterPaidReapFrom.Add(-day)
	srv.LastStoppedAt = &stopped
	f.fc.m["s1"] = srv
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() || len(f.fm.sent) != 0 {
		t.Fatalf("reaped = %v, sent = %d; a server stopped yesterday is not 60 days idle", f.reaped(), len(f.fm.sent))
	}
}

// An owner whose email was never verified gets no Terms notice and no
// reliable warning: their servers are left alone.
func TestReapIdlePaidServersSkipsAnUnverifiedOwner(t *testing.T) {
	f := newPaidReapFixture(t, "flat", 61*day, 8*day, afterPaidReapFrom)
	u := f.fa.users["owner@x.com"]
	u.EmailVerified = false
	f.fa.users["owner@x.com"] = u
	f.svc.ReapIdlePaidServers(context.Background())
	if f.reaped() {
		t.Fatal("removed an unverified owner's server")
	}
}

// Failed sends don't use up the per-pass cap: twenty dead addresses can't
// stop everyone else's warning.
func TestReapIdlePaidServersCapCountsOnlySentWarnings(t *testing.T) {
	f := newPaidReapFixture(t, "metered", 54*day, 0, afterPaidReapFrom)
	f.fm.err = errors.New("550 mailbox unavailable")
	base := f.fc.m["s1"]
	for i := 0; i < paidReapWarnsPerPass+5; i++ {
		srv := base
		srv.ID = fmt.Sprintf("x%02d", i)
		f.fc.m[srv.ID] = srv
	}
	f.svc.ReapIdlePaidServers(context.Background())
	if len(f.fm.sent) != paidReapWarnsPerPass+6 {
		t.Fatalf("tried %d sends, want every one of %d (failures don't count toward the cap)", len(f.fm.sent), paidReapWarnsPerPass+6)
	}
}
