package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func memberSvc(roles map[string]map[string]string) *Service {
	return &Service{members: &fakeMembers{roles: roles}}
}

func TestRequireMemberOf(t *testing.T) {
	roles := map[string]map[string]string{
		"acc-1": {"owner-1": "owner", "member-1": "member"},
	}
	s := memberSvc(roles)

	if err := s.requireMemberOf(userCtx("acc-1", "owner-1"), "acc-1", "member"); err != nil {
		t.Fatalf("owner@member: %v", err)
	}
	if err := s.requireMemberOf(userCtx("acc-1", "owner-1"), "acc-1", "owner"); err != nil {
		t.Fatalf("owner@owner: %v", err)
	}
	if err := s.requireMemberOf(userCtx("acc-1", "member-1"), "acc-1", "member"); err != nil {
		t.Fatalf("member@member: %v", err)
	}
	if err := s.requireMemberOf(userCtx("acc-1", "member-1"), "acc-1", "owner"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member@owner = %v, want PermissionDenied", status.Code(err))
	}
	if err := s.requireMemberOf(userCtx("acc-1", "stranger"), "acc-1", "member"); status.Code(err) != codes.NotFound {
		t.Fatalf("stranger = %v, want NotFound", status.Code(err))
	}
	if err := s.requireMemberOf(userCtx("acc-OTHER", "owner-1"), "acc-1", "member"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("account mismatch = %v, want PermissionDenied", status.Code(err))
	}
	// A caller that declares it acts for the whole account (API key, bot) is
	// owner-equivalent — this is the assertion that used to read
	// "no x-user-id → treated as owner".
	if err := s.requireMemberOf(ownerCtx("acc-1"), "acc-1", "owner"); err != nil {
		t.Fatalf("actor-kind=account@owner: %v", err)
	}
	// The shape that inference used to cover — an account with no acting user
	// and no declared kind — is now denied.
	if err := s.requireMemberOf(panelNoUserCtx("acc-1"), "acc-1", "owner"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no-user-id@owner = %v, want PermissionDenied", status.Code(err))
	}
	// missing caller entirely → PermissionDenied
	if err := s.requireMemberOf(context.Background(), "acc-1", "member"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no caller = %v, want PermissionDenied", status.Code(err))
	}
}

func TestRoleRankOrdering(t *testing.T) {
	if !(roleRank("owner") > roleRank("member")) {
		t.Fatalf("owner(%d) must outrank member(%d)", roleRank("owner"), roleRank("member"))
	}
	if roleRank("nonsense") != 0 {
		t.Fatalf("unknown role rank = %d, want 0", roleRank("nonsense"))
	}
}

// Final-fix item 5: roleRank's "unknown roles rank 0" comment is true for the
// CALLER's role (denies a stranger, correct) but false for the GATE's
// minRole — a mistyped/unranked minRole also ranks 0, so
// roleRank(role) < roleRank(minRole) becomes rank(x) < 0, which is false for
// EVERY known role. A member would then pass an owner-only gate typo'd as
// e.g. "ownre". requireMemberOf must fail closed (Internal — a programming
// error, not a user state) when minRole itself is not a ranked role.
func TestRequireMemberOfUnrankedMinRoleFailsClosed(t *testing.T) {
	s := memberSvc(map[string]map[string]string{"acc-1": {"owner-1": "owner"}})
	if err := s.requireMemberOf(userCtx("acc-1", "owner-1"), "acc-1", "ownre"); status.Code(err) != codes.Internal {
		t.Fatalf("owner@typo'd minRole = %v, want Internal (fail closed)", status.Code(err))
	}
	// Even an actor-kind=account caller (owner-equivalent, ttk_ key / bot) must
	// not sail past a broken gate — this is a programming error independent
	// of who is calling.
	if err := s.requireMemberOf(ownerCtx("acc-1"), "acc-1", "ownre"); status.Code(err) != codes.Internal {
		t.Fatalf("actor-kind=account@typo'd minRole = %v, want Internal (fail closed)", status.Code(err))
	}
}

// A platform admin is not a member of a customer's account. ADR-0025 promised
// an override; without it, closing the fail-open branch 404s the admin panel.
func TestRequireMemberOfAdminOverride(t *testing.T) {
	s := &Service{members: &fakeMembers{
		roles:            map[string]map[string]string{"acc-cust": {"owner-c": "owner"}},
		userSecurityData: map[string]fakeUserSecurity{"admin-1": {role: "admin", epoch: 0}},
	}}
	if err := s.requireMemberOf(userCtx("acc-cust", "admin-1"), "acc-cust", "owner"); err != nil {
		t.Fatalf("admin on a foreign account: %v, want nil", err)
	}
}

// An admin who IS a member of the customer account, at a role below the gate's
// minimum, still passes — the override is about who you are, not what role the
// membership table happens to give you.
func TestRequireMemberOfAdminOverridesInsufficientRole(t *testing.T) {
	s := &Service{members: &fakeMembers{
		roles:            map[string]map[string]string{"acc-cust": {"admin-1": "member"}},
		userSecurityData: map[string]fakeUserSecurity{"admin-1": {role: "admin", epoch: 0}},
	}}
	if err := s.requireMemberOf(userCtx("acc-cust", "admin-1"), "acc-cust", "owner"); err != nil {
		t.Fatalf("admin with member role @owner: %v, want nil", err)
	}
}

