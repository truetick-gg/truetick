package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/clouddns"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// Task 16b: a held rename survives a control-plane restart and settles
// itself. The intent is the durable half of the held record; the settler is
// what ends a held rename without the owner doing anything.

func auditRows(s *Service, serverID, action string) []store.AuditEntry {
	fa := s.auditStore.(*fakeAuditStore)
	fa.mu.Lock()
	defer fa.mu.Unlock()
	var out []store.AuditEntry
	for _, e := range fa.inserted {
		if e.ServerID == serverID && e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// landCommit makes the database say the rename maple -> quince
// committed while this process's cache index still says maple (a commit
// that landed behind an erroring call).
func landCommit(s *Service) {
	s.cache.(*fakeCache).landRenameInStore("maple", "quince", func(v *store.Server) {
		v.HostnameAliases = append(v.HostnameAliases, "maple.truetick.gg")
	})
	names := s.names.(*fakeNames)
	names.setName("quince", "quince", "primary")
	names.setName("maple", "quince", "hold")
}

// restartedAfterCommit is landCommit seen by a NEW process: its cache was
// loaded from the database, so the index is already at quince.
func restartedAfterCommit(s *Service) {
	landCommit(s)
	fc := s.cache.(*fakeCache)
	fc.mu.Lock()
	delete(fc.indexLag, "quince")
	fc.mu.Unlock()
}

// --- the intent on the request path -----------------------------------------

func TestRenameServerRecordsTheIntentBeforeTheNodeStep(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	var atNodeStep bool
	router.onRename = func() { atNodeStep = names.hasIntent("maple", "quince") }
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	if !atNodeStep {
		t.Fatal("the node step ran before the intent was recorded — a restart right then would forget the rename")
	}
	if names.hasIntent("maple", "quince") {
		t.Fatal("a finished rename left its intent behind")
	}
	assertReleased(t, s)
}

// Nothing is touched before the intent: a store that cannot record it refuses
// the rename and releases both latches.
func TestRenameServerRefusesWhenTheIntentCannotBeRecorded(t *testing.T) {
	for _, err := range []error{errors.New("connection refused"), store.ErrRenameIntentConflict} {
		t.Run(err.Error(), func(t *testing.T) {
			s, router, _ := renameService(t, nil)
			s.names.(*fakeNames).insertIntentErr = err
			_, got := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
			if status.Code(got) != codes.Unavailable || !strings.Contains(status.Convert(got).Message(), "Nothing was changed") {
				t.Fatalf("err = %v, want Unavailable '... Nothing was changed ...'", got)
			}
			if len(router.renames) != 0 {
				t.Fatalf("node renames = %v — nothing may be touched without an intent", router.renames)
			}
			assertRenameUntouched(t, s)
			assertReleased(t, s)
			if !renameAudited(s, "maple", auditActionRenameRefused) {
				t.Fatal("no server.rename_refused audit row")
			}
		})
	}
}

// A held outcome keeps the intent; a definitive one deletes it.
func TestRenameServerIntentFollowsTheOutcome(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		router.renameErrs = []error{errors.New("agent unreachable"), errors.New("agent unreachable")}
		_, _ = s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
		assertHeld(t, s)
		if !s.names.(*fakeNames).hasIntent("maple", "quince") {
			t.Fatal("a held rename dropped its intent — a restart would release it")
		}
	})
	t.Run("refused on the node", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		router.renameErr = lifecycle.ErrRenameRunning
		_, _ = s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
		assertReleased(t, s)
		if s.names.(*fakeNames).hasIntent("maple", "quince") {
			t.Fatal("a refused rename left its intent behind")
		}
	})
	t.Run("commit failed, node reversed", func(t *testing.T) {
		s, _, _ := renameService(t, nil)
		s.cache.(*fakeCache).renameErr = errors.New("db down")
		_, _ = s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
		assertReleased(t, s)
		if s.names.(*fakeNames).hasIntent("maple", "quince") {
			t.Fatal("a rolled-back rename left its intent behind")
		}
	})
}

