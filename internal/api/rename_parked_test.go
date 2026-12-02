package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/store"
)

// Task 16b parked minor: an intent restored at boot whose row could not be
// read yet (renameUnrecorded) is as held as a recorded one — the node or the
// database may already carry the new name. A refusal of that server must not
// write server.rename_refused ("the server kept its name and nothing was
// changed"): it is logged, like every other held server's refusal. Checked on
// both ids of the pair.
func TestRenameServerRefusalOfAnUnrecordedPairIsNotAudited(t *testing.T) {
	for _, id := range []string{"maple", "quince"} {
		t.Run(id, func(t *testing.T) {
			s, router, _ := renameService(t, nil)
			fc := s.cache.(*fakeCache)
			if id == "quince" {
				// The commit had landed: the row is under the new id.
				fc.landRenameInStore("maple", "quince", nil)
			}
			names := s.names.(*fakeNames)
			names.putIntent("maple", "quince", "eu-5", "acc-1")
			names.failFinds(1) // heldRenameRow cannot read the row: unrecorded, not stuck
			intents := []store.RenameIntent{{OldID: "maple", NewID: "quince", NodeID: "eu-5", AccountID: "acc-1"}}
			LatchRenameIntents(s.renameLatch, intents)
			s.RestoreHeldRenames(intents)
			if _, stuck := s.renameStuckTarget("maple"); stuck {
				t.Fatal("setup: the pair was recorded, not left unrecorded")
			}
			before := auditCount(s)

			_, err := s.RenameServer(ownerCtx("acc-1"), renameReq(id, "waffle"))
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("err = %v, want a FailedPrecondition refusal", err)
			}
			if len(router.renames) != 0 {
				t.Fatalf("node renames = %v", router.renames)
			}
			if n := auditCount(s); n != before {
				t.Fatalf("audit rows %d -> %d — a held (unrecorded) pair's refusal must not say \"nothing was changed\"", before, n)
			}
		})
	}
}

// Task 16b parked minor: dropping a stale intent is an operator event too —
// the pair was left untouched on purpose, and whoever reads the ops channel
// must learn that the database moved past it (and why), not only the log.
func TestSettleAlertsWhenItDropsAStaleIntent(t *testing.T) {
	s, router, names, fc := leftoverIntent(t)
	alerts := &alertLog{}
	s.SetRenameAlert(alerts.send)
	fc.mu.Lock()
	delete(fc.m, "maple") // rule (a): the server was deleted since
	fc.mu.Unlock()
	before := auditCount(s)

	s.SettleHeldRenames(context.Background())
	assertDroppedUntouched(t, s, router, names, before)
	got := alerts.all()
	if len(got) != 1 {
		t.Fatalf("alerts = %v, want exactly one for the dropped pair", got)
	}
	for _, want := range []string{"maple", "quince", "eu-5", "(a)"} {
		if !strings.Contains(got[0], want) {
			t.Fatalf("alert %q does not name %q", got[0], want)
		}
	}
}
