package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// membersRPCSvc builds a Service wired with the provided fakeMembers.
func membersRPCSvc(fm *fakeMembers) *Service {
	return &Service{members: fm}
}

// --- ListMembers ---

func TestListMembers_OwnerOK(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "member-1": "member"},
		},
		users: map[string]store.User{
			"owner-1":  {Email: "owner@x.com"},
			"member-1": {Email: "member@x.com"},
		},
	}
	svc := membersRPCSvc(fm)

	resp, err := svc.ListMembers(userCtx("acc-1", "owner-1"), &pb.ListMembersRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("ListMembers owner: %v", err)
	}
	if len(resp.Members) != 2 {
		t.Fatalf("ListMembers: want 2 members, got %d", len(resp.Members))
	}
}

func TestListMembers_MemberDenied(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "member-1": "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.ListMembers(userCtx("acc-1", "member-1"), &pb.ListMembersRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member ListMembers = %v, want PermissionDenied", status.Code(err))
	}
}

// --- RemoveMember ---

func TestRemoveMember_OwnerOK(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "member-1": "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.RemoveMember(userCtx("acc-1", "owner-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "member-1"})
	if err != nil {
		t.Fatalf("RemoveMember owner: %v", err)
	}
	// member-1 should be gone
	if _, ok := fm.roles["acc-1"]["member-1"]; ok {
		t.Fatal("member-1 still present after removal")
	}
}

func TestRemoveMember_MemberDenied(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "member-1": "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.RemoveMember(userCtx("acc-1", "member-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "owner-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member RemoveMember = %v, want PermissionDenied", status.Code(err))
	}
}

func TestRemoveMember_LastOwnerBlocked(t *testing.T) {
	// Only one owner — removing them must be FailedPrecondition.
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.RemoveMember(userCtx("acc-1", "owner-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "owner-1"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("last-owner remove = %v, want FailedPrecondition", status.Code(err))
	}
	// Still there.
	if _, ok := fm.roles["acc-1"]["owner-1"]; !ok {
		t.Fatal("last owner was removed despite FailedPrecondition")
	}
}

// --- SetMemberRole ---

func TestSetMemberRole_OwnerPromotes(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "member-1": "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.SetMemberRole(userCtx("acc-1", "owner-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "member-1", Role: "owner"})
	if err != nil {
		t.Fatalf("SetMemberRole promote: %v", err)
	}
	if fm.roles["acc-1"]["member-1"] != "owner" {
		t.Fatalf("member-1 role = %q, want owner", fm.roles["acc-1"]["member-1"])
	}
}

func TestSetMemberRole_OwnerDemotes(t *testing.T) {
	// Two owners so demoting one is safe.
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "owner-2": "owner"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.SetMemberRole(userCtx("acc-1", "owner-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "owner-2", Role: "member"})
	if err != nil {
		t.Fatalf("SetMemberRole demote: %v", err)
	}
	if fm.roles["acc-1"]["owner-2"] != "member" {
		t.Fatalf("owner-2 role = %q, want member", fm.roles["acc-1"]["owner-2"])
	}
}

func TestSetMemberRole_MemberDenied(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "member-1": "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.SetMemberRole(userCtx("acc-1", "member-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "owner-1", Role: "member"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member SetMemberRole = %v, want PermissionDenied", status.Code(err))
	}
}

func TestSetMemberRole_InvalidRole(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.SetMemberRole(userCtx("acc-1", "owner-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "owner-1", Role: "superadmin"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid role = %v, want InvalidArgument", status.Code(err))
	}
}

func TestSetMemberRole_LastOwnerDemoteBlocked(t *testing.T) {
	// Only one owner — demoting to "member" must be FailedPrecondition.
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.SetMemberRole(userCtx("acc-1", "owner-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "owner-1", Role: "member"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("last-owner demote = %v, want FailedPrecondition", status.Code(err))
	}
	// Role unchanged.
	if fm.roles["acc-1"]["owner-1"] != "owner" {
		t.Fatalf("last owner was demoted despite FailedPrecondition")
	}
}

// --- ListInvites ---

func TestListInvites_OwnerOK(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner"},
		},
		invites: map[string]*store.Invite{
			"tok1": {Token: "tok1", AccountID: "acc-1", Email: "invite@x.com", Role: "member"},
		},
	}
	svc := membersRPCSvc(fm)

	resp, err := svc.ListInvites(userCtx("acc-1", "owner-1"), &pb.ListInvitesRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("ListInvites owner: %v", err)
	}
	if len(resp.Invites) != 1 {
		t.Fatalf("ListInvites: want 1 invite, got %d", len(resp.Invites))
	}
	if resp.Invites[0].Token != "tok1" {
		t.Fatalf("invite token = %q, want tok1", resp.Invites[0].Token)
	}
}

