package api

import (
	"context"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/servermove"
)

// Fix round 1, item 2 (ADR-0083, spec §8): the owner rename button lives
// behind serverRenameOwnerEnabled, but GetServer had no field saying so — the
// panel would show the rename control to every owner and only find out it is
// off from "Renaming servers isn't available yet." after pressing it.
//
// canOwnerRename is the SAME gate RenameServer's own admin/flag/membership
// checks amount to (isPlatformAdmin || (renameOwnerEnabled &&
// requireMemberOf(owner) ok)), factored into one helper both call, so
// RenameServer's enforcement and GetServer's rename_available preview can
// never disagree.
func TestCanOwnerRename(t *testing.T) {
	s, _, _ := renameService(t, nil) // owner flag starts ON
	fm := s.members.(*fakeMembers)
	fm.roles = map[string]map[string]string{
		"acc-1": {"owner-1": "owner", "member-1": "member", "lim-1": "limited"},
	}
	fm.userSecurityData["staff-1"] = fakeUserSecurity{role: "staff"}

	cases := []struct {
		name   string
		ctx    context.Context
		flagOn bool
		want   bool
	}{
		{"admin, flag on", userCtx("acc-1", adminUserOf(adminAcct)), true, true},
		{"admin, flag off", userCtx("acc-1", adminUserOf(adminAcct)), false, true},
		{"owner, flag off", userCtx("acc-1", "owner-1"), false, false},
		{"owner, flag on", userCtx("acc-1", "owner-1"), true, true},
		{"member, flag on", userCtx("acc-1", "member-1"), true, false},
		{"limited, flag on", userCtx("acc-1", "lim-1"), true, false},
		{"staff, flag on", userCtx("acc-1", "staff-1"), true, false},
	}
	for _, c := range cases {
		s.SetServerRenameOwnerEnabled(c.flagOn)
		if got := s.canOwnerRename(c.ctx, "acc-1"); got != c.want {
			t.Errorf("%s: canOwnerRename = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestGetServerRenameAvailable proves rename_available is actually wired
// into GetServer (same slot as previous_names), not just the standalone
// helper: an owner sees it flip with the flag, a non-owner member never
// sees it true regardless of the flag, and a scoped limited member — who
// CAN see the server at all, unlike the other roles above — still never
// gets rename_available=true.
func TestGetServerRenameAvailable(t *testing.T) {
	s, _, _ := renameService(t, nil) // owner flag starts ON
	fm := s.members.(*fakeMembers)
	fm.roles = map[string]map[string]string{
		"acc-1": {"owner-1": "owner", "member-1": "member", "lim-1": "limited"},
	}
	fm.grantServer("acc-1", "lim-1", "maple")

	got, err := s.GetServer(userCtx("acc-1", "owner-1"), &pb.GetServerRequest{Id: "maple"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.RenameAvailable {
		t.Error("owner + flag on: RenameAvailable = false, want true")
	}

	s.SetServerRenameOwnerEnabled(false)
	got, err = s.GetServer(userCtx("acc-1", "owner-1"), &pb.GetServerRequest{Id: "maple"})
	if err != nil {
		t.Fatal(err)
	}
	if got.RenameAvailable {
		t.Error("owner + flag off: RenameAvailable = true, want false")
	}
	s.SetServerRenameOwnerEnabled(true)

	got, err = s.GetServer(userCtx("acc-1", "member-1"), &pb.GetServerRequest{Id: "maple"})
	if err != nil {
		t.Fatal(err)
	}
	if got.RenameAvailable {
		t.Error("member: RenameAvailable = true, want false")
	}

	got, err = s.GetServer(userCtx("acc-1", "lim-1"), &pb.GetServerRequest{Id: "maple"})
	if err != nil {
		t.Fatal(err)
	}
	if got.RenameAvailable {
		t.Error("scoped limited member: RenameAvailable = true, want false")
	}
}

// hookedLatch wraps a real *servermove.Inflight and runs onHookBegin right
// BEFORE Begin(hookID) is called — the fix round 1 item 3 opening edge: the
// window between the FIRST successful Begin and the SECOND one, where a
// concurrent GetServer must already see Renaming=true/Moving=false for the
// id whose Begin already landed, not just once both ids are latched.
type hookedLatch struct {
	*servermove.Inflight
	hookID      string
	onHookBegin func()
}

func (h *hookedLatch) Begin(id string) bool {
	if id == h.hookID && h.onHookBegin != nil {
		h.onHookBegin()
	}
	return h.Inflight.Begin(id)
}

// TestRenamingMarkedAfterFirstBeginBeforeSecond is the opening-edge fix:
// before fix round 1, RenameServer only called markRenaming after BOTH
// Begin calls succeeded, so between the first (old id) and the second (new
// id) a concurrent GetServer(old id) read Moving=true (the shared latch was
// already taken) and Renaming=false (not marked yet) — exactly the bug M5
// exists to prevent, just narrowed to a smaller window.
func TestRenamingMarkedAfterFirstBeginBeforeSecond(t *testing.T) {
	s, _, _ := renameService(t, nil)
	latch := &hookedLatch{Inflight: servermove.NewInflight(), hookID: "quince"}
	var checked, sawRenamingNotMoving bool
	latch.onHookBegin = func() {
		checked = true
		got, err := s.GetServer(ownerCtx("acc-1"), &pb.GetServerRequest{Id: "maple"})
		if err != nil {
			t.Fatalf("GetServer mid-latch: %v", err)
		}
		sawRenamingNotMoving = got.Renaming && !got.Moving
	}
	s.SetRenameLatch(latch)
	s.SetMoveWatcher(latch)

	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	if !checked {
		t.Fatal("test setup: the hook on Begin(quince) never ran")
	}
	if !sawRenamingNotMoving {
		t.Fatal("between the first and second Begin: GetServer(maple) did not read Renaming=true/Moving=false")
	}
}

// TestPickUpLeftoverIntentsMarksRenamingAfterFirstBegin mirrors the above for
// the settler's leftover-intent path (fix round 1 item 3's second half).
func TestPickUpLeftoverIntentsMarksRenamingAfterFirstBegin(t *testing.T) {
	s, _, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	names.putIntent("maple", "quince", "eu-5", "acc-1")

	latch := &hookedLatch{Inflight: servermove.NewInflight(), hookID: "quince"}
	var checked, sawRenamingNotMoving bool
	latch.onHookBegin = func() {
		checked = true
		got, err := s.GetServer(ownerCtx("acc-1"), &pb.GetServerRequest{Id: "maple"})
		if err != nil {
			t.Fatalf("GetServer mid-latch: %v", err)
		}
		sawRenamingNotMoving = got.Renaming && !got.Moving
	}
	s.SetRenameLatch(latch)
	s.SetMoveWatcher(latch)

	s.pickUpLeftoverIntents(context.Background())

	if !checked {
		t.Fatal("test setup: the hook on Begin(quince) never ran")
	}
	if !sawRenamingNotMoving {
		t.Fatal("pickUpLeftoverIntents: between the first and second Begin, GetServer(maple) did not read Renaming=true/Moving=false")
	}
}
