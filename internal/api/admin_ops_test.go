package api

import (
	"errors"
	"sort"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// opsSvc builds a Service wired with the given cache/router/admin-ops/
// forensics/audit stores, seeded with an admin role for adminAcct and a
// plain "user" role for "acc-user" (mirrors forensicsSvc/freezeSvc).
func opsSvc(fc *fakeCache, fr *fakeRouter, ao AdminOpsStore, ff ForensicsStore, as AuditStore) *Service {
	fa := &fakeAdmin{roles: map[string]string{adminAcct: "admin", "acc-user": "user"}}
	members := membersMirroringRoles(fa)
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{},
		nil, fa, members, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
	if ao != nil {
		svc.SetAdminOpsStore(ao)
	}
	if ff != nil {
		svc.SetForensicsStore(ff)
	}
	if as != nil {
		svc.SetAuditStore(as)
	}
	return svc
}

// TestAdminSetAccountFrozenRequiresAdmin verifies a non-admin caller is
// rejected with PermissionDenied before any store/router side effect.
func TestAdminSetAccountFrozenRequiresAdmin(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fr := &fakeRouter{}
	ao := &fakeAdminOpsStore{}
	svc := opsSvc(fc, fr, ao, nil, nil)

	_, err := svc.AdminSetAccountFrozen(platformCtx("acc-user"), &pb.AdminSetAccountFrozenRequest{
		AccountId: "acc1", Frozen: true, Reason: "abuse",
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", status.Code(err))
	}
	if len(ao.setCalls) != 0 {
		t.Errorf("SetAccountFrozen called for a non-admin caller: %+v", ao.setCalls)
	}
	if len(fr.hibernateCalls) != 0 {
		t.Errorf("Hibernate called for a non-admin caller: %v", fr.hibernateCalls)
	}
}

// TestAdminSetAccountFrozenEmptyAccountIDRejected verifies a request with no
// account_id is rejected with InvalidArgument before touching the store or
// router (reviewer Minor from the Task 3 review).
func TestAdminSetAccountFrozenEmptyAccountIDRejected(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{}}
	fr := &fakeRouter{}
	ao := &fakeAdminOpsStore{}
	svc := opsSvc(fc, fr, ao, nil, nil)

	_, err := svc.AdminSetAccountFrozen(adminCtx(), &pb.AdminSetAccountFrozenRequest{
		AccountId: "", Frozen: true, Reason: "abuse",
	})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
	if len(ao.setCalls) != 0 {
		t.Errorf("SetAccountFrozen called despite empty account_id: %+v", ao.setCalls)
	}
	if len(fr.hibernateCalls) != 0 {
		t.Errorf("Hibernate called despite empty account_id: %v", fr.hibernateCalls)
	}
}

// TestAdminSetAccountFrozenEmptyReasonRejected verifies freezing with an
// empty (or whitespace-only, which sanitizeAuditText reduces to empty)
// reason is rejected with InvalidArgument before touching the store.
func TestAdminSetAccountFrozenEmptyReasonRejected(t *testing.T) {
	cases := []string{"", "   ", "\n\t"}
	for _, reason := range cases {
		fc := &fakeCache{m: map[string]store.Server{}}
		fr := &fakeRouter{}
		ao := &fakeAdminOpsStore{}
		svc := opsSvc(fc, fr, ao, nil, nil)

		_, err := svc.AdminSetAccountFrozen(adminCtx(), &pb.AdminSetAccountFrozenRequest{
			AccountId: "acc1", Frozen: true, Reason: reason,
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("reason=%q: code = %v, want InvalidArgument", reason, status.Code(err))
		}
		if len(ao.setCalls) != 0 {
			t.Errorf("reason=%q: SetAccountFrozen called despite empty reason: %+v", reason, ao.setCalls)
		}
	}
}

// TestAdminSetAccountFrozenStopsRunningServers is the brief's core scenario:
// an account with 2 running servers + 1 hibernated server. Freezing must:
//   - call the store with (acct, sanitized-reason, true);
//   - Hibernate exactly the 2 running servers (not the hibernated one);
//   - report servers_stopped == 2;
//   - record one server_events row (kind admin.stop, detail "account frozen")
//     and one audit row per stopped server.
func TestAdminSetAccountFrozenStopsRunningServers(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"run-1": {ID: "run-1", AccountID: "acc1", State: "running"},
		"run-2": {ID: "run-2", AccountID: "acc1", State: "running"},
		"hib-1": {ID: "hib-1", AccountID: "acc1", State: "hibernated"},
		"other": {ID: "other", AccountID: "acc-other", State: "running"}, // different account: must be untouched
	}}
	fr := &fakeRouter{}
	ao := &fakeAdminOpsStore{}
	ff := &fakeForensics{}
	as := &fakeAuditStore{}
	svc := opsSvc(fc, fr, ao, ff, as)

	resp, err := svc.AdminSetAccountFrozen(adminCtx(), &pb.AdminSetAccountFrozenRequest{
		AccountId: "acc1", Frozen: true, Reason: "chargeback fraud",
	})
	if err != nil {
		t.Fatalf("AdminSetAccountFrozen: %v", err)
	}
	if !resp.Frozen {
		t.Errorf("resp.Frozen = false, want true")
	}
	if resp.ServersStopped != 2 {
		t.Fatalf("resp.ServersStopped = %d, want 2", resp.ServersStopped)
	}

	gotCalls := append([]string(nil), fr.hibernateCalls...)
	sort.Strings(gotCalls)
	if want := []string{"run-1", "run-2"}; len(gotCalls) != len(want) || gotCalls[0] != want[0] || gotCalls[1] != want[1] {
		t.Fatalf("hibernateCalls = %v, want exactly %v (not hib-1 or other)", fr.hibernateCalls, want)
	}

	if len(ao.setCalls) != 1 {
		t.Fatalf("setCalls = %+v, want exactly 1", ao.setCalls)
	}
	if c := ao.setCalls[0]; c.Account != "acc1" || c.Reason != "chargeback fraud" || !c.Frozen {
		t.Errorf("setCalls[0] = %+v, want {acc1 \"chargeback fraud\" true}", c)
	}

	if len(ff.recorded) != 2 {
		t.Fatalf("recorded server_events = %d, want 2: %+v", len(ff.recorded), ff.recorded)
	}
	for _, e := range ff.recorded {
		if e.Kind != "admin.stop" || e.Detail != "account frozen" {
			t.Errorf("event = %+v, want kind=admin.stop detail=%q", e, "account frozen")
		}
		if e.ServerID != "run-1" && e.ServerID != "run-2" {
			t.Errorf("event for unexpected server: %+v", e)
		}
	}

	if len(as.inserted) != 2 {
		t.Fatalf("inserted audit rows = %d, want 2: %+v", len(as.inserted), as.inserted)
	}
	for _, a := range as.inserted {
		if a.Action != "power.stop" {
			t.Errorf("audit action = %q, want power.stop", a.Action)
		}
		// The audit row must be attributed to the TARGET account (acc1), not the
		// admin's own account (adminAcct) — otherwise the owner's audit tab shows
		// a foreign admin account-id on this row while the sibling server_events
		// row (checked above) correctly carries the target account, and the two
		// forensic trails disagree.
		if a.AccountID != "acc1" {
			t.Errorf("audit AccountID = %q, want %q (target account, not admin %q)", a.AccountID, "acc1", adminAcct)
		}
	}
}