func TestListInvites_MemberDenied(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "member-1": "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.ListInvites(userCtx("acc-1", "member-1"), &pb.ListInvitesRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member ListInvites = %v, want PermissionDenied", status.Code(err))
	}
}

// --- RevokeInvite ---

func TestRevokeInvite_OwnerOK(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner"},
		},
		invites: map[string]*store.Invite{
			"tok1": {Token: "tok1", AccountID: "acc-1", Email: "invite@x.com", Role: "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.RevokeInvite(userCtx("acc-1", "owner-1"), &pb.RevokeInviteRequest{AccountId: "acc-1", Token: "tok1"})
	if err != nil {
		t.Fatalf("RevokeInvite owner: %v", err)
	}
	if _, ok := fm.invites["tok1"]; ok {
		t.Fatal("invite still present after revoke")
	}
}

func TestRevokeInvite_MemberDenied(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "member-1": "member"},
		},
		invites: map[string]*store.Invite{
			"tok1": {Token: "tok1", AccountID: "acc-1", Email: "invite@x.com", Role: "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.RevokeInvite(userCtx("acc-1", "member-1"), &pb.RevokeInviteRequest{AccountId: "acc-1", Token: "tok1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member RevokeInvite = %v, want PermissionDenied", status.Code(err))
	}
}

func TestRevokeInvite_CrossAccountBlocked(t *testing.T) {
	// Owner of acc-1 must not revoke an invite belonging to acc-2.
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner"},
		},
		invites: map[string]*store.Invite{
			"tok-other": {Token: "tok-other", AccountID: "acc-2", Email: "other@x.com", Role: "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.RevokeInvite(userCtx("acc-1", "owner-1"), &pb.RevokeInviteRequest{AccountId: "acc-1", Token: "tok-other"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("cross-account revoke = %v, want NotFound", status.Code(err))
	}
	// Other account's invite untouched.
	if _, ok := fm.invites["tok-other"]; !ok {
		t.Fatal("cross-account invite was deleted")
	}
}

// --- ListMyAccounts ---

func TestListMyAccounts_WithUserID(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"user-1": "owner"},
			"acc-2": {"user-1": "member"},
		},
	}
	svc := membersRPCSvc(fm)

	resp, err := svc.ListMyAccounts(userCtx("acc-1", "user-1"), &pb.ListMyAccountsRequest{})
	if err != nil {
		t.Fatalf("ListMyAccounts with userID: %v", err)
	}
	if len(resp.Accounts) != 2 {
		t.Fatalf("ListMyAccounts: want 2 accounts, got %d", len(resp.Accounts))
	}
}

// fakeFrozenByAccount is an AdminOpsStore whose AccountFrozen answer varies
// per account_id (unlike fakeAdminOpsStore, which returns one bool for every
// account) — needed to exercise ListMyAccounts populating Frozen per-entry
// rather than a single shared value. errAccounts simulates a store-read
// failure for a given account, exercising the fail-open contract.
type fakeFrozenByAccount struct {
	frozen      map[string]bool
	errAccounts map[string]error
	calls       []string
}

func (f *fakeFrozenByAccount) AccountFrozen(_ context.Context, accountID string) (bool, string, error) {
	f.calls = append(f.calls, accountID)
	if err, ok := f.errAccounts[accountID]; ok {
		return false, "", err
	}
	return f.frozen[accountID], "", nil
}
func (f *fakeFrozenByAccount) SetAccountFrozen(_ context.Context, _, _ string, _ bool) error {
	return nil
}
func (f *fakeFrozenByAccount) InsertNotification(_ context.Context, _ store.Notification) error {
	return nil
}

