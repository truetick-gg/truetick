package api

import (
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// Task 17, M5: a rename must not show as a move. RenameLatch is the SAME
// shared Inflight a move uses, so without s.renaming, a held or in-flight
// rename renders in the panel exactly like a move — "Moving your server to
// another machine…" — which is not what is happening.

// TestRenamingTrueWhileFreshRenameInFlight covers the FIRST source
// renaming() must consult: an attempt that is simply running right now, not
// yet stuck. router.onRename runs synchronously inside the node step, while
// both ids are latched but BEFORE either could have landed in renameStuck.
func TestRenamingTrueWhileFreshRenameInFlight(t *testing.T) {
	s, router, _ := renameService(t, nil)
	sawInFlight := false
	router.onRename = func() {
		sawInFlight = s.renaming("maple") && s.renaming("quince")
	}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	if !sawInFlight {
		t.Fatal("renaming(maple)/renaming(quince) were not both true during the node step")
	}
	if s.renaming("maple") || s.renaming("quince") {
		t.Fatal("renaming stayed true after a definitive (done) outcome")
	}
}

// TestRenamingTrueForHeldRename covers the SECOND source: a rename that
// stopped half-way lands in renameStuck (ruling R4), and stays latched under
// BOTH ids until a retry or the settler resolves it — renaming() must answer
// true for either id, not just the old one.
func TestRenamingTrueForHeldRename(t *testing.T) {
	s, router, _ := renameService(t, nil)
	router.renameErrs = []error{errors.New("agent unreachable"), errors.New("agent unreachable")}
	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if status.Code(err) != codes.Internal {
		t.Fatalf("RenameServer: %v, want Internal (held)", err)
	}
	assertHeld(t, s)
	if !s.renaming("maple") {
		t.Error("renaming(maple) = false, want true for a held rename")
	}
	if !s.renaming("quince") {
		t.Error("renaming(quince) = false, want true for a held rename (both ids stay latched)")
	}
	if s.renaming("someone-else") {
		t.Error("renaming(someone-else) = true, want false — an unrelated id must not be swept in")
	}
}

// TestRenamingTrueForUnrecordedIntent covers the THIRD source: an intent
// restored at boot whose row could not be read yet lands in renameUnrecorded,
// not renameStuck (Task 16b's restoreHeldRename) — both ids stay latched and
// renaming() must still answer true from this map alone.
func TestRenamingTrueForUnrecordedIntent(t *testing.T) {
	s, _, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	names.putIntent("maple", "quince", "eu-5", "acc-1")
	names.failFinds(1) // heldRenameRow's FindServer(oldID) fails -> recordHeldRename errors -> renameUnrecorded, not renameStuck
	s.RestoreHeldRenames([]store.RenameIntent{{OldID: "maple", NewID: "quince", NodeID: "eu-5", AccountID: "acc-1"}})
	if _, stuck := s.renameStuckTarget("maple"); stuck {
		t.Fatal("test setup: landed in renameStuck, not renameUnrecorded — failFinds(1) did not fire where expected")
	}
	if !s.renaming("maple") {
		t.Error("renaming(maple) = false, want true for an unrecorded restored intent")
	}
	if !s.renaming("quince") {
		t.Error("renaming(quince) = false, want true for an unrecorded restored intent")
	}
}

// TestGetServerRenamingSuppressesMoving is the binding fix itself: RenameLatch
// is the SAME *servermove.Inflight moves use (main.go), so a held rename
// leaves s.moves.Moving(id) true too — GetServer must show Renaming, not
// Moving, for that id, or the panel tells the owner their server is being
// moved to another machine when it is actually a rename stuck in place.
func TestGetServerRenamingSuppressesMoving(t *testing.T) {
	s, router, _ := renameService(t, nil)
	s.SetMoveWatcher(fakeMoveWatcher{"maple": true, "quince": true})
	router.renameErrs = []error{errors.New("agent unreachable"), errors.New("agent unreachable")}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); status.Code(err) != codes.Internal {
		t.Fatalf("RenameServer: %v, want Internal (held)", err)
	}
	assertHeld(t, s)

	got, err := s.GetServer(ownerCtx("acc-1"), &pb.GetServerRequest{Id: "maple"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Renaming {
		t.Error("Renaming = false, want true for a held rename")
	}
	if got.Moving {
		t.Error("Moving = true, want false while a rename holds this id — the panel must never show both")
	}
}

// TestGetServerMovingStaysTrueForAPlainMove is the negative case: a real move
// with no rename involved must keep showing Moving — s.renaming must not
// swallow an unrelated id.
func TestGetServerMovingStaysTrueForAPlainMove(t *testing.T) {
	s := newTestService(t)
	s.SetMoveWatcher(fakeMoveWatcher{"s1": true})
	got, err := s.GetServer(ownerCtx("acc-1"), &pb.GetServerRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Moving {
		t.Error("Moving = false, want true for a plain move with no rename in play")
	}
	if got.Renaming {
		t.Error("Renaming = true, want false — no rename is latching this id")
	}
}
