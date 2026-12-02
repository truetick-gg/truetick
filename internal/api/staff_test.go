package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// assistantUserCtx is userCtx plus x-actor-kind: assistant — what
// assistant.ScopedContext (internal/assistant/tools.go) produces for a tool
// call. Only the actor kind differs from userCtx: same account, same acting
// user, so any behavior difference from userCtx is attributable to that one
// declared kind alone.
func assistantUserCtx(accountID, userID string) context.Context {
	return metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-account-id", accountID, "x-user-id", userID, "x-actor-kind", actorKindAssistant))
}

// staffReadable must never name a mutating RPC. scopeByMethod already
// classifies every method read/write for ttk_ keys and scopes_test.go proves
// that table complete — so this reuses that classification instead of keeping a
// second read/write truth that could drift from it.
func TestStaffReadableIsReadOnly(t *testing.T) {
	readOnly := map[string]bool{ScopeServersRead: true, ScopeFilesRead: true, ScopeBillingRead: true}
	for m := range staffReadable {
		scope, ok := scopeByMethod[m]
		if !ok {
			t.Errorf("%s: absent from scopeByMethod — classify it there first", m)
			continue
		}
		if !readOnly[scope] {
			t.Errorf("%s: scope %q is not read-only; staff must not reach it", m, scope)
		}
	}
}

func TestPlatformOverrideAdminCrossesEverything(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{"u-boss": {role: "admin"}}}
	svc := newPlatformSvc(fm)
	// No method stamped at all: a full admin still crosses (ADR-0025 unchanged).
	if !svc.platformOverride(userCtx("acc-x", "u-boss"), "u-boss") {
		t.Fatal("admin override refused")
	}
}

func TestPlatformOverrideStaffIsLimitedToTheAllowlist(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{
		"u-staff": {role: "staff"},
		"u-plain": {role: "user"},
	}}
	svc := newPlatformSvc(fm)

	read := withMethod(userCtx("acc-x", "u-staff"), pb.ControlPlane_GetWallet_FullMethodName)
	if !svc.platformOverride(read, "u-staff") {
		t.Fatal("staff refused on an allowlisted read")
	}
	write := withMethod(userCtx("acc-x", "u-staff"), pb.ControlPlane_StopServer_FullMethodName)
	if svc.platformOverride(write, "u-staff") {
		t.Fatal("staff crossed into a customer account on StopServer")
	}
	// No stamp: the request did not pass the interceptor. Deny.
	if svc.platformOverride(userCtx("acc-x", "u-staff"), "u-staff") {
		t.Fatal("staff crossed with no method stamped")
	}
	// A plain user never crosses, allowlisted method or not.
	if svc.platformOverride(withMethod(userCtx("acc-x", "u-plain"), pb.ControlPlane_GetWallet_FullMethodName), "u-plain") {
		t.Fatal("plain user crossed into a customer account")
	}
	// A non-allowlisted READ (not a write, not a missing stamp, not a plain
	// user) must also be refused. Without this, `return ok &&
	// readOnly[scopeByMethod[m]]` — any read-only RPC, not just the three
	// named in staffReadable — passes the whole suite: ListServers is
	// scoped servers:read (scopeByMethod), same class as GetWallet, but is
	// NOT in staffReadable and must stay refused (final fix wave, I2).
	otherRead := withMethod(userCtx("acc-x", "u-staff"), pb.ControlPlane_ListServers_FullMethodName)
	if svc.platformOverride(otherRead, "u-staff") {
		t.Fatal("staff crossed into a customer account on a non-allowlisted read (ListServers)")
	}
}

// TestStaffReadableIsExactly pins the allowlist's CONTENTS, not just that each
// member is read-only (TestStaffReadableIsReadOnly above). Without this, the
// suite cannot tell "these exact three RPCs" from "any read-only RPC" — a
// fourth entry, or a swap to `readOnly[scopeByMethod[m]]` in platformOverride,
// leaves every other test in this file green (final fix wave, I2).
func TestStaffReadableIsExactly(t *testing.T) {
	want := map[string]bool{
		pb.ControlPlane_GetWallet_FullMethodName:         true,
		pb.ControlPlane_ListLedger_FullMethodName:        true,
		pb.ControlPlane_GetAccountLimits_FullMethodName:  true,
		pb.ControlPlane_ListServerDomains_FullMethodName: true,
	}
	if len(staffReadable) != len(want) {
		t.Fatalf("staffReadable has %d entries, want exactly %d: %v", len(staffReadable), len(want), staffReadable)
	}
	for m := range want {
		if !staffReadable[m] {
			t.Errorf("staffReadable missing expected entry %s", m)
		}
	}
	for m := range staffReadable {
		if !want[m] {
			t.Errorf("staffReadable has unexpected entry %s — justify it here and in the design doc, or remove it", m)
		}
	}
}