// TestListMyAccounts_FrozenPerAccount verifies the owner-facing frozen flag
// (admin-ops, slice 3, Task 6) is populated per listed account: a frozen
// account carries frozen=true, an unfrozen one frozen=false.
func TestListMyAccounts_FrozenPerAccount(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-frozen":   {"user-1": "owner"},
			"acc-unfrozen": {"user-1": "member"},
		},
	}
	ao := &fakeFrozenByAccount{frozen: map[string]bool{"acc-frozen": true}}
	svc := &Service{members: fm, adminOps: ao}

	resp, err := svc.ListMyAccounts(userCtx("acc-frozen", "user-1"), &pb.ListMyAccountsRequest{})
	if err != nil {
		t.Fatalf("ListMyAccounts: %v", err)
	}
	if len(resp.Accounts) != 2 {
		t.Fatalf("ListMyAccounts: want 2 accounts, got %d", len(resp.Accounts))
	}
	for _, a := range resp.Accounts {
		want := a.AccountId == "acc-frozen"
		if a.Frozen != want {
			t.Errorf("account %q: Frozen = %v, want %v", a.AccountId, a.Frozen, want)
		}
	}
}

// TestListMyAccounts_NilAdminOps_FrozenFalse verifies a nil adminOps (freeze
// feature not wired, the pre-Task-6 default) never reports frozen — matches
// the fail-open convention used by frozenPrecheck/adminFrozenPrecheck.
func TestListMyAccounts_NilAdminOps_FrozenFalse(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"user-1": "owner"},
		},
	}
	svc := &Service{members: fm} // adminOps left nil

	resp, err := svc.ListMyAccounts(userCtx("acc-1", "user-1"), &pb.ListMyAccountsRequest{})
	if err != nil {
		t.Fatalf("ListMyAccounts: %v", err)
	}
	if len(resp.Accounts) != 1 || resp.Accounts[0].Frozen {
		t.Fatalf("ListMyAccounts nil adminOps: got %+v, want 1 account with Frozen=false", resp.Accounts)
	}
}

// TestListMyAccounts_FrozenStoreErrorFailsOpen verifies a store read error on
// AccountFrozen is treated as not-frozen (fail-open — a transient DB blip
// must never make an owner's dashboard falsely claim suspension).
func TestListMyAccounts_FrozenStoreErrorFailsOpen(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"user-1": "owner"},
		},
	}
	ao := &fakeFrozenByAccount{errAccounts: map[string]error{"acc-1": errors.New("db blip")}}
	svc := &Service{members: fm, adminOps: ao}

	resp, err := svc.ListMyAccounts(userCtx("acc-1", "user-1"), &pb.ListMyAccountsRequest{})
	if err != nil {
		t.Fatalf("ListMyAccounts: %v", err)
	}
	if len(resp.Accounts) != 1 || resp.Accounts[0].Frozen {
		t.Fatalf("ListMyAccounts store error: got %+v, want Frozen=false (fail-open)", resp.Accounts)
	}
}

// --- CreateInvite ---

func TestCreateInvite_OwnerOK(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner"},
		},
	}
	svc := membersRPCSvc(fm)

	resp, err := svc.CreateInvite(userCtx("acc-1", "owner-1"), &pb.CreateInviteRequest{AccountId: "acc-1", Email: "invited@x.com", Role: "member"})
	if err != nil {
		t.Fatalf("CreateInvite owner: %v", err)
	}
	if resp.Token == "" {
		t.Fatal("CreateInvite: expected non-empty token")
	}
	// Invite must be stored in fakeMembers.
	inv, err := fm.GetInvite(nil, resp.Token)
	if err != nil {
		t.Fatalf("GetInvite: %v", err)
	}
	if inv == nil {
		t.Fatal("invite not stored")
	}
	if inv.AccountID != "acc-1" {
		t.Fatalf("invite account = %q, want acc-1", inv.AccountID)
	}
}

func TestCreateInvite_MemberDenied(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner", "member-1": "member"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.CreateInvite(userCtx("acc-1", "member-1"), &pb.CreateInviteRequest{AccountId: "acc-1", Email: "x@x.com", Role: "member"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member CreateInvite = %v, want PermissionDenied", status.Code(err))
	}
}

func TestCreateInvite_InvalidEmail(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner"},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.CreateInvite(userCtx("acc-1", "owner-1"), &pb.CreateInviteRequest{AccountId: "acc-1", Email: "not-an-email", Role: "member"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid email CreateInvite = %v, want InvalidArgument", status.Code(err))
	}
}

