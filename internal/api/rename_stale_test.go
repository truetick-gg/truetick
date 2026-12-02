package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// Task 16b fix round 1, I1: an intent the database has moved past is dropped,
// never acted on. The reviewer's probe: a refused rename whose intent delete
// failed, then — inside the window — the server is deleted and ANOTHER
// account creates the new name on the same node; the settler reversed the
// stranger's server into the deleted name.

// leftoverIntent builds a refused rename maple -> quince whose intent
// delete failed: released, but its intent is still in the database.
func leftoverIntent(t *testing.T) (*Service, *fakeRouter, *fakeNames, *fakeCache) {
	t.Helper()
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	names.deleteIntentErrs = 1
	router.renameErr = lifecycle.ErrRenameRunning
	_, _ = s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	assertReleased(t, s)
	if !names.hasIntent("maple", "quince") {
		t.Fatal("setup: no leftover intent")
	}
	router.renames, router.renameErr = nil, nil
	return s, router, names, s.cache.(*fakeCache)
}

// assertDroppedUntouched: the stale intent is gone, both ids are free, no
// node was called and nobody's audit feed got a row from the settler.
func assertDroppedUntouched(t *testing.T, s *Service, router *fakeRouter, names *fakeNames, rowsBefore int) {
	t.Helper()
	if len(router.renames) != 0 {
		t.Fatalf("node renames = %v — a stale intent must never reach a node", router.renames)
	}
	if names.hasIntent("maple", "quince") {
		t.Fatal("the stale intent is still there")
	}
	assertReleased(t, s)
	fa := s.auditStore.(*fakeAuditStore)
	fa.mu.Lock()
	n := len(fa.inserted)
	fa.mu.Unlock()
	if n != rowsBefore {
		t.Fatalf("audit rows %d -> %d — dropping a stale intent writes no audit row", rowsBefore, n)
	}
}

func auditCount(s *Service) int {
	fa := s.auditStore.(*fakeAuditStore)
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return len(fa.inserted)
}

// Probe C2a: maple was deleted (rule (a)) and quince is now acc-2's
// server on the intent's node (rule (b), isolated in the test below).
func TestSettleDropsAStaleIntentWhenAStrangerHoldsTheNameOnTheNode(t *testing.T) {
	s, router, names, fc := leftoverIntent(t)
	fc.mu.Lock()
	delete(fc.m, "maple")
	stranger := store.Server{ID: "quince", Hostname: "quince.truetick.gg", Container: "mc_quince", AccountID: "acc-2", NodeID: "eu-5", State: "hibernated"}
	fc.m["quince"] = stranger
	fc.mu.Unlock()
	names.setName("quince", "quince", "primary")
	before := auditCount(s)

	s.SettleHeldRenames(context.Background())
	assertDroppedUntouched(t, s, router, names, before)
	if got, ok := s.cache.GetServer(context.Background(), "quince"); !ok || got.AccountID != "acc-2" {
		t.Fatalf("acc-2's quince = %+v, %v — it must be untouched", got, ok)
	}
	for _, e := range s.auditStore.(*fakeAuditStore).inserted {
		if e.AccountID == "acc-2" {
			t.Fatalf("acc-2's feed got %q", e.Action)
		}
	}
}

// Probe C2b, rule (a): maple was deleted and nothing is called quince.
// The pair must not stay latched forever (quince could never be created).
func TestSettleDropsAStaleIntentOfADeletedServer(t *testing.T) {
	s, router, names, fc := leftoverIntent(t)
	fc.mu.Lock()
	delete(fc.m, "maple")
	fc.mu.Unlock()
	router.renameErrs = []error{lifecycle.ErrRenameNotFound, lifecycle.ErrRenameNotFound, lifecycle.ErrRenameNotFound}
	before := auditCount(s)

	s.SettleHeldRenames(context.Background())
	s.SettleHeldRenames(context.Background())
	assertDroppedUntouched(t, s, router, names, before)
}

// Rule (c): the server now lives on another node than the one the intent's
// node step ran on. Never retarget the node from the row.
func TestSettleDropsAStaleIntentWhenTheServerIsOnAnotherNode(t *testing.T) {
	s, router, names, fc := leftoverIntent(t)
	fc.mu.Lock()
	v := fc.m["maple"]
	v.NodeID = "eu-4"
	fc.m["maple"] = v
	fc.mu.Unlock()
	before := auditCount(s)

	s.SettleHeldRenames(context.Background())
	assertDroppedUntouched(t, s, router, names, before)
}

