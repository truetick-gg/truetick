package api

import (
	"context"
	"errors"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// --- notifyNextWaitlisted (free-tier funnel spec, Task B4) -----------------

// newNotifySvc wires a Service with the given waitlist fake + a mailer that
// records sends, plus an account "acc-2" with a real (distinct from the
// account id) email address, so tests can assert the mailer was called with
// the ACCOUNT'S EMAIL, not the account id or the waitlist entry itself.
func newNotifySvc(fw *fakeWaitlist) (*Service, *fakeMailer, *fakeAuth) {
	fa := &fakeAuth{users: map[string]store.User{
		"waiter@x.com": {ID: "u-2", Email: "waiter@x.com", AccountID: "acc-2"},
	}}
	fm := &fakeMailer{}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.SetWaitlistStore(fw)
	return svc, fm, fa
}

// Case 1: an oldest un-notified entry gets emailed at the account's real
// address and MarkWaitlistNotified(id) is called with that entry's id.
func TestNotifyNextWaitlistedSendsAndMarks(t *testing.T) {
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	svc, fm, _ := newNotifySvc(fw)

	svc.notifyNextWaitlisted(context.Background(), "eu")

	if len(fm.sent) != 1 {
		t.Fatalf("sent = %d emails, want 1", len(fm.sent))
	}
	if fm.sent[0].to != "waiter@x.com" {
		t.Fatalf("sent to %q, want waiter@x.com (the account's real email, not the account id)", fm.sent[0].to)
	}
	if fm.sent[0].subject == "" {
		t.Fatal("subject is empty")
	}
	if len(fw.notifyCalled) != 1 || fw.notifyCalled[0] != 7 {
		t.Fatalf("notifyCalled = %v, want [7]", fw.notifyCalled)
	}
}

// Case 2: no un-notified entry for the region -> no email, no mark.
func TestNotifyNextWaitlistedNoEntryNoop(t *testing.T) {
	fw := &fakeWaitlist{}
	svc, fm, _ := newNotifySvc(fw)

	svc.notifyNextWaitlisted(context.Background(), "eu")

	if len(fm.sent) != 0 {
		t.Fatalf("sent = %d emails, want 0", len(fm.sent))
	}
	if len(fw.notifyCalled) != 0 {
		t.Fatalf("notifyCalled = %v, want none", fw.notifyCalled)
	}
}

// Case 3: empty region -> no-op (never reaches the store).
func TestNotifyNextWaitlistedEmptyRegionNoop(t *testing.T) {
	fw := &fakeWaitlist{oldestErr: errors.New("must not be called")}
	svc, fm, _ := newNotifySvc(fw)

	svc.notifyNextWaitlisted(context.Background(), "")

	if len(fm.sent) != 0 {
		t.Fatalf("sent = %d emails, want 0", len(fm.sent))
	}
}

// Case 4: a mailer send failure is logged, not propagated — and since the
// account was never actually notified, MarkWaitlistNotified must NOT be
// called (so the sweep can retry the same account next tick).
func TestNotifyNextWaitlistedMailerErrorNotMarked(t *testing.T) {
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	svc, fm, _ := newNotifySvc(fw)
	fm.err = errors.New("smtp down")

	svc.notifyNextWaitlisted(context.Background(), "eu") // must not panic

	if len(fw.notifyCalled) != 0 {
		t.Fatalf("notifyCalled = %v, want none (send failed)", fw.notifyCalled)
	}
}

// Case 5: a store error on the lookup itself is logged, not propagated.
func TestNotifyNextWaitlistedStoreErrorNotPropagated(t *testing.T) {
	fw := &fakeWaitlist{oldestErr: errors.New("db down")}
	svc, fm, _ := newNotifySvc(fw)

	svc.notifyNextWaitlisted(context.Background(), "eu") // must not panic

	if len(fm.sent) != 0 {
		t.Fatalf("sent = %d emails, want 0", len(fm.sent))
	}
}

// Case 6: a mark-notified store failure (after a successful send) is logged,
// not propagated — the email already went out, so the caller's main op must
// still be unaffected.
func TestNotifyNextWaitlistedMarkErrorNotPropagated(t *testing.T) {
	fw := &fakeWaitlist{
		region:    map[string]string{"acc-2": "eu"},
		order:     []string{"acc-2"},
		ids:       map[string]int64{"acc-2": 7},
		notifyErr: errors.New("db down"),
	}
	svc, fm, _ := newNotifySvc(fw)

	svc.notifyNextWaitlisted(context.Background(), "eu") // must not panic

	if len(fm.sent) != 1 {
		t.Fatalf("sent = %d emails, want 1 (send happens before the mark)", len(fm.sent))
	}
}

// Case 7: no mailer configured (nil-safe, mirrors sendInvite/RequestEmailChange) -> no-op.
func TestNotifyNextWaitlistedNilMailerNoop(t *testing.T) {
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	fa := &fakeAuth{users: map[string]store.User{"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"}}}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetWaitlistStore(fw)

	svc.notifyNextWaitlisted(context.Background(), "eu")

	if len(fw.notifyCalled) != 0 {
		t.Fatalf("notifyCalled = %v, want none (no mailer configured)", fw.notifyCalled)
	}
}

