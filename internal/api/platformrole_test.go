package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestPlatformRankLadder(t *testing.T) {
	for role, want := range map[string]int{"admin": 2, "staff": 1, "user": 0, "": 0, "staf": 0} {
		if got := platformRank(role); got != want {
			t.Errorf("platformRank(%q) = %d, want %d", role, got, want)
		}
	}
}

// The privilege lives on the USER, not the account. AccountRole's account-keyed
// lookup (SELECT role FROM users WHERE account_id = $1, :one, no LIMIT) meant a
// second user added to an admin's account inherited admin. This is that hole.
func TestRequireAdminIsUserScoped(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{
		"u-boss":  {role: "admin"},
		"u-guest": {role: "user"},
	}}
	svc := newPlatformSvc(fm)

	if err := svc.requireAdmin(userCtx("acc-1", "u-boss")); err != nil {
		t.Fatalf("admin user rejected: %v", err)
	}
	// Same account, different user: not an admin.
	if err := svc.requireAdmin(userCtx("acc-1", "u-guest")); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("second user on the admin account: code = %v, want PermissionDenied", status.Code(err))
	}
}

func TestRequireStaffAdmitsStaffAndAdminOnly(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{
		"u-boss":  {role: "admin"},
		"u-staff": {role: "staff"},
		"u-plain": {role: "user"},
	}}
	svc := newPlatformSvc(fm)

	if err := svc.requireStaff(userCtx("acc-1", "u-staff")); err != nil {
		t.Fatalf("staff rejected by requireStaff: %v", err)
	}
	if err := svc.requireStaff(userCtx("acc-1", "u-boss")); err != nil {
		t.Fatalf("admin rejected by requireStaff: %v", err)
	}
	if err := svc.requireStaff(userCtx("acc-1", "u-plain")); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("plain user: code = %v, want PermissionDenied", status.Code(err))
	}
	// Staff is NOT an admin.
	if err := svc.requireAdmin(userCtx("acc-1", "u-staff")); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("staff at the admin gate: code = %v, want PermissionDenied", status.Code(err))
	}
}

func TestPlatformGatesRejectShapesWithoutAnActingUser(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{"u-boss": {role: "admin"}}}
	svc := newPlatformSvc(fm)

	// No x-account-id at all.
	if err := svc.requireAdmin(context.Background()); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no caller: code = %v, want PermissionDenied", status.Code(err))
	}
	// Account asserted, no acting user (the ttk_/bot shape). Admin RPCs are
	// keyDenied, so this shape never legitimately reaches an admin gate.
	if err := svc.requireAdmin(ownerCtx("acc-1")); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("actor-kind account: code = %v, want PermissionDenied", status.Code(err))
	}
	// Unknown user: UserSecurity errors, and an error is no role at all.
	if err := svc.requireStaff(userCtx("acc-1", "u-nobody")); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("unknown user: code = %v, want PermissionDenied", status.Code(err))
	}
}

// newPlatformSvc is a Service wired with nothing but the Members fake these
// gates read. Every other dependency stays nil/zero — the gates must not touch
// them, and a panic here would say they do.
func newPlatformSvc(fm *fakeMembers) *Service {
	return NewService(&fakeCache{m: nil}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: nil}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm,
		0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

// The reviewer role is deliberately OUTSIDE the rank ladder: rank expresses a
// MINIMUM, and a minimum would hand reviewer every requireStaff RPC — the
// exact surface ADR-0082 exists to withhold. Pinned so a later "fix" that
// gives it a rank fails here first.
func TestReviewerHasNoRank(t *testing.T) {
	if got := platformRank("reviewer"); got != 0 {
		t.Fatalf("platformRank(reviewer) = %d, want 0 (outside the ladder)", got)
	}
}

func TestHasPlatformRoleAcceptsOnlyTheNamedRoles(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{
		"u-rev":   {role: "reviewer"},
		"u-staff": {role: "staff"},
		"u-plain": {role: "user"},
	}}
	svc := newPlatformSvc(fm)

	if err := svc.hasPlatformRole(userCtx("acc-x", "u-rev"), "admin", "reviewer"); err != nil {
		t.Fatalf("reviewer refused by a gate that names it: %v", err)
	}
	if err := svc.hasPlatformRole(userCtx("acc-x", "u-staff"), "admin", "reviewer"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("staff got %v, want PermissionDenied from a gate that does not name it", status.Code(err))
	}
	if err := svc.hasPlatformRole(userCtx("acc-x", "u-plain"), "admin", "staff", "reviewer"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("plain user got %v, want PermissionDenied", status.Code(err))
	}
	// The refusal must not name the roles it wanted.
	err := svc.hasPlatformRole(userCtx("acc-x", "u-plain"), "reviewer")
	if got := status.Convert(err).Message(); got != "admin only" {
		t.Fatalf("refusal message = %q, want %q", got, "admin only")
	}
}

// Fail-closed: an unknown user (UserSecurity errors) and a caller with no
// acting user are both refusals, never a pass.
func TestHasPlatformRoleFailsClosed(t *testing.T) {
	fm := &fakeMembers{userSecurityData: map[string]fakeUserSecurity{"u-rev": {role: "reviewer"}}}
	svc := newPlatformSvc(fm)

	if err := svc.hasPlatformRole(userCtx("acc-x", "u-unknown"), "reviewer"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("unknown user got %v, want PermissionDenied", status.Code(err))
	}
	if err := svc.hasPlatformRole(context.Background(), "reviewer"); err == nil {
		t.Fatal("callerless context passed the gate")
	}
}