// Rule (d): the name maple now belongs to another account's server.
func TestSettleDropsAStaleIntentWhenTheOldNameIsAnotherAccounts(t *testing.T) {
	s, router, names, fc := leftoverIntent(t)
	fc.mu.Lock()
	fc.m["maple"] = store.Server{ID: "maple", Hostname: "maple.truetick.gg", Container: "mc_maple", AccountID: "acc-2", NodeID: "eu-5", State: "hibernated"}
	fc.mu.Unlock()
	before := auditCount(s)

	s.SettleHeldRenames(context.Background())
	assertDroppedUntouched(t, s, router, names, before)
}

// Rule (b) is scoped to the intent's node: a stranger that won the name race
// on ANOTHER node is the legitimate held case — our files on eu-5 still sit
// under quince and must be put back.
func TestSettleStillUndoesWhenTheNameWasTakenOnAnotherNode(t *testing.T) {
	s, router, _, fc := heldWithUnknownCommit(t)
	fc.mu.Lock()
	fc.m["quince"] = store.Server{ID: "quince", Hostname: "quince.truetick.gg", Container: "mc_quince", AccountID: "acc-2", NodeID: "na-1", State: "hibernated"}
	fc.mu.Unlock()
	s.names.(*fakeNames).setName("quince", "quince", "primary")

	s.SettleHeldRenames(context.Background())
	if len(router.renames) != 2 || router.renames[1] != reverseCall {
		t.Fatalf("node renames = %v, want our reverse on eu-5", router.renames)
	}
	assertReleased(t, s)
}

// A row read that fails proves nothing: the pair stays held, no node call.
func TestSettleKeepsItHeldWhenTheRowsCannotBeRead(t *testing.T) {
	s, router, names, _ := heldWithUnknownCommit(t)
	names.failFinds(1)
	s.SettleHeldRenames(context.Background())
	if len(router.renames) != 1 {
		t.Fatalf("node renames = %v — an unreadable row must not lead to a node call", router.renames)
	}
	assertHeld(t, s)
	if !names.hasIntent("maple", "quince") {
		t.Fatal("the held pair lost its intent")
	}
}

// The owner's retry settles the database the same way: a stale restored
// intent is dropped, not carried forward. Here the owner deleted maple and
// created their own quince on the same node before the restart: carrying the
// old rename forward would rename their NEW server's files.
func TestRenameServerRetryOfAStaleIntentIsDroppedNotCarriedForward(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	fc := s.cache.(*fakeCache)
	fc.mu.Lock()
	delete(fc.m, "maple")
	fc.m["quince"] = store.Server{ID: "quince", Hostname: "quince.truetick.gg", Container: "mc_quince", AccountID: "acc-1", NodeID: "eu-5", State: "hibernated"}
	fc.mu.Unlock()
	names.setName("quince", "quince", "primary")
	names.putIntent("maple", "quince", "eu-5", "acc-1")
	restore(t, s)

	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "no longer pending") {
		t.Fatalf("err = %v, want FailedPrecondition '... no longer pending ...'", err)
	}
	if len(router.renames) != 0 {
		t.Fatalf("node renames = %v", router.renames)
	}
	if names.hasIntent("maple", "quince") {
		t.Fatal("the stale intent is still there")
	}
	assertReleased(t, s)
}

// --- M1: the restore reads rows with the not-found-aware read -------------------

// A failed read at restore leaves the pair latched with no record; the next
// settler pass records and settles it — never a synthetic record, never a
// pair latched forever.
func TestRestoreRetriesARecordWhoseRowsCouldNotBeRead(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	names.putIntent("maple", "quince", "eu-5", "acc-1")
	intents, _ := names.ListRenameIntents(context.Background())
	LatchRenameIntents(s.renameLatch, intents)
	names.failFinds(1)
	s.RestoreHeldRenames(intents)
	if !latchHeld(s, "maple") || !latchHeld(s, "quince") {
		t.Fatal("an unreadable restore released the latch")
	}
	if _, ok := s.renameStuckTarget("maple"); ok {
		t.Fatal("a record was built from an unreadable row")
	}

	s.SettleHeldRenames(context.Background())
	if len(router.renames) != 1 || router.renames[0] != reverseCall {
		t.Fatalf("node renames = %v, want the settler's reverse once the row is readable", router.renames)
	}
	assertReleased(t, s)
}