// A non-admin stranger stays NotFound, and a lookup FAILURE must not be
// mistaken for admin (the fake errors for unseeded users — fail closed).
func TestRequireMemberOfStrangerStillDenied(t *testing.T) {
	s := &Service{members: &fakeMembers{
		roles:            map[string]map[string]string{"acc-cust": {"owner-c": "owner"}},
		userSecurityData: map[string]fakeUserSecurity{"nobody": {role: "user", epoch: 0}},
	}}
	if err := s.requireMemberOf(userCtx("acc-cust", "nobody"), "acc-cust", "member"); status.Code(err) != codes.NotFound {
		t.Fatalf("non-admin stranger = %v, want NotFound", status.Code(err))
	}
	if err := s.requireMemberOf(userCtx("acc-cust", "unseeded"), "acc-cust", "member"); status.Code(err) != codes.NotFound {
		t.Fatalf("lookup error = %v, want NotFound (fail closed)", status.Code(err))
	}
}

func TestRequireMemberOfClosesFailOpen(t *testing.T) {
	s := memberSvc(map[string]map[string]string{"acc-1": {"owner-1": "owner", "member-1": "member"}})

	// A panel-shaped caller with no acting user is no longer "the owner".
	if err := s.requireMemberOf(panelNoUserCtx("acc-1"), "acc-1", "member"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no x-user-id = %v, want PermissionDenied", status.Code(err))
	}
	// An API key / the bot still acts for the whole account.
	if err := s.requireMemberOf(ownerCtx("acc-1"), "acc-1", "owner"); err != nil {
		t.Fatalf("actor-kind=account @owner: %v, want nil", err)
	}
	// A real member still cannot reach owner-only.
	if err := s.requireMemberOf(userCtx("acc-1", "member-1"), "acc-1", "owner"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member@owner = %v, want PermissionDenied", status.Code(err))
	}
	// A caller from another tenant is rejected before the kind is consulted.
	if err := s.requireMemberOf(ownerCtx("acc-OTHER"), "acc-1", "member"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("cross-tenant = %v, want PermissionDenied", status.Code(err))
	}
}

// limited is the lowest rank: it satisfies NOTHING that today's gates ask for.
// Every existing requireMemberOf call site asks for "member" or "owner", so the
// role is fail-closed by construction — this test is the thing that keeps it so.
func TestLimitedRoleRanksBelowMember(t *testing.T) {
	if !(roleRank("member") > roleRank("limited")) {
		t.Fatalf("member(%d) must outrank limited(%d)", roleRank("member"), roleRank("limited"))
	}
	if roleRank("limited") == 0 {
		t.Fatal("limited must be ranked (0 means unknown/denied everywhere, incl. ownServer)")
	}

	s := memberSvc(map[string]map[string]string{"acc-1": {"lim-1": "limited"}})
	if err := s.requireMemberOf(userCtx("acc-1", "lim-1"), "acc-1", "member"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("limited@member = %v, want PermissionDenied", status.Code(err))
	}
	if err := s.requireMemberOf(userCtx("acc-1", "lim-1"), "acc-1", "owner"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("limited@owner = %v, want PermissionDenied", status.Code(err))
	}
	if err := s.requireMemberOf(userCtx("acc-1", "lim-1"), "acc-1", "limited"); err != nil {
		t.Fatalf("limited@limited: %v", err)
	}
}

// requireMemberOfRole reports WHICH role passed the gate, so ownServer can run
// the per-server ACL only for "limited" and callers that are owner-equivalent
// (api key, bot, platform admin) never pay for a second lookup.
func TestRequireMemberOfRoleReportsResolvedRole(t *testing.T) {
	s := memberSvc(map[string]map[string]string{
		"acc-1": {"owner-1": "owner", "member-1": "member", "lim-1": "limited"},
	})
	cases := []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"owner", userCtx("acc-1", "owner-1"), "owner"},
		{"member", userCtx("acc-1", "member-1"), "member"},
		{"limited", userCtx("acc-1", "lim-1"), "limited"},
		{"actor-kind account is owner-equivalent", ownerCtx("acc-1"), "owner"},
	}
	for _, c := range cases {
		got, err := s.requireMemberOfRole(c.ctx, "acc-1", "limited")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Fatalf("%s: role = %q, want %q", c.name, got, c.want)
		}
	}

	// Both platform-admin override branches are owner-equivalent (ADR-0025) and
	// must report "owner", not the admin's own (absent or insufficient)
	// membership role. Same fixtures as TestRequireMemberOfAdminOverride /
	// TestRequireMemberOfAdminOverridesInsufficientRole, which only assert
	// err == nil via the requireMemberOf wrapper and so would not catch a
	// regression that returned "" or the raw membership role here.
	adminNotMember := &Service{members: &fakeMembers{
		roles:            map[string]map[string]string{"acc-cust": {"owner-c": "owner"}},
		userSecurityData: map[string]fakeUserSecurity{"admin-1": {role: "admin", epoch: 0}},
	}}
	if got, err := adminNotMember.requireMemberOfRole(userCtx("acc-cust", "admin-1"), "acc-cust", "owner"); err != nil || got != "owner" {
		t.Fatalf("admin not a member of the account: role = %q, err = %v, want \"owner\", nil", got, err)
	}

	adminInsufficientRole := &Service{members: &fakeMembers{
		roles:            map[string]map[string]string{"acc-cust": {"admin-1": "member"}},
		userSecurityData: map[string]fakeUserSecurity{"admin-1": {role: "admin", epoch: 0}},
	}}
	if got, err := adminInsufficientRole.requireMemberOfRole(userCtx("acc-cust", "admin-1"), "acc-cust", "owner"); err != nil || got != "owner" {
		t.Fatalf("admin with member role @owner: role = %q, err = %v, want \"owner\", nil", got, err)
	}
}