// --- the settler ---------------------------------------------------------------

func TestSettleHeldRenamesAdoptsALandedCommit(t *testing.T) {
	s, router, names, fc := heldWithUnknownCommit(t)
	dns := s.dns.(*clouddns.Fake)
	landCommit(s) // the first attempt's commit did land after all
	s.SettleHeldRenames(context.Background())

	if len(fc.adopted) != 1 || fc.adopted[0] != "maple->quince" {
		t.Fatalf("AdoptRename calls = %v", fc.adopted)
	}
	if len(router.renames) != 1 {
		t.Fatalf("node renames = %v — a landed commit must not touch the node", router.renames)
	}
	if dns.Records["quince.truetick.gg"] != "203.0.113.50" {
		t.Fatalf("new primary record missing: %+v", dns.Records)
	}
	rows := auditRows(s, "quince", auditActionRename)
	if len(rows) != 1 || rows[0].Detail != "maple -> quince" || rows[0].UserID != reservedSystemUserID || rows[0].AccountID != "acc-1" {
		t.Fatalf("server.rename rows under quince = %+v, want one by the system actor", rows)
	}
	if names.hasIntent("maple", "quince") {
		t.Fatal("the settled rename left its intent")
	}
	assertReleased(t, s)
}

func TestSettleHeldRenamesUndoesARenameThatNeverCommitted(t *testing.T) {
	s, router, names, _ := heldWithUnknownCommit(t)
	s.SettleHeldRenames(context.Background())

	if len(router.renames) != 2 || router.renames[1] != reverseCall {
		t.Fatalf("node renames = %v, want the forward then the settler's reverse", router.renames)
	}
	assertRenameUntouched(t, s)
	rows := auditRows(s, "maple", auditActionRenameRolledBack)
	if len(rows) != 1 || rows[0].UserID != reservedSystemUserID || rows[0].AccountID != "acc-1" {
		t.Fatalf("server.rename_rolled_back rows = %+v, want one by the system actor", rows)
	}
	if names.hasIntent("maple", "quince") {
		t.Fatal("the undone rename left its intent")
	}
	assertReleased(t, s)
}

// A reverse that fails leaves the rename exactly as held as it was — and the
// settler, running every 30 s, writes no audit row for it: the owner already
// has the incomplete row.
func TestSettleHeldRenamesKeepsItHeldWhenTheReverseFails(t *testing.T) {
	s, router, names, _ := heldWithUnknownCommit(t)
	router.renameErrs = []error{nil, errors.New("agent unreachable")}
	before := len(auditRows(s, "maple", auditActionRenameIncomplete))
	s.SettleHeldRenames(context.Background())

	if len(router.renames) != 2 || router.renames[1] != reverseCall {
		t.Fatalf("node renames = %v", router.renames)
	}
	assertHeld(t, s)
	if !names.hasIntent("maple", "quince") {
		t.Fatal("a still-held rename lost its intent")
	}
	if n := len(auditRows(s, "maple", auditActionRenameIncomplete)); n != before {
		t.Fatalf("incomplete rows %d -> %d — the settler must not repeat the owner's audit row every tick", before, n)
	}
	if len(auditRows(s, "maple", auditActionRenameRolledBack)) != 0 {
		t.Fatal("a failed reverse was audited as rolled back")
	}
}

func TestSettleHeldRenamesKeepsItHeldWhileTheOutcomeIsUnknown(t *testing.T) {
	s, router, names, _ := heldWithUnknownCommit(t)
	names.failLookups(3)
	s.SettleHeldRenames(context.Background())

	if len(router.renames) != 1 {
		t.Fatalf("node renames = %v — an unknown outcome must not touch the node", router.renames)
	}
	assertHeld(t, s)
	if !names.hasIntent("maple", "quince") {
		t.Fatal("a still-held rename lost its intent")
	}
}