// TestAdminSetAccountFrozenBestEffortContinuesPastHibernateError is the
// forward-dep requirement from the Task 2 review: the flat biller SKIPS
// frozen accounts entirely (no charge, no hibernate-enforcement), so this
// freeze RPC's stop-loop is the ONLY thing that stops a frozen account's
// running servers. A Hibernate error on one server must NOT skip the
// remaining ones (best-effort, "continue" not "break"), and servers_stopped
// must count only the successful stops.
func TestAdminSetAccountFrozenBestEffortContinuesPastHibernateError(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"run-1": {ID: "run-1", AccountID: "acc1", State: "running"},
		"run-2": {ID: "run-2", AccountID: "acc1", State: "running"}, // this one fails to hibernate
		"run-3": {ID: "run-3", AccountID: "acc1", State: "running"},
	}}
	fr := &fakeRouter{hibernateErrByID: map[string]error{"run-2": errors.New("docker: container gone")}}
	ao := &fakeAdminOpsStore{}
	ff := &fakeForensics{}
	as := &fakeAuditStore{}
	svc := opsSvc(fc, fr, ao, ff, as)

	resp, err := svc.AdminSetAccountFrozen(adminCtx(), &pb.AdminSetAccountFrozenRequest{
		AccountId: "acc1", Frozen: true, Reason: "abuse",
	})
	if err != nil {
		t.Fatalf("AdminSetAccountFrozen: %v", err)
	}

	// All three must have been ATTEMPTED regardless of map iteration order —
	// the loop must not stop at the first error.
	gotCalls := append([]string(nil), fr.hibernateCalls...)
	sort.Strings(gotCalls)
	want := []string{"run-1", "run-2", "run-3"}
	if len(gotCalls) != len(want) || gotCalls[0] != want[0] || gotCalls[1] != want[1] || gotCalls[2] != want[2] {
		t.Fatalf("hibernateCalls = %v, want all 3 attempted: %v", fr.hibernateCalls, want)
	}

	// Only the 2 successes count.
	if resp.ServersStopped != 2 {
		t.Fatalf("resp.ServersStopped = %d, want 2 (run-2's failure must not inflate or block the count)", resp.ServersStopped)
	}
	if len(ff.recorded) != 2 {
		t.Fatalf("recorded server_events = %d, want 2 (only the successful stops)", len(ff.recorded))
	}
	if len(as.inserted) != 2 {
		t.Fatalf("inserted audit rows = %d, want 2 (only the successful stops)", len(as.inserted))
	}
	for _, e := range ff.recorded {
		if e.ServerID == "run-2" {
			t.Errorf("run-2 (Hibernate error) must not get a success event: %+v", e)
		}
	}
}

