package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// I2 (final review): a rename waits for no running backup — it refuses. The
// node step moves <dataRoot>/<id> and <backupRoot>/<id> while a snapshot may
// be reading the one and writing into the other (a restore likewise writes
// the data dir). The refusal touches nothing: no node call, no intent, both
// latches released.
func TestRenameServerRefusesWhileABackupRuns(t *testing.T) {
	s, router, _ := renameService(t, nil)
	release, ok := s.ops.TryAcquire("maple")
	if !ok {
		t.Fatal("setup: could not take the backup guard")
	}
	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	// The guard is held by a backup here, but since R-N4 B2 a restore or a
	// world change holds it too, and the answer must not name the wrong one.
	const want = "A backup, restore or world change is running. Rename when it finishes."
	if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != want {
		t.Fatalf("err = %v, want FailedPrecondition %q", err, want)
	}
	if len(router.renames) != 0 {
		t.Fatalf("node renames = %v — a refused rename must not reach the node", router.renames)
	}
	if names := s.names.(*fakeNames); len(names.intentEvents) != 0 {
		t.Fatalf("intent calls = %v, want none", names.intentEvents)
	}
	assertRenameUntouched(t, s)
	assertReleased(t, s)
	if s.renaming("maple") || s.renaming("quince") {
		t.Fatal("a refused rename still reads as renaming")
	}

	release()
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("rename after the backup finished: %v", err)
	}
}

// And the other way round: while the rename runs, the guard is held, so a
// backup or restore that starts now is refused by the same guard; it is free
// again once the rename settled.
func TestRenameServerHoldsTheBackupGuardUntilSettled(t *testing.T) {
	s, router, _ := renameService(t, nil)
	busyDuringNodeStep := false
	router.onRename = func() { busyDuringNodeStep = s.ops.Busy("maple") }
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatal(err)
	}
	if !busyDuringNodeStep {
		t.Fatal("the backup guard was free during the node step")
	}
	if s.ops.Busy("maple") || s.ops.Busy("quince") {
		t.Fatal("the backup guard is still held after the rename settled")
	}
}

// M4 (final review): the gates read the row BEFORE the latch was taken; a
// start, a move or an ownership change can land in between. After both Begins
// the row is read again, and a changed node, state or account refuses —
// untouched and released.
func TestRenameServerRechecksTheRowAfterLatching(t *testing.T) {
	cases := []struct {
		name   string
		change func(*store.Server)
		gone   bool
		want   codes.Code
	}{
		{name: "started meanwhile", change: func(v *store.Server) { v.State = "starting" }, want: codes.FailedPrecondition},
		{name: "moved to another node meanwhile", change: func(v *store.Server) { v.NodeID = "eu-4" }, want: codes.FailedPrecondition},
		{name: "changed account meanwhile", change: func(v *store.Server) { v.AccountID = "acc-2" }, want: codes.FailedPrecondition},
		{name: "joined a network meanwhile", change: func(v *store.Server) { v.NetworkID = "net1" }, want: codes.FailedPrecondition},
		{name: "deleted meanwhile", gone: true, want: codes.NotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, router, _ := renameService(t, nil)
			fc := s.cache.(*fakeCache)
			// The gate read (ownServer) sees the row as it was; the database
			// (m, which FindServer reads) has moved on.
			fc.getOverride = map[string]store.Server{"maple": fc.m["maple"]}
			if c.gone {
				delete(fc.m, "maple")
			} else {
				v := fc.m["maple"]
				c.change(&v)
				fc.m["maple"] = v
			}
			_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
			if status.Code(err) != c.want {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if len(router.renames) != 0 {
				t.Fatalf("node renames = %v — a refused rename must not reach the node", router.renames)
			}
			if names := s.names.(*fakeNames); len(names.intentEvents) != 0 {
				t.Fatalf("intent calls = %v, want none", names.intentEvents)
			}
			assertReleased(t, s)
			if s.ops.Busy("maple") {
				t.Fatal("the backup guard leaked")
			}
		})
	}

	t.Run("an unreadable row", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		s.names.(*fakeNames).failFinds(1)
		_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
		if status.Code(err) != codes.Unavailable {
			t.Fatalf("err = %v, want Unavailable", err)
		}
		if len(router.renames) != 0 {
			t.Fatalf("node renames = %v", router.renames)
		}
		assertReleased(t, s)
	})

	t.Run("an unchanged row passes", func(t *testing.T) {
		s, _, _ := renameService(t, nil)
		if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.cache.GetServer(context.Background(), "quince"); !ok {
			t.Fatal("not renamed")
		}
	})
}

// M2 (final review): deleting a renamed server deletes the DNS records of the
// names it still holds, not only its primary. The cascade removes the hold
// rows, so the sweep will never visit them, and ReconcileDNS never deletes an
// alias pin — before this the held names' records were orphaned forever.
// Each held label's legacy per-node alias goes too (the sweep would have
// released it with the hold); an unrelated legacy alias stays, as ADR-0046
// leaves it for every deleted server.
func TestDeleteServerDeletesItsHeldNames(t *testing.T) {
	s, _, dns := renameService(t, func(v *store.Server) {
		v.HostnameAliases = []string{"oldname.truetick.gg", "oldname.eu2.truetick.gg", "maple.eu2.truetick.gg"}
	})
	for _, name := range []string{"maple.truetick.gg", "oldname.truetick.gg", "oldname.eu2.truetick.gg", "maple.eu2.truetick.gg"} {
		dns.Records[name] = "203.0.113.50"
	}
	if _, err := s.DeleteServer(ownerCtx("acc-1"), &pb.DeleteServerRequest{Id: "maple"}); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	for _, gone := range []string{"maple.truetick.gg", "oldname.truetick.gg", "oldname.eu2.truetick.gg"} {
		if _, ok := dns.Records[gone]; ok {
			t.Errorf("%s is still in DNS after the delete", gone)
		}
	}
	if _, ok := dns.Records["maple.eu2.truetick.gg"]; !ok {
		t.Error("the server's own legacy alias record was deleted — not this change's to touch")
	}
}