// A record a retry has claimed is the retry's: the settler must not run it
// in parallel (it would End a latch the retry still needs).
func TestSettleHeldRenamesSkipsAClaimedRecord(t *testing.T) {
	s, router, _, fc := heldWithUnknownCommit(t)
	fc.renameErr = nil
	settlerRan := false
	router.onRename = func() {
		router.onRename = nil
		before := len(router.renames)
		s.SettleHeldRenames(context.Background())
		settlerRan = len(router.renames) != before
		if !latchHeld(s, "maple") || !latchHeld(s, "quince") {
			t.Error("the settler released a pair a retry had claimed")
		}
	}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if settlerRan {
		t.Fatalf("node renames = %v — the settler touched a claimed record", router.renames)
	}
	assertReleased(t, s)
}

// --- boot restore --------------------------------------------------------------

// restore runs the two halves of the boot restore the way main does: the
// latch before anything can reconcile or wake, the records once the service
// exists.
func restore(t *testing.T, s *Service) {
	t.Helper()
	intents, err := s.names.ListRenameIntents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	LatchRenameIntents(s.renameLatch, intents)
	s.RestoreHeldRenames(intents)
}

// After a restart the pair is latched (wakes, starts, moves, creates refuse)
// and recorded as held, so the owner's retry of the same pair resumes it.
func TestRestoreHeldRenamesHoldsThePairAndLetsTheRetryThrough(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	names.putIntent("maple", "quince", "eu-5", "acc-1") // the previous process left it
	restore(t, s)
	assertHeld(t, s)
	if !s.latched("maple") || !s.latched("quince") {
		t.Fatal("a restored pair is not latched — a wake of maple would reprovision an empty world")
	}

	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "waffle"))
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "The rename to quince is still being finished or undone for you") {
		t.Fatalf("another name: err = %v", err)
	}
	got, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if err != nil {
		t.Fatalf("retry of the restored pair: %v", err)
	}
	if got.Id != "quince" {
		t.Fatalf("response id = %s", got.Id)
	}
	if len(router.renames) != 1 || router.renames[0] != "eu-5:maple->quince" {
		t.Fatalf("node renames = %v", router.renames)
	}
	if names.hasIntent("maple", "quince") {
		t.Fatal("the finished rename left its intent")
	}
	assertReleased(t, s)
}

// RestoreHeldRenames alone still latches a pair main did not (belt and
// braces: a record without its latch is the one state that must not exist).
func TestRestoreHeldRenamesLatchesAPairMainMissed(t *testing.T) {
	s, _, _ := renameService(t, nil)
	s.names.(*fakeNames).putIntent("maple", "quince", "eu-5", "acc-1")
	intents, _ := s.names.ListRenameIntents(context.Background())
	s.RestoreHeldRenames(intents)
	assertHeld(t, s)
}

// The restart came after the commit: the database (and so the cache) already
// says quince. The settler adopts it — DNS, the rename row, the old primary
// pinned as a held alias — without touching the node.
func TestRestoreHeldRenamesOfALandedCommitIsAdoptedBySettler(t *testing.T) {
	s, router, dns := renameService(t, nil)
	dns.Records["maple.truetick.gg"] = "203.0.113.50"
	dns.Comments["maple.truetick.gg"] = clouddns.MarkerFor("truetick.gg")
	restartedAfterCommit(s)
	names := s.names.(*fakeNames)
	names.putIntent("maple", "quince", "eu-5", "acc-1")
	restore(t, s)
	assertHeld(t, s)

	s.SettleHeldRenames(context.Background())
	if len(router.renames) != 0 {
		t.Fatalf("node renames = %v", router.renames)
	}
	if dns.Records["quince.truetick.gg"] != "203.0.113.50" {
		t.Fatalf("new primary record missing: %+v", dns.Records)
	}
	if dns.Comments["maple.truetick.gg"] != clouddns.AliasPinComment {
		t.Fatalf("old primary still carries the sweep marker (%q)", dns.Comments["maple.truetick.gg"])
	}
	if rows := auditRows(s, "quince", auditActionRename); len(rows) != 1 || rows[0].AccountID != "acc-1" {
		t.Fatalf("server.rename rows = %+v", rows)
	}
	if names.hasIntent("maple", "quince") {
		t.Fatal("the adopted rename left its intent")
	}
	assertReleased(t, s)
}