// --- slot-release hooks: DeleteServer / SetServerPlan -----------------------

// Case 8: deleting a FREE server releases its region's slot -> notify fires.
func TestDeleteServerFreeServerTriggersNotify(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Plan: "free", State: "hibernated", NodeID: "eu-1"},
	}}
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	fa := &fakeAuth{users: map[string]store.User{
		"a":            {AccountID: "a"},
		"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"},
	}}
	fm := &fakeMailer{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{{ID: "eu-1", Region: "eu", State: "active"}})
	svc.SetWaitlistStore(fw)

	if _, err := svc.DeleteServer(ownerCtx("a"), &pb.DeleteServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	if len(fm.sent) != 1 || fm.sent[0].to != "waiter@x.com" {
		t.Fatalf("sent = %+v, want one email to waiter@x.com", fm.sent)
	}
	if len(fw.notifyCalled) != 1 || fw.notifyCalled[0] != 7 {
		t.Fatalf("notifyCalled = %v, want [7]", fw.notifyCalled)
	}
}

// Case 9: deleting a PAID (metered/flat) server must NOT notify — only a
// free-plan slot release is honestly a free-pool opening.
func TestDeleteServerPaidServerDoesNotNotify(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Plan: "metered", State: "hibernated", NodeID: "eu-1"},
	}}
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	fa := &fakeAuth{users: map[string]store.User{
		"a":            {AccountID: "a"},
		"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"},
	}}
	fm := &fakeMailer{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{{ID: "eu-1", Region: "eu", State: "active"}})
	svc.SetWaitlistStore(fw)

	if _, err := svc.DeleteServer(ownerCtx("a"), &pb.DeleteServerRequest{Id: "s1"}); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	if len(fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none (paid-server delete must not notify)", fm.sent)
	}
	if len(fw.notifyCalled) != 0 {
		t.Fatalf("notifyCalled = %v, want none", fw.notifyCalled)
	}
}

// Case 10: switching a server free -> metered releases the free slot -> notify fires.
func TestSetServerPlanFreeToMeteredTriggersNotify(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Plan: "free", State: "hibernated", NodeID: "eu-1"},
	}}
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	fa := &fakeAuth{users: map[string]store.User{
		"a":            {AccountID: "a"},
		"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"},
	}}
	fm := &fakeMailer{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{{ID: "eu-1", Region: "eu", State: "active"}})
	svc.SetWaitlistStore(fw)

	if _, err := svc.SetServerPlan(ownerCtx("a"), &pb.SetServerPlanRequest{Id: "s1", Plan: "metered"}); err != nil {
		t.Fatalf("SetServerPlan: %v", err)
	}
	if len(fm.sent) != 1 || fm.sent[0].to != "waiter@x.com" {
		t.Fatalf("sent = %+v, want one email to waiter@x.com", fm.sent)
	}
	if len(fw.notifyCalled) != 1 || fw.notifyCalled[0] != 7 {
		t.Fatalf("notifyCalled = %v, want [7]", fw.notifyCalled)
	}
}

// Case 11: switching a server metered -> flat is a paid -> paid change, no
// free slot is released -> notify must NOT fire.
func TestSetServerPlanMeteredToFlatDoesNotNotify(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "a", Plan: "metered", State: "hibernated", NodeID: "eu-1"},
	}}
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	fa := &fakeAuth{users: map[string]store.User{
		"a":            {AccountID: "a"},
		"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"},
	}}
	fm := &fakeMailer{}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry([]store.Node{{ID: "eu-1", Region: "eu", State: "active"}})
	svc.SetWaitlistStore(fw)

	if _, err := svc.SetServerPlan(ownerCtx("a"), &pb.SetServerPlanRequest{Id: "s1", Plan: "flat"}); err != nil {
		t.Fatalf("SetServerPlan: %v", err)
	}
	if len(fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none (paid -> paid change must not notify)", fm.sent)
	}
	if len(fw.notifyCalled) != 0 {
		t.Fatalf("notifyCalled = %v, want none", fw.notifyCalled)
	}
}

// --- claim-clear: CreateServer's free-success path --------------------------

// Case 12: a successful free-plan create marks the new owner's account
// claimed on the waitlist (MarkWaitlistClaimed), so it drops off the list it
// may have been sitting on.
func TestCreateServerFreeSuccessMarksWaitlistClaimed(t *testing.T) {
	svc, fc, _, _ := newFreeTierSvc()
	fw := &fakeWaitlist{}
	svc.SetWaitlistStore(fw)

	if _, err := svc.CreateServer(ownerCtx("a"), freeCreateReq("s1")); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if _, ok := fc.m["s1"]; !ok {
		t.Fatal("server was not created")
	}
	if len(fw.claimCalled) != 1 || fw.claimCalled[0] != "a" {
		t.Fatalf("claimCalled = %v, want [a]", fw.claimCalled)
	}
}

