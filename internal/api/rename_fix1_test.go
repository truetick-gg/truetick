package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/cluster"
	"mchost/internal/store"
)

// Task 16 fix round 1: the tests for the review's I5 and M1–M6.

// heldWithUnknownCommit leaves maple -> quince held with the node at the
// new name: the node step succeeded, the commit errored, and its outcome
// could not be read back (3 failed re-reads). Nothing landed in the DB.
func heldWithUnknownCommit(t *testing.T) (*Service, *fakeRouter, *fakeNames, *fakeCache) {
	t.Helper()
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	fc := s.cache.(*fakeCache)
	fc.renameErr = errors.New("commit: connection reset by peer")
	armed := false
	router.onRename = func() {
		if !armed {
			armed = true
			names.failLookups(3)
		}
	}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); status.Code(err) != codes.Internal {
		t.Fatalf("setup: want the held Internal, got %v", err)
	}
	assertHeld(t, s)
	router.onRename = nil
	return s, router, names, fc
}

// I5 (surviving mutant MA): on a RESUME the node may already sit at the new
// name from the first attempt, so a forward that refuses "untouched" proves
// nothing about where the files are. If its reverse fails too, the pair stays
// held — the first-attempt shortcut of nodeRefusedUntouched must not apply.
func TestRenameServerResumeUntouchedRefusalWithFailedReverseStaysHeld(t *testing.T) {
	s, router, _, _ := heldWithUnknownCommit(t)
	// Call 1 was the first attempt's forward; the resume's forward refuses
	// untouched, and its reverse cannot reach the node.
	router.renameErrs = []error{nil, cluster.ErrRenameUnsupported, errors.New("agent unreachable")}
	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want the held Internal", err)
	}
	if len(router.renames) != 3 || router.renames[2] != reverseCall {
		t.Fatalf("node renames = %v, want forward, forward, reverse", router.renames)
	}
	assertHeld(t, s)
}

// I5 (surviving mutant MB): on a RESUME, ErrNameTaken from the commit may be
// this very pair's earlier commit landing in between — the first-attempt
// shortcut ("ErrNameTaken = known not committed") must not apply. The re-read
// finds it committed: adopt, no reverse, released.
func TestRenameServerResumeNameTakenThatIsItsOwnCommitIsAdopted(t *testing.T) {
	s, router, names, fc := heldWithUnknownCommit(t)
	fc.renameErr = store.ErrNameTaken
	fc.renameLands = true // the pair's commit is in the database when the call answers
	fc.onCtx = func(op, _ string, _ context.Context) {
		if op == "rename" {
			names.setName("quince", "quince", "primary")
			names.setName("maple", "quince", "hold")
		}
	}
	got, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if got.Id != "quince" {
		t.Fatalf("response id = %s", got.Id)
	}
	if len(fc.adopted) != 1 || fc.adopted[0] != "maple->quince" {
		t.Fatalf("AdoptRename calls = %v", fc.adopted)
	}
	if len(router.renames) != 2 {
		t.Fatalf("node renames = %v — a landed commit must not be reversed", router.renames)
	}
	assertReleased(t, s)
}

// M1: staff is read-only (ADR-0078) and gets none of the admin's bypasses. A
// staff user who is a plain member is refused like any member; a staff user
// who owns the account is held to the owner's cooldown.
func TestRenameServerStaffGetsNoAdminBypass(t *testing.T) {
	recent := time.Now().Add(-time.Hour)
	t.Run("a staff user who is a plain member", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		fm := s.members.(*fakeMembers)
		fm.userSecurityData["u-staff"] = fakeUserSecurity{role: "staff"}
		fm.roles = map[string]map[string]string{"acc-1": {"u-staff": "member"}}
		_, err := s.RenameServer(userCtx("acc-1", "u-staff"), renameReq("maple", "quince"))
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("err = %v, want PermissionDenied", err)
		}
		if len(router.renames) != 0 {
			t.Fatal("reached the node")
		}
	})
	t.Run("a staff user who owns the account, inside the cooldown", func(t *testing.T) {
		s, router, _ := renameService(t, func(srv *store.Server) { srv.RenamedAt = &recent })
		fm := s.members.(*fakeMembers)
		fm.userSecurityData["u-staff"] = fakeUserSecurity{role: "staff"}
		fm.roles = map[string]map[string]string{"acc-1": {"u-staff": "owner"}}
		_, err := s.RenameServer(userCtx("acc-1", "u-staff"), renameReq("maple", "quince"))
		if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "rename this server again on") {
			t.Fatalf("err = %v, want the cooldown refusal", err)
		}
		if len(router.renames) != 0 {
			t.Fatal("reached the node")
		}
	})
}