func TestCreateInvite_MemberCapExceeded(t *testing.T) {
	// Seed 5 members so CountMembers returns 5 (>= maxMembersPerAccount).
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {
				"owner-1":  "owner",
				"member-1": "member",
				"member-2": "member",
				"member-3": "member",
				"member-4": "member",
			},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.CreateInvite(userCtx("acc-1", "owner-1"), &pb.CreateInviteRequest{AccountId: "acc-1", Email: "new@x.com", Role: "member"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("member cap CreateInvite = %v, want FailedPrecondition", status.Code(err))
	}
}

func TestCreateInvite_RoleDefaultsToMember(t *testing.T) {
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {"owner-1": "owner"},
		},
	}
	svc := membersRPCSvc(fm)

	// Empty role should default to "member".
	resp, err := svc.CreateInvite(userCtx("acc-1", "owner-1"), &pb.CreateInviteRequest{AccountId: "acc-1", Email: "invited@x.com", Role: ""})
	if err != nil {
		t.Fatalf("CreateInvite empty role: %v", err)
	}
	inv, _ := fm.GetInvite(nil, resp.Token)
	if inv == nil {
		t.Fatal("invite not stored")
	}
	if inv.Role != "member" {
		t.Fatalf("invite role = %q, want member (default)", inv.Role)
	}

	// Invalid role should also default to "member".
	resp2, err := svc.CreateInvite(userCtx("acc-1", "owner-1"), &pb.CreateInviteRequest{AccountId: "acc-1", Email: "invited2@x.com", Role: "superadmin"})
	if err != nil {
		t.Fatalf("CreateInvite invalid role: %v", err)
	}
	inv2, _ := fm.GetInvite(nil, resp2.Token)
	if inv2 == nil {
		t.Fatal("invite2 not stored")
	}
	if inv2.Role != "member" {
		t.Fatalf("invite role = %q, want member (default from invalid)", inv2.Role)
	}
}

func TestListMyAccounts_LegacyNoUserID(t *testing.T) {
	// Legacy path: no x-user-id → fall back to the x-account-id as a single owner account.
	svc := membersRPCSvc(&fakeMembers{})

	resp, err := svc.ListMyAccounts(ownerCtx("acc-legacy"), &pb.ListMyAccountsRequest{})
	if err != nil {
		t.Fatalf("ListMyAccounts legacy: %v", err)
	}
	if len(resp.Accounts) != 1 {
		t.Fatalf("legacy: want 1 account, got %d", len(resp.Accounts))
	}
	if resp.Accounts[0].AccountId != "acc-legacy" {
		t.Fatalf("legacy account id = %q, want acc-legacy", resp.Accounts[0].AccountId)
	}
	if resp.Accounts[0].Role != "owner" {
		t.Fatalf("legacy role = %q, want owner", resp.Accounts[0].Role)
	}
}

// TestListMyAccounts_LegacyFrozenFlows verifies the legacy (no x-user-id)
// path also reports Frozen for the asserted account, so panels still on that
// path see the suspended banner too.
func TestListMyAccounts_LegacyFrozenFlows(t *testing.T) {
	ao := &fakeFrozenByAccount{frozen: map[string]bool{"acc-legacy": true}}
	svc := &Service{members: &fakeMembers{}, adminOps: ao}

	resp, err := svc.ListMyAccounts(ownerCtx("acc-legacy"), &pb.ListMyAccountsRequest{})
	if err != nil {
		t.Fatalf("ListMyAccounts legacy frozen: %v", err)
	}
	if len(resp.Accounts) != 1 || !resp.Accounts[0].Frozen {
		t.Fatalf("legacy frozen: got %+v, want Frozen=true", resp.Accounts)
	}
}

// --- AcceptInvite ---

// freshInvite returns a fakeMembers pre-seeded with a user and a fresh invite.
func freshInviteSetup() (*fakeMembers, string) {
	token := "tok-accept"
	fm := &fakeMembers{
		roles: map[string]map[string]string{},
		users: map[string]store.User{
			"uid-1": {ID: "uid-1", Email: "u@x.com", EmailVerified: true},
		},
		invites: map[string]*store.Invite{
			token: {
				Token:     token,
				AccountID: "acc-1",
				Email:     "u@x.com",
				Role:      "member",
				CreatedAt: time.Now(),
			},
		},
	}
	return fm, token
}