// Case 13: a metered create must NOT touch the waitlist at all.
func TestCreateServerMeteredDoesNotMarkClaimed(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fa := &fakeAuth{users: map[string]store.User{}}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	fw := &fakeWaitlist{}
	svc.SetWaitlistStore(fw)

	if _, err := svc.CreateServer(ownerCtx("a"), &pb.CreateServerRequest{
		Id: "s1", Hostname: "h1", Container: "mc_s1", AccountId: "a", RamMb: 4096,
	}); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if len(fw.claimCalled) != 0 {
		t.Fatalf("claimCalled = %v, want none (metered create)", fw.claimCalled)
	}
}

// --- SweepFreeWaitlist: control-node periodic re-offer ----------------------

// Case 14: a region with an open free slot and an un-notified waitlist entry
// gets notified.
func TestSweepFreeWaitlistNotifiesOpenRegion(t *testing.T) {
	nodes := []store.Node{{ID: "eu-1", Region: "eu", State: "active", FreePoolCores: 1.0}} // 2 slots
	fb := &fakeBilling{freeByNode: map[string]int64{"eu-1": 1}}                            // 1 open
	fa := &fakeAuth{users: map[string]store.User{"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"}}}
	fm := &fakeMailer{}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry(nodes)
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	svc.SetWaitlistStore(fw)

	svc.SweepFreeWaitlist(context.Background())

	if len(fm.sent) != 1 || fm.sent[0].to != "waiter@x.com" {
		t.Fatalf("sent = %+v, want one email to waiter@x.com", fm.sent)
	}
}

// Case 15: a region with NO open slots (region already at capacity) is
// skipped — no notify attempt at all.
func TestSweepFreeWaitlistSkipsFullRegion(t *testing.T) {
	nodes := []store.Node{{ID: "eu-1", Region: "eu", State: "active", FreePoolCores: 1.0}} // 2 slots
	fb := &fakeBilling{freeByNode: map[string]int64{"eu-1": 2}}                            // 0 open
	fa := &fakeAuth{users: map[string]store.User{"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"}}}
	fm := &fakeMailer{}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry(nodes)
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	svc.SetWaitlistStore(fw)

	svc.SweepFreeWaitlist(context.Background())

	if len(fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none (region has no open slots)", fm.sent)
	}
}

// Case 16: an open slot but nobody waiting in that region -> no-op, no panic.
func TestSweepFreeWaitlistSkipsWhenNobodyWaiting(t *testing.T) {
	nodes := []store.Node{{ID: "eu-1", Region: "eu", State: "active", FreePoolCores: 1.0}}
	fb := &fakeBilling{freeByNode: map[string]int64{"eu-1": 0}}
	fm := &fakeMailer{}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry(nodes)
	svc.SetWaitlistStore(&fakeWaitlist{}) // nobody on any list

	svc.SweepFreeWaitlist(context.Background())

	if len(fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none (nobody waiting)", fm.sent)
	}
}

// Case 17: Sweep notifies for a region whose ONLY open slots are on the
// second node — the first (ID-sorted) node has NO free budget at all
// (FreePoolCores 0, cap 0, contributes nothing), so a sweep that only ever
// looked at nodes[0] (the pre-Task-4 behavior) would see total=0 and skip;
// freeRegionStats sums BOTH nodes and finds eu-2's open slots (spec §2.4).
func TestSweepSeesOpenSlotsOnSecondNode(t *testing.T) {
	nodes := []store.Node{
		{ID: "eu-1", Region: "eu", State: "active", FreePoolCores: 0},   // no free budget
		{ID: "eu-2", Region: "eu", State: "active", FreePoolCores: 1.0}, // cap 2, open
	}
	fb := &fakeBilling{freeByNode: map[string]int64{"eu-2": 0}} // eu-2 fully open
	fa := &fakeAuth{users: map[string]store.User{"waiter@x.com": {AccountID: "acc-2", Email: "waiter@x.com"}}}
	fm := &fakeMailer{}
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{}, fa, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, &fakeMembers{}, 0, 0, 0, "", nil, fm, false, "https://truetick.gg", nil, 0, &fakeRouter{})
	svc.SetNodeRegistry(nodes)
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	svc.SetWaitlistStore(fw)

	svc.SweepFreeWaitlist(context.Background())

	if len(fm.sent) != 1 || fm.sent[0].to != "waiter@x.com" {
		t.Fatalf("sent = %+v, want one email to waiter@x.com (open slot lives on eu-2)", fm.sent)
	}
}

// While the free plan is closed, a waitlister is never told a free slot opened —
// neither by the per-delete hook nor by the hourly sweep.
func TestNotifyNextWaitlistedSilentWhenFreePlanEnded(t *testing.T) {
	FreePlanEnded = true
	t.Cleanup(func() { FreePlanEnded = false })
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": "eu"},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	svc, fm, _ := newNotifySvc(fw)
	svc.notifyNextWaitlisted(context.Background(), "eu")
	svc.SweepFreeWaitlist(context.Background())
	if len(fm.sent) != 0 || len(fw.notifyCalled) != 0 {
		t.Fatalf("sent %d emails, marked %v — want none", len(fm.sent), fw.notifyCalled)
	}
}