// TestAdminSetAccountFrozenUnfreeze verifies unfreezing calls the store with
// (acct, "", false), never touches the router, and reports frozen=false. The
// reason is optional when unfreezing.
func TestAdminSetAccountFrozenUnfreeze(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"run-1": {ID: "run-1", AccountID: "acc1", State: "running"},
	}}
	fr := &fakeRouter{}
	ao := &fakeAdminOpsStore{}
	svc := opsSvc(fc, fr, ao, nil, nil)

	resp, err := svc.AdminSetAccountFrozen(adminCtx(), &pb.AdminSetAccountFrozenRequest{
		AccountId: "acc1", Frozen: false,
	})
	if err != nil {
		t.Fatalf("AdminSetAccountFrozen unfreeze: %v", err)
	}
	if resp.Frozen {
		t.Errorf("resp.Frozen = true, want false")
	}
	if resp.ServersStopped != 0 {
		t.Errorf("resp.ServersStopped = %d, want 0", resp.ServersStopped)
	}
	if len(fr.hibernateCalls) != 0 {
		t.Errorf("Hibernate called on unfreeze: %v", fr.hibernateCalls)
	}
	if len(ao.setCalls) != 1 {
		t.Fatalf("setCalls = %+v, want exactly 1", ao.setCalls)
	}
	if c := ao.setCalls[0]; c.Account != "acc1" || c.Reason != "" || c.Frozen {
		t.Errorf("setCalls[0] = %+v, want {acc1 \"\" false}", c)
	}
}

// TestAdminSetAccountFrozenStopsStartingServers is finding 1 from the final
// whole-branch review: a wake in-flight past the admit gate must not survive
// a freeze — otherwise it completes and the server runs UNBILLED FOREVER (the
// flat biller skips frozen accounts entirely, including its own
// hibernate-enforcement, and the idle culler exempts flat plans). The
// stop-loop must therefore target "starting" as well as "running" (not
// "hibernated"); router.Hibernate blocks on the per-server lock, so it simply
// waits out the in-flight boot and then stops it.
func TestAdminSetAccountFrozenStopsStartingServers(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"run-1":   {ID: "run-1", AccountID: "acc1", State: "running"},
		"start-1": {ID: "start-1", AccountID: "acc1", State: "starting"},
		"hib-1":   {ID: "hib-1", AccountID: "acc1", State: "hibernated"},
	}}
	fr := &fakeRouter{}
	ao := &fakeAdminOpsStore{}
	svc := opsSvc(fc, fr, ao, nil, nil)

	resp, err := svc.AdminSetAccountFrozen(adminCtx(), &pb.AdminSetAccountFrozenRequest{
		AccountId: "acc1", Frozen: true, Reason: "abuse",
	})
	if err != nil {
		t.Fatalf("AdminSetAccountFrozen: %v", err)
	}
	if resp.ServersStopped != 2 {
		t.Fatalf("resp.ServersStopped = %d, want 2 (running + starting)", resp.ServersStopped)
	}

	gotCalls := append([]string(nil), fr.hibernateCalls...)
	sort.Strings(gotCalls)
	if want := []string{"run-1", "start-1"}; len(gotCalls) != len(want) || gotCalls[0] != want[0] || gotCalls[1] != want[1] {
		t.Fatalf("hibernateCalls = %v, want exactly %v (running + starting, not hib-1)", fr.hibernateCalls, want)
	}
}