func TestAcceptInvite_Happy(t *testing.T) {
	fm, token := freshInviteSetup()
	svc := membersRPCSvc(fm)

	resp, err := svc.AcceptInvite(userCtx("acc-1", "uid-1"), &pb.AcceptInviteRequest{Token: token})
	if err != nil {
		t.Fatalf("AcceptInvite happy: %v", err)
	}
	if resp.AccountId != "acc-1" {
		t.Fatalf("AccountId = %q, want acc-1", resp.AccountId)
	}
	if resp.Role != "member" {
		t.Fatalf("Role = %q, want member", resp.Role)
	}
	// AddMember should have been called — uid-1 must be in acc-1.
	if fm.roles["acc-1"]["uid-1"] != "member" {
		t.Fatalf("uid-1 not added to acc-1 as member after AcceptInvite")
	}
	// Invite must be marked accepted.
	inv, _ := fm.GetInvite(nil, token)
	if inv == nil || inv.AcceptedAt == nil {
		t.Fatal("invite not marked accepted after AcceptInvite")
	}
}

func TestAcceptInvite_NoUserID(t *testing.T) {
	// No x-user-id (ownerCtx only) → FailedPrecondition.
	fm, token := freshInviteSetup()
	svc := membersRPCSvc(fm)

	_, err := svc.AcceptInvite(ownerCtx("acc-1"), &pb.AcceptInviteRequest{Token: token})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("no userID AcceptInvite = %v, want FailedPrecondition", status.Code(err))
	}
}

