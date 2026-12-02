package api

import (
	"context"
	"reflect"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// A server's id is its name, freed the moment it is deleted, and its
// activity-log rows outlive it (no FK since migration 0045). The Audit tab of
// a server made later under the name — by another account, perhaps — lists
// only its own life: the rows from before it existed are someone else's
// actions, player names and file paths.
func TestTheAuditTabShowsOnlyThisServersLife(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	created := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	srv := fc.m["s1"]
	srv.CreatedAt = created
	fc.m["s1"] = srv
	as := &fakeAuditStore{inserted: []store.AuditEntry{
		{ID: "old", ServerID: "s1", AccountID: "someone-else", Action: "file.delete", Detail: "plugins/secret.yml", CreatedAt: created.Add(-time.Hour)},
		{ID: "mine", ServerID: "s1", AccountID: "acct", Action: "power.start", CreatedAt: created.Add(time.Hour)},
	}}
	svc := auditSvc(fc, as)

	out, err := svc.ListServerAudit(ownerCtx("acct"), &pb.ListServerAuditRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range out.GetEntries() {
		actions = append(actions, e.GetAccountId()+" "+e.GetAction())
	}
	if !reflect.DeepEqual(actions, []string{"acct power.start"}) {
		t.Fatalf("listed %v, want only this server's row", actions)
	}
	if !as.listedSince.Equal(created) {
		t.Fatalf("listed since %v, want the server's creation %v", as.listedSince, created)
	}
}

// The public page's player peaks and its uptime's start-state read the same
// per-id history: a sample or a state event from before this server existed
// belongs to another server that held the name.
func TestPublicStatusIgnoresAnEarlierServerUnderTheName(t *testing.T) {
	svc, fc := newAlertSvc()
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "again.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	srv := fc.m["s1"]
	srv.State = "hibernated"
	srv.CreatedAt = now.Add(-72 * time.Hour)
	fc.m["s1"] = srv
	fc.playerSamples = map[string][]fakePlayerSample{"s1": {
		{at: now.Add(-5 * 24 * time.Hour), players: 50}, // the earlier server's crowd
		{at: now.Add(-24 * time.Hour), players: 3},
	}}
	// The earlier server was running when it went; this one has had no state
	// change since it was made and sleeps now.
	fc.events = map[string][]store.ServerEvent{"s1": {
		{ID: "e0", ServerID: "s1", Kind: "state.running", CreatedAt: now.Add(-4 * 24 * time.Hour)},
	}}

	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatal(err)
	}
	if res.PeakPlayers_7D != 3 {
		t.Fatalf("PeakPlayers_7D = %d, want 3 — 50 was another server's", res.PeakPlayers_7D)
	}
	if res.UptimePct_7D != 0 {
		t.Fatalf("UptimePct_7D = %.2f, want 0 — this server has slept since it was made; the running event is another server's", res.UptimePct_7D)
	}
}

// A server moved to another account (a support runbook updates the row's
// account; its activity-log rows stay) shows its new owner only the rows
// written for that account.
func TestTheAuditTabShowsOnlyTheOwnersAccount(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	created := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	srv := fc.m["s1"]
	srv.CreatedAt = created
	fc.m["s1"] = srv
	as := &fakeAuditStore{inserted: []store.AuditEntry{
		{ID: "before", ServerID: "s1", AccountID: "previous-owner", Action: "players.op", Detail: "SomePlayer", CreatedAt: created.Add(time.Hour)},
		{ID: "mine", ServerID: "s1", AccountID: "acct", Action: "power.start", CreatedAt: created.Add(2 * time.Hour)},
	}}
	svc := auditSvc(fc, as)
	out, err := svc.ListServerAudit(ownerCtx("acct"), &pb.ListServerAuditRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.GetEntries()) != 1 || out.GetEntries()[0].GetAccountId() != "acct" {
		t.Fatalf("listed %+v, want only the owner account's row", out.GetEntries())
	}
	if as.listedAccount != "acct" {
		t.Fatalf("listed for account %q, want the server's (acct)", as.listedAccount)
	}
}

// The tick history starts no earlier than the server's creation: the minutes
// of a server deleted earlier under the name are another server's.
func TestTickHistoryStartsAtTheServersCreation(t *testing.T) {
	now := time.Unix(1_785_000_060, 0)
	svc, th := tickHistoryTestServer(nil, now)
	fc := svc.cache.(*fakeCache)
	created := now.Add(-2 * time.Hour)
	srv := fc.m["s1"]
	srv.CreatedAt = created
	fc.m["s1"] = srv
	if _, err := svc.GetServerTickHistory(ownerCtx("a"), &pb.GetServerTickHistoryRequest{Id: "s1", Hours: 24}); err != nil {
		t.Fatal(err)
	}
	if len(th.sinceArgs) != 1 || !th.sinceArgs[0].Equal(created) {
		t.Fatalf("queried since %v, want the server's creation %v", th.sinceArgs, created)
	}
}

// A diagnosis from before the server existed is another server's: it is not
// listed, and it does not hold this server's first diagnosis in the cooldown.
func TestDiagnosesStartAtTheServersCreation(t *testing.T) {
	svc, _, fds := newDiagnosticsTestService(t)
	fc := svc.cache.(*fakeCache)
	created := time.Now().Add(-time.Minute)
	srv := fc.m["s1"]
	srv.CreatedAt = created
	fc.m["s1"] = srv
	fds.rows = map[string]store.Diagnostic{
		"earlier": {ID: "earlier", ServerID: "s1", NodeID: "eu-5", CoreType: "PAPER", CreatedAt: created.Add(-time.Minute)},
	}
	list, err := svc.ListServerDiagnostics(ownerCtx("a1"), &pb.ListServerDiagnosticsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(list.GetDiagnostics()); n != 0 {
		t.Fatalf("listed %d diagnoses, want none — the only one predates this server", n)
	}
	if _, err := svc.RunServerDiagnostic(ownerCtx("a1"), &pb.RunServerDiagnosticRequest{Id: "s1"}); status.Code(err) == codes.ResourceExhausted {
		t.Fatalf("the earlier server's diagnosis held this one in the cooldown: %v", err)
	}
}

// The deletion's line is written while the server's lock is held: a create of
// the same name waits for that lock, and a line written after it would be
// newer than the next server's creation — in its log.
func TestTheDeletionIsLoggedUnderTheLock(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Plan: "metered", State: "hibernated", NodeID: "eu-1"},
	}}
	ctl := &insideCtl{}
	svc := NewService(fc, ctl, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{"a": {AccountID: "a"}}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	as := &lockWitnessAudit{fakeAuditStore: &fakeAuditStore{}, ctl: ctl}
	svc.SetAuditStore(as)
	if _, err := svc.DeleteServer(ownerCtx("a"), &pb.DeleteServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	if !as.logged {
		t.Fatal("no server.delete line")
	}
	if !as.underLock {
		t.Fatal("server.delete was written after the server's lock was let go")
	}
}

// lockWitnessAudit notes whether server.delete was written under ctl's lock.
type lockWitnessAudit struct {
	*fakeAuditStore
	ctl               *insideCtl
	logged, underLock bool
}

func (w *lockWitnessAudit) InsertAudit(ctx context.Context, e store.AuditEntry) error {
	if e.Action == "server.delete" {
		w.logged, w.underLock = true, w.ctl.inside
	}
	return w.fakeAuditStore.InsertAudit(ctx, e)
}

// A server younger than a day: its 24-hour player peak starts at its creation
// too — an earlier server's crowd from the same day is not its own.
func TestTheDayPeakOfAYoungServerIsItsOwn(t *testing.T) {
	svc, fc := newAlertSvc()
	ctx := ownerCtx("a")
	if _, err := svc.CreateServer(ctx, &pb.CreateServerRequest{Id: "s1", Hostname: "young2.na.truetick.gg", Container: "mc_s1", RamMb: 2048, AccountId: "a"}); err != nil {
		t.Fatal(err)
	}
	en, err := svc.SetPublicStatus(ctx, &pb.SetPublicStatusRequest{Id: "s1", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	srv := fc.m["s1"]
	srv.CreatedAt = now.Add(-2 * time.Hour)
	fc.m["s1"] = srv
	fc.playerSamples = map[string][]fakePlayerSample{"s1": {
		{at: now.Add(-10 * time.Hour), players: 40}, // the earlier server's
		{at: now.Add(-time.Hour), players: 2},
	}}
	res, err := svc.GetPublicServerStatus(context.Background(), &pb.GetPublicServerStatusRequest{Slug: en.PublicSlug})
	if err != nil {
		t.Fatal(err)
	}
	if res.PeakPlayers_24H != 2 {
		t.Fatalf("PeakPlayers_24H = %d, want 2 — 40 was another server's", res.PeakPlayers_24H)
	}
}