// TestRequireMemberOfRoleStaffOverride drives a staff caller through the REAL
// cross-tenant gate (requireMemberOfRole), not the platformOverride helper
// directly — the spec named this instrument (§ "Прибор", item 4/5) and it was
// never built; staff_test.go only ever called platformOverride. A staff caller
// on an allowlisted method must resolve to "owner" on a FOREIGN account; a
// non-allowlisted method must be refused instead.
func TestRequireMemberOfRoleStaffOverride(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{
		"u-staff": {role: "staff"},
	}}
	svc := newPlatformSvc(fm)
	// u-staff is not a member of acc-customer at all (fm.roles is empty) — the
	// override is the ONLY path that can let this call through.
	allowlisted := withMethod(userCtx("acc-customer", "u-staff"), pb.ControlPlane_GetWallet_FullMethodName)
	role, err := svc.requireMemberOfRole(allowlisted, "acc-customer", "member")
	if err != nil {
		t.Fatalf("staff on an allowlisted method against a foreign account: %v", err)
	}
	if role != "owner" {
		t.Fatalf("staff override role = %q, want owner", role)
	}

	notAllowlisted := withMethod(userCtx("acc-customer", "u-staff"), pb.ControlPlane_ListServers_FullMethodName)
	if _, err := svc.requireMemberOfRole(notAllowlisted, "acc-customer", "member"); status.Code(err) == codes.OK {
		t.Fatal("staff on a non-allowlisted method reached a foreign account")
	}
}

// TestPlatformOverrideReviewerNeverCrosses is the instrument the spec named
// (§ "Прибор", Go item 2) and nobody built: platformOverride is the ONE path by
// which a platform role acts on an account it is not a member of, so "reviewer
// gets no cross-account access" is a claim only this function can settle.
//
// It is green today by construction — platformRank("reviewer") is 0, so the
// switch falls through both cases — and that is exactly the property worth
// pinning: the day somebody ranks reviewer to "fix" a gate, this goes red
// before a reviewer reads a stranger's wallet. Every staffReadable method plus
// the no-stamp context, mirroring the staff test above.
func TestPlatformOverrideReviewerNeverCrosses(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{"u-rev": {role: "reviewer"}}}
	svc := newPlatformSvc(fm)

	for m := range staffReadable {
		if svc.platformOverride(withMethod(userCtx("acc-customer", "u-rev"), m), "u-rev") {
			t.Errorf("reviewer crossed into a customer account on %s", m)
		}
	}
	// No method stamped: the request did not pass the interceptor. Staff is
	// denied here and so must reviewer — a role with no rank must not find a
	// hole where the ranked one does not.
	if svc.platformOverride(userCtx("acc-customer", "u-rev"), "u-rev") {
		t.Error("reviewer crossed with no method stamped")
	}
	// And through the REAL gate, not just the helper: a reviewer is not a
	// member of acc-customer, so nothing but the override could let this pass.
	// Any non-OK code is a refusal here (a non-member gets NotFound — the
	// existing "do not confirm the account exists" answer), so crossing is the
	// only thing this asserts, exactly like the staff case above.
	allowlisted := withMethod(userCtx("acc-customer", "u-rev"), pb.ControlPlane_GetWallet_FullMethodName)
	if _, err := svc.requireMemberOfRole(allowlisted, "acc-customer", "member"); status.Code(err) == codes.OK {
		t.Error("reviewer reached a foreign account through requireMemberOfRole")
	}
}

// TestAssistantActorKindExcludedFromPlatformOverride is the fix for the
// review finding on Task 5: ADR-0099 says the assistant acts only for real
// members, but platformOverride grants a platform admin owner-equivalent
// access to EVERY account unconditionally (ADR-0025) — a hole the assistant
// must not inherit, since it would let an admin who is not a member of the
// account drive the assistant against it and read that account's servers.
//
// Drives the REAL gate the assistant's tools go through (ownServer, via
// assistant.ScopedContext's metadata), not platformOverride directly, and
// pairs each admin case with the SAME caller minus x-actor-kind to prove the
// exclusion is scoped to the assistant kind alone — an admin acting through
// the ordinary panel path is unaffected.
func TestAssistantActorKindExcludedFromPlatformOverride(t *testing.T) {
	fc := &fakeCache{m: map[string]store.Server{
		"srv-cust": {ID: "srv-cust", AccountID: "acc-cust", State: "hibernated"},
	}}
	fm := &fakeMembers{
		roles:            map[string]map[string]string{"acc-cust": {"owner-c": "owner"}},
		userSecurityData: map[string]fakeUserSecurity{"admin-1": {role: "admin", epoch: 0}},
	}
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: nil}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm,
		0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})

	// admin-1 is a platform admin but not a member of acc-cust at all. Acting
	// through the assistant (x-actor-kind: assistant), the override must NOT
	// fire: same result as any non-member stranger.
	if _, err := svc.ownServer(assistantUserCtx("acc-cust", "admin-1"), "srv-cust"); status.Code(err) != codes.NotFound {
		t.Fatalf("assistant-driven admin on a foreign account: %v, want NotFound", status.Code(err))
	}

	// The SAME admin, SAME account, WITHOUT x-actor-kind: assistant (the
	// ordinary panel path) — unchanged behavior: the override still fires and
	// the admin reaches the server.
	if _, err := svc.ownServer(userCtx("acc-cust", "admin-1"), "srv-cust"); err != nil {
		t.Fatalf("panel-driven admin on a foreign account: %v, want nil (override unaffected)", err)
	}

	// requireMemberOfRole's OTHER platformOverride site (rank-shortfall, not
	// "no membership row") must also exclude the assistant kind: seed admin-1
	// as a member of acc-cust below the gate's minimum.
	fm.roles["acc-cust"]["admin-1"] = "member"
	if _, err := svc.requireMemberOfRole(assistantUserCtx("acc-cust", "admin-1"), "acc-cust", "owner"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("assistant-driven admin with insufficient own role: %v, want PermissionDenied", status.Code(err))
	}
	if _, err := svc.requireMemberOfRole(userCtx("acc-cust", "admin-1"), "acc-cust", "owner"); err != nil {
		t.Fatalf("panel-driven admin with insufficient own role: %v, want nil (override unaffected)", err)
	}
}