// M2: while a rename is held, "a rename was not carried out — the server kept
// its name and nothing was changed" is not a claim anyone can make, so the
// refusals a held server gets (another name, a concurrent retry) write no
// server.rename_refused row.
func TestRenameServerRefusalsWhileHeldWriteNoRefusedRow(t *testing.T) {
	s, router, _, fc := heldWithUnknownCommit(t)
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "waffle")); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("different name: err = %v", err)
	}
	var nested error
	router.onRename = func() {
		router.onRename = nil
		_, nested = s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	}
	fc.renameErr = nil
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if status.Code(nested) != codes.FailedPrecondition {
		t.Fatalf("concurrent retry: err = %v", nested)
	}
	if renameAudited(s, "maple", auditActionRenameRefused) || renameAudited(s, "quince", auditActionRenameRefused) {
		t.Fatal("a refusal while held wrote server.rename_refused")
	}
}

// M3: finishing a held rename is recovery, not a new rename — the owner flag
// gate does not apply to it, any more than the cooldown does.
func TestRenameServerResumeSkipsTheOwnerFlag(t *testing.T) {
	s, _, _, fc := heldWithUnknownCommit(t)
	s.SetServerRenameOwnerEnabled(false)
	fc.renameErr = nil
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("resume with the owner flag off: %v", err)
	}
	assertReleased(t, s)
}

// M4: the namespace pre-check fails CLOSED — an unreadable name store refuses
// before anything is touched instead of pressing on.
func TestRenameServerNamePrecheckFailsClosed(t *testing.T) {
	s, router, _ := renameService(t, nil)
	s.names.(*fakeNames).failLookups(1)
	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if status.Code(err) != codes.Unavailable || status.Convert(err).Message() != "Couldn't check the name right now. Try again." {
		t.Fatalf("err = %v, want Unavailable \"Couldn't check the name right now. Try again.\"", err)
	}
	if len(router.renames) != 0 {
		t.Fatalf("node renames = %v", router.renames)
	}
	assertRenameUntouched(t, s)
	assertReleased(t, s)
}

// M5: a held rename that turns out committed gets its server.rename row at
// adoption time, under the NEW id — the only id the server's audit feed is
// read by from then on.
func TestRenameServerAdoptionWritesTheRenameRowUnderTheNewID(t *testing.T) {
	s, _, names, fc := heldWithUnknownCommit(t)
	// The first attempt's commit did land after all.
	fc.landRenameInStore("maple", "quince", nil)
	names.setName("quince", "quince", "primary")
	names.setName("maple", "quince", "hold")
	if renameAudited(s, "quince", auditActionRename) {
		t.Fatal("setup: a server.rename row already exists")
	}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if !renameAudited(s, "quince", auditActionRename) {
		t.Fatal("adoption wrote no server.rename row under the new id")
	}
	if renameAudited(s, "maple", auditActionRename) {
		t.Fatal("the server.rename row went under the old id")
	}
}

// M6: a panic inside the locked body must not leave the pair released (the
// node may be half-way) nor its record claimed forever: it ends held, and a
// retry of the pair can still claim and finish it.
func TestRenameServerPanicMidRenameLeavesTheRenameHeldAndRetryable(t *testing.T) {
	for _, resume := range []bool{false, true} {
		t.Run(fmt.Sprintf("resume=%v", resume), func(t *testing.T) {
			var s *Service
			var router *fakeRouter
			if resume {
				s, router, _, _ = heldWithUnknownCommit(t)
				s.cache.(*fakeCache).renameErr = nil
			} else {
				s, router, _ = renameService(t, nil)
			}
			router.onRename = func() { panic("boom in the node step") }
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("the panic did not propagate")
					}
				}()
				_, _ = s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
			}()
			assertHeld(t, s)

			router.onRename = nil
			if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
				t.Fatalf("retry after the panic: %v", err)
			}
			assertReleased(t, s)
		})
	}
}