// The owner's retry from the OLD page after a restart that came after the
// commit: ownership is proven on the row under its new id.
func TestRestoreHeldRenamesOfALandedCommitLetsTheOwnerRetryFinishIt(t *testing.T) {
	s, router, _ := renameService(t, nil)
	restartedAfterCommit(s)
	s.names.(*fakeNames).putIntent("maple", "quince", "eu-5", "acc-1")
	restore(t, s)

	if _, err := s.RenameServer(ownerCtx("acc-2"), renameReq("maple", "quince")); status.Code(err) != codes.NotFound {
		t.Fatalf("stranger retry: err = %v, want NotFound", err)
	}
	got, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if err != nil {
		t.Fatalf("owner retry: %v", err)
	}
	if got.Id != "quince" || len(router.renames) != 0 {
		t.Fatalf("response id = %s, node renames = %v", got.Id, router.renames)
	}
	assertReleased(t, s)
}

// --- leftovers -------------------------------------------------------------------

// A definitive outcome whose intent delete failed leaves an intent nobody
// latches. The settler picks it up, latches it, and settles it like any held
// rename — here the rename had committed, so it is adopted again and the node
// is not touched.
func TestSettleHeldRenamesPicksUpALeftoverIntent(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	names.deleteIntentErrs = 1
	router.onRename = func() {
		names.setName("quince", "quince", "primary")
		names.setName("maple", "quince", "hold")
	}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	assertReleased(t, s)
	if !names.hasIntent("maple", "quince") {
		t.Fatal("setup: the failed delete should have left the intent")
	}
	router.onRename = nil

	s.SettleHeldRenames(context.Background())
	if len(router.renames) != 1 {
		t.Fatalf("node renames = %v — a committed leftover must not touch the node", router.renames)
	}
	if names.hasIntent("maple", "quince") {
		t.Fatal("the leftover intent is still there")
	}
	// M2 (fix round 1): the cache was already keyed at quince — the rename
	// row written on success is not written a second time.
	if rows := auditRows(s, "quince", auditActionRename); len(rows) != 1 {
		t.Fatalf("server.rename rows = %d, want the one from the successful rename only", len(rows))
	}
	assertReleased(t, s)
}

// An intent whose ids are latched but which has no held record belongs to a
// rename in flight right now: the settler leaves it alone.
func TestSettleHeldRenamesLeavesARenameInFlightAlone(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	s.renameLatch.Begin("maple")
	s.renameLatch.Begin("quince")
	names.putIntent("maple", "quince", "eu-5", "acc-1")

	s.SettleHeldRenames(context.Background())
	if len(router.renames) != 0 {
		t.Fatalf("node renames = %v", router.renames)
	}
	if !latchHeld(s, "maple") || !latchHeld(s, "quince") {
		t.Fatal("the settler released a rename in flight")
	}
	if _, ok := s.renameStuckTarget("maple"); ok {
		t.Fatal("the settler recorded a rename in flight as held")
	}
	if !names.hasIntent("maple", "quince") {
		t.Fatal("the settler dropped the intent of a rename in flight")
	}
}

// --- honesty ---------------------------------------------------------------------

// "Frozen so nothing is lost" is only true because the settler exists; the
// owner's feed says the rename finishes or is undone on its own, and the
// rollback row names nothing about the node.
func TestRenameOwnerAuditSaysItSettlesAutomatically(t *testing.T) {
	if got := ownerAuditDetail(auditActionRenameIncomplete, "raw"); !strings.Contains(got, "automatically") {
		t.Fatalf("incomplete owner text = %q — it must say the rename finishes or is undone automatically", got)
	}
	raw := "-> quince: eu-5 /srv/mchost/data"
	if got := ownerAuditDetail(auditActionRenameRolledBack, raw); got == raw || strings.Contains(got, "eu-5") || strings.Contains(got, "/srv") {
		t.Fatalf("rolled-back owner text = %q — it must be the owner-safe sentence", got)
	}
}
