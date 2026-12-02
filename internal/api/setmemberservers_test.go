package api

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func setScopeSvc(t *testing.T) *Service {
	t.Helper()
	fc := &fakeCache{m: map[string]store.Server{
		"srv-a":     {ID: "srv-a", AccountID: "acc-1"},
		"srv-b":     {ID: "srv-b", AccountID: "acc-1"},
		"srv-other": {ID: "srv-other", AccountID: "acc-2"},
	}}
	fm := &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"owner-1": "owner", "lim-1": "limited", "member-1": "member"},
	}}
	return NewService(fc, &fakeCtl{}, &fakeBilling{walletPos: true}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, &fakeAdmin{}, fm,
		0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
}

func TestSetMemberServersIsOwnerOnly(t *testing.T) {
	svc := setScopeSvc(t)
	_, err := svc.SetMemberServers(userCtx("acc-1", "member-1"), &pb.SetMemberServersRequest{
		AccountId: "acc-1", UserId: "lim-1", ServerIds: []string{"srv-a"},
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("member granting scope: %v, want PermissionDenied", status.Code(err))
	}
}

// The cross-table invariant: a scope row may only name a server of THIS account.
func TestSetMemberServersRefusesForeignServer(t *testing.T) {
	svc := setScopeSvc(t)
	_, err := svc.SetMemberServers(ownerCtx("acc-1"), &pb.SetMemberServersRequest{
		AccountId: "acc-1", UserId: "lim-1", ServerIds: []string{"srv-other"},
	})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("foreign server: %v, want NotFound", status.Code(err))
	}
	// ...and nothing was written: a rejected call must not half-apply.
	ids, _ := svc.members.ListServerIDsForMember(ownerCtx("acc-1"), "acc-1", "lim-1")
	if len(ids) != 0 {
		t.Fatalf("scope written despite refusal: %v", ids)
	}
}

func TestSetMemberServersRefusesNonMemberTarget(t *testing.T) {
	svc := setScopeSvc(t)
	_, err := svc.SetMemberServers(ownerCtx("acc-1"), &pb.SetMemberServersRequest{
		AccountId: "acc-1", UserId: "stranger", ServerIds: []string{"srv-a"},
	})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("stranger target: %v, want NotFound", status.Code(err))
	}
}

// The third of the three target-role outcomes the brief names explicitly: a
// target who IS a member but whose role is not "limited" gets
// FailedPrecondition, never a silently-stored-but-unenforced scope — an owner
// reading a stored ACL as active would be misled. Covers both non-limited
// roles seeded in setScopeSvc.
func TestSetMemberServersRefusesNonLimitedTarget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
	}{
		{"member", "member-1"},
		{"owner", "owner-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := setScopeSvc(t)
			_, err := svc.SetMemberServers(ownerCtx("acc-1"), &pb.SetMemberServersRequest{
				AccountId: "acc-1", UserId: tc.target, ServerIds: []string{"srv-a"},
			})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("%s target: %v, want FailedPrecondition", tc.name, status.Code(err))
			}
			// ...and nothing was written: a rejected call must not half-apply.
			ids, _ := svc.members.ListServerIDsForMember(ownerCtx("acc-1"), "acc-1", tc.target)
			if len(ids) != 0 {
				t.Fatalf("scope written despite refusal: %v", ids)
			}
		})
	}
}

func TestSetMemberServersReplacesTheWholeSet(t *testing.T) {
	svc := setScopeSvc(t)
	if _, err := svc.SetMemberServers(ownerCtx("acc-1"), &pb.SetMemberServersRequest{
		AccountId: "acc-1", UserId: "lim-1", ServerIds: []string{"srv-a", "srv-b"},
	}); err != nil {
		t.Fatalf("grant both: %v", err)
	}
	if _, err := svc.SetMemberServers(ownerCtx("acc-1"), &pb.SetMemberServersRequest{
		AccountId: "acc-1", UserId: "lim-1", ServerIds: []string{"srv-b"},
	}); err != nil {
		t.Fatalf("narrow to one: %v", err)
	}
	ids, _ := svc.members.ListServerIDsForMember(ownerCtx("acc-1"), "acc-1", "lim-1")
	if len(ids) != 1 || ids[0] != "srv-b" {
		t.Fatalf("scope = %v; want [srv-b] — this is a replacement, not a merge", ids)
	}
	// Empty set is a valid state: access to nothing, not an error.
	if _, err := svc.SetMemberServers(ownerCtx("acc-1"), &pb.SetMemberServersRequest{
		AccountId: "acc-1", UserId: "lim-1", ServerIds: nil,
	}); err != nil {
		t.Fatalf("empty set: %v", err)
	}
	if ids, _ := svc.members.ListServerIDsForMember(ownerCtx("acc-1"), "acc-1", "lim-1"); len(ids) != 0 {
		t.Fatalf("scope after empty set = %v; want none", ids)
	}
}

// ListMembers is the owner's matrix: it must carry each member's scope.
func TestListMembersCarriesServerIDs(t *testing.T) {
	svc := setScopeSvc(t)
	if _, err := svc.SetMemberServers(ownerCtx("acc-1"), &pb.SetMemberServersRequest{
		AccountId: "acc-1", UserId: "lim-1", ServerIds: []string{"srv-a"},
	}); err != nil {
		t.Fatalf("grant: %v", err)
	}
	resp, err := svc.ListMembers(ownerCtx("acc-1"), &pb.ListMembersRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("ListMembers: %v", err)
	}
	for _, m := range resp.Members {
		switch m.UserId {
		case "lim-1":
			if len(m.ServerIds) != 1 || m.ServerIds[0] != "srv-a" {
				t.Fatalf("limited member scope = %v; want [srv-a]", m.ServerIds)
			}
		default:
			if len(m.ServerIds) != 0 {
				t.Fatalf("%s (%s) must carry no scope, got %v", m.UserId, m.Role, m.ServerIds)
			}
		}
	}
}

// Losing the role must lose the scope rows — otherwise a re-promotion to
// limited silently restores an access set the owner never re-granted.
func TestRoleChangeAndRemovalClearScope(t *testing.T) {
	svc := setScopeSvc(t)
	grant := func(u string) {
		if _, err := svc.SetMemberServers(ownerCtx("acc-1"), &pb.SetMemberServersRequest{
			AccountId: "acc-1", UserId: u, ServerIds: []string{"srv-a"},
		}); err != nil {
			t.Fatalf("grant %s: %v", u, err)
		}
	}
	grant("lim-1")
	if _, err := svc.SetMemberRole(ownerCtx("acc-1"), &pb.SetMemberRoleRequest{
		AccountId: "acc-1", UserId: "lim-1", Role: "member",
	}); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if ids, _ := svc.members.ListServerIDsForMember(ownerCtx("acc-1"), "acc-1", "lim-1"); len(ids) != 0 {
		t.Fatalf("scope survived a role change: %v", ids)
	}

	svc.members.(*fakeMembers).roles["acc-1"]["lim-1"] = "limited"
	grant("lim-1")
	if _, err := svc.RemoveMember(ownerCtx("acc-1"), &pb.RemoveMemberRequest{AccountId: "acc-1", UserId: "lim-1"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if ids, _ := svc.members.ListServerIDsForMember(ownerCtx("acc-1"), "acc-1", "lim-1"); len(ids) != 0 {
		t.Fatalf("scope survived removal: %v", ids)
	}
}