func TestAcceptInvite_UnverifiedUser(t *testing.T) {
	token := "tok-unverified"
	fm := &fakeMembers{
		users: map[string]store.User{
			"uid-unverified": {ID: "uid-unverified", Email: "u@x.com", EmailVerified: false},
		},
		invites: map[string]*store.Invite{
			token: {Token: token, AccountID: "acc-1", Email: "u@x.com", Role: "member", CreatedAt: time.Now()},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.AcceptInvite(userCtx("acc-1", "uid-unverified"), &pb.AcceptInviteRequest{Token: token})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unverified AcceptInvite = %v, want FailedPrecondition", status.Code(err))
	}
}

func TestAcceptInvite_UnknownToken(t *testing.T) {
	fm := &fakeMembers{
		users: map[string]store.User{
			"uid-1": {ID: "uid-1", Email: "u@x.com", EmailVerified: true},
		},
		invites: map[string]*store.Invite{},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.AcceptInvite(userCtx("acc-1", "uid-1"), &pb.AcceptInviteRequest{Token: "no-such-token"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("unknown token AcceptInvite = %v, want NotFound", status.Code(err))
	}
}

func TestAcceptInvite_AlreadyAccepted(t *testing.T) {
	token := "tok-used"
	accepted := time.Now().Add(-1 * time.Hour)
	fm := &fakeMembers{
		users: map[string]store.User{
			"uid-1": {ID: "uid-1", Email: "u@x.com", EmailVerified: true},
		},
		invites: map[string]*store.Invite{
			token: {Token: token, AccountID: "acc-1", Email: "u@x.com", Role: "member", CreatedAt: time.Now().Add(-2 * time.Hour), AcceptedAt: &accepted},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.AcceptInvite(userCtx("acc-1", "uid-1"), &pb.AcceptInviteRequest{Token: token})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("already accepted AcceptInvite = %v, want FailedPrecondition", status.Code(err))
	}
}

func TestAcceptInvite_Expired(t *testing.T) {
	token := "tok-expired"
	fm := &fakeMembers{
		users: map[string]store.User{
			"uid-1": {ID: "uid-1", Email: "u@x.com", EmailVerified: true},
		},
		invites: map[string]*store.Invite{
			token: {Token: token, AccountID: "acc-1", Email: "u@x.com", Role: "member", CreatedAt: time.Now().Add(-8 * 24 * time.Hour)},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.AcceptInvite(userCtx("acc-1", "uid-1"), &pb.AcceptInviteRequest{Token: token})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("expired AcceptInvite = %v, want FailedPrecondition", status.Code(err))
	}
}

func TestAcceptInvite_EmailMismatch(t *testing.T) {
	token := "tok-mismatch"
	fm := &fakeMembers{
		users: map[string]store.User{
			"uid-other": {ID: "uid-other", Email: "other@x.com", EmailVerified: true},
		},
		invites: map[string]*store.Invite{
			token: {Token: token, AccountID: "acc-1", Email: "u@x.com", Role: "member", CreatedAt: time.Now()},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.AcceptInvite(userCtx("acc-1", "uid-other"), &pb.AcceptInviteRequest{Token: token})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("email mismatch AcceptInvite = %v, want PermissionDenied", status.Code(err))
	}
}

func TestAcceptInvite_MemberCapBlocked(t *testing.T) {
	// 5 existing members → cap already reached; AcceptInvite must be FailedPrecondition
	// and AddMember must NOT be called.
	token := "tok-cap"
	fm := &fakeMembers{
		roles: map[string]map[string]string{
			"acc-1": {
				"owner-1":  "owner",
				"member-1": "member",
				"member-2": "member",
				"member-3": "member",
				"member-4": "member",
			},
		},
		users: map[string]store.User{
			"uid-new": {ID: "uid-new", Email: "new@x.com", EmailVerified: true},
		},
		invites: map[string]*store.Invite{
			token: {Token: token, AccountID: "acc-1", Email: "new@x.com", Role: "member", CreatedAt: time.Now()},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.AcceptInvite(userCtx("acc-1", "uid-new"), &pb.AcceptInviteRequest{Token: token})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("cap-blocked AcceptInvite = %v, want FailedPrecondition", status.Code(err))
	}
	// AddMember must NOT have been called: uid-new must not be in acc-1.
	if _, ok := fm.roles["acc-1"]["uid-new"]; ok {
		t.Fatal("uid-new was added despite member cap being reached")
	}
}

func TestAcceptInvite_UnknownUser(t *testing.T) {
	// userID is present in the context but not in fakeMembers.users → GetUserByID
	// returns zero User → FailedPrecondition (not Internal).
	token := "tok-ghost"
	fm := &fakeMembers{
		users: map[string]store.User{
			// "ghost-uid" intentionally absent so GetUserByID returns store.User{}
		},
		invites: map[string]*store.Invite{
			token: {Token: token, AccountID: "acc-1", Email: "ghost@x.com", Role: "member", CreatedAt: time.Now()},
		},
	}
	svc := membersRPCSvc(fm)

	_, err := svc.AcceptInvite(userCtx("acc-1", "ghost-uid"), &pb.AcceptInviteRequest{Token: token})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unknown user AcceptInvite = %v, want FailedPrecondition", status.Code(err))
	}
}

// --- Final fix wave, I1: a failed scope clear is an RPC failure ---

// Both clears run AFTER the membership write they accompany, so swallowing
// their error (the previous behaviour: log and return OK) leaves ACL rows
// behind that no panel screen shows and that a later demotion to "limited"
// silently restores. The owner must be told the operation did not land.

func TestRemoveMember_ScopeClearFailureFailsRPC(t *testing.T) {
	fm := &fakeMembers{
		roles:         map[string]map[string]string{"acc-1": {"owner-1": "owner", "lim-1": "limited"}},
		clearScopeErr: errors.New("boom"),
	}
	svc := membersRPCSvc(fm)
	_, err := svc.RemoveMember(ownerCtx("acc-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "lim-1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("RemoveMember with a failing scope clear = %v; want Internal", status.Code(err))
	}
}

func TestSetMemberRole_ScopeClearFailureFailsRPC(t *testing.T) {
	fm := &fakeMembers{
		roles:         map[string]map[string]string{"acc-1": {"owner-1": "owner", "lim-1": "limited"}},
		clearScopeErr: errors.New("boom"),
	}
	svc := membersRPCSvc(fm)
	_, err := svc.SetMemberRole(ownerCtx("acc-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "lim-1", Role: "member"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("SetMemberRole with a failing scope clear = %v; want Internal", status.Code(err))
	}
	// Promoting to "limited" does not clear, so the failing clear must not be
	// reached at all — the gate above must not have widened into a new refusal.
	if _, err := svc.SetMemberRole(ownerCtx("acc-1"), &pb.SetMemberRoleRequest{AccountId: "acc-1", UserId: "lim-1", Role: "limited"}); err != nil {
		t.Fatalf("SetMemberRole to limited must not touch the clear path: %v", err)
	}
}