// The same for a leftover picked up by the settler: an unreadable row leaves
// it unlatched for the next pass.
func TestPickUpOfALeftoverWithAnUnreadableRowWaitsForTheNextPass(t *testing.T) {
	s, router, names, _ := leftoverIntent(t)
	names.failFinds(1)
	s.SettleHeldRenames(context.Background())
	if len(router.renames) != 0 || latchHeld(s, "maple") || latchHeld(s, "quince") {
		t.Fatalf("node renames = %v, latched = %v/%v", router.renames, latchHeld(s, "maple"), latchHeld(s, "quince"))
	}
	if !names.hasIntent("maple", "quince") {
		t.Fatal("the leftover was dropped on an unreadable row")
	}
	s.SettleHeldRenames(context.Background())
	if names.hasIntent("maple", "quince") {
		t.Fatal("the next pass did not settle the leftover")
	}
	assertReleased(t, s)
}

// The record keeps the intent's node and account even when rebuilt from a
// row (deviation 4 reverted).
func TestHeldRenameRowKeepsTheIntentsNodeAndAccount(t *testing.T) {
	s, _, _ := renameService(t, nil)
	srv, err := s.heldRenameRow(context.Background(), store.RenameIntent{OldID: "maple", NewID: "quince", NodeID: "eu-4", AccountID: "acc-9"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.NodeID != "eu-4" || srv.AccountID != "acc-9" {
		t.Fatalf("record node/account = %s/%s, want the intent's eu-4/acc-9", srv.NodeID, srv.AccountID)
	}
}

// --- M6: an operator alert for a pair that will not settle -----------------------

type alertLog struct {
	mu   sync.Mutex
	msgs []string
}

func (a *alertLog) send(subject, body string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.msgs = append(a.msgs, subject+"\n"+body)
}

func (a *alertLog) all() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.msgs...)
}

func TestSettleAlertsOnceWhenAPairStaysHeld(t *testing.T) {
	s, router, _, _ := heldWithUnknownCommit(t)
	alerts := &alertLog{}
	s.SetRenameAlert(alerts.send)
	errs := []error{nil}
	for i := 0; i < 20; i++ {
		errs = append(errs, errors.New("agent eu-5 unreachable"))
	}
	router.renameErrs = errs

	for pass := 1; pass < renameHeldAlertPasses; pass++ {
		s.SettleHeldRenames(context.Background())
	}
	if got := alerts.all(); len(got) != 0 {
		t.Fatalf("alerts after %d passes = %v, want none yet", renameHeldAlertPasses-1, got)
	}
	s.SettleHeldRenames(context.Background())
	got := alerts.all()
	if len(got) != 1 {
		t.Fatalf("alerts after %d passes = %v, want exactly one", renameHeldAlertPasses, got)
	}
	for _, want := range []string{"maple", "quince", "eu-5", "agent eu-5 unreachable"} {
		if !strings.Contains(got[0], want) {
			t.Fatalf("alert %q does not name %q", got[0], want)
		}
	}
	s.SettleHeldRenames(context.Background())
	s.SettleHeldRenames(context.Background())
	if n := len(alerts.all()); n != 1 {
		t.Fatalf("alerts = %d, want still one for the same held pair", n)
	}
	assertHeld(t, s)
}

// Rule (b) alone: maple is still ours and still on eu-5, but quince on
// eu-5 is now acc-2's server. The commit did not land, so no quince on the
// intent's node can be ours — "reversing" it would rename acc-2's files.
func TestSettleDropsAStaleIntentWhenOnlyTheNewNameIsAStrangersOnTheNode(t *testing.T) {
	s, router, names, fc := leftoverIntent(t)
	fc.mu.Lock()
	fc.m["quince"] = store.Server{ID: "quince", Hostname: "quince.truetick.gg", Container: "mc_quince", AccountID: "acc-2", NodeID: "eu-5", State: "hibernated"}
	fc.mu.Unlock()
	names.setName("quince", "quince", "primary")
	before := auditCount(s)

	s.SettleHeldRenames(context.Background())
	assertDroppedUntouched(t, s, router, names, before)
}
