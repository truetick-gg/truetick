package api

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// fleetNodeIDs are every node id newTestService's registry knows. The owner's
// own audit feed must never contain any of them.
var fleetNodeIDs = []string{"na-1", "na-2", "na-3", "eu-1", "eu-2"}

// assertOwnerFeedHidesTopology reads the OWNER path (ListServerAudit — the
// exact RPC the panel's Audit tab renders, web/app/dashboard/servers/[id]) and
// fails if any Detail leaks a node id or a digit. Digits are checked too
// because a refusal detail carries the free RAM and free cores of a node that
// is not the customer's — spec §9: «клиент про ноду не знает и знать не
// должен».
func assertOwnerFeedHidesTopology(t *testing.T, s *Service, serverID string) []*pb.AuditEntry {
	t.Helper()
	list, err := s.ListServerAudit(ownerCtx("acc-1"), &pb.ListServerAuditRequest{Id: serverID})
	if err != nil {
		t.Fatalf("ListServerAudit: %v", err)
	}
	if len(list.Entries) == 0 {
		t.Fatal("no audit entries — the test is not exercising the owner path")
	}
	for _, e := range list.Entries {
		for _, node := range fleetNodeIDs {
			if strings.Contains(e.Detail, node) {
				t.Fatalf("owner audit entry %q leaks node id %q: %q", e.Action, node, e.Detail)
			}
		}
		if strings.ContainsAny(e.Detail, "0123456789") {
			t.Fatalf("owner audit entry %q leaks a number (neighbour-node capacity): %q", e.Action, e.Detail)
		}
	}
	return list.Entries
}

// TestOwnerAuditHidesNodeTopology covers all four migrate-related actions on
// the owner path. Before this, ListServerAudit returned Detail verbatim, so a
// customer saw "na-1 -> na-2" for a move and, on a refusal, the free RAM and
// free cores of somebody else's node.
func TestOwnerAuditHidesNodeTopology(t *testing.T) {
	t.Run("admin.migrate", func(t *testing.T) {
		s := newTestService(t)
		s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
		if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err != nil {
			t.Fatal(err)
		}
		assertOwnerFeedHidesTopology(t, s, "s1")
	})

	t.Run("admin.migrate_refused with capacity numbers", func(t *testing.T) {
		s := newTestService(t)
		tight := routerOf(t, s).capacitySnapshot
		tight.RAMUsedMB = tight.RAMUsableMB - 1024 // s1 needs 2048 MB
		setNodeCapacity(t, s, "na-2", tight)
		if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err == nil {
			t.Fatal("want a refusal")
		}
		assertOwnerFeedHidesTopology(t, s, "s1")
	})

	t.Run("admin.migrate_failed", func(t *testing.T) {
		s := newTestService(t)
		s.SetMover(moverFunc(func(_ context.Context, id, from, to string) error {
			// A pipeline error naming both nodes, exactly like servermove's.
			return context.DeadlineExceeded
		}))
		if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err == nil {
			t.Fatal("want a failure")
		}
		assertOwnerFeedHidesTopology(t, s, "s1")
	})

	t.Run("server.reactive_migrate", func(t *testing.T) {
		s := newTestService(t)
		refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
		s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
		if _, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"}); err != nil {
			t.Fatalf("start must succeed after the migration retry: %v", err)
		}
		entries := assertOwnerFeedHidesTopology(t, s, "s1")
		// The FACT must survive the redaction — the customer's server did move.
		var sawMove bool
		for _, e := range entries {
			if e.Action == auditActionReactiveMigrate {
				sawMove = true
				if e.Detail == "" {
					t.Fatal("the move must still be visible to the owner, just without topology")
				}
			}
		}
		if !sawMove {
			t.Fatal("the owner's feed must still show that the server was moved")
		}
	})
}

// TestAdminTimelineKeepsFullMigrateDetail is the other half of the owner
// decision: the operator must NOT lose the node ids, or debugging a failed
// live smoke becomes impossible. The admin path reads the same rows.
func TestAdminTimelineKeepsFullMigrateDetail(t *testing.T) {
	s := newTestService(t)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	if _, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"}); err != nil {
		t.Fatal(err)
	}
	tl, err := s.AdminServerTimeline(adminCtx(), &pb.AdminServerTimelineRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("AdminServerTimeline: %v", err)
	}
	var found bool
	for _, e := range tl.Entries {
		if e.Kind == auditActionMigrate && strings.Contains(e.Detail, "na-1 -> na-2") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the admin timeline must keep the full node detail, got %+v", tl.Entries)
	}
}

// TestRegionMoveRefusalsHideNodeTopology extends this file's rule to the
// surface ADR-0079 added (whole-branch review, IMPORTANT 4).
//
// The rule itself is stated in internal/api/audit.go — the client does not
// know, and must not know, which machine their server runs on — and until now
// only the audit feed enforced it. But the capability pre-flight named the
// machine in the sentence it returned ("machine eu-1 cannot install CurseForge
// content…"), ListServerMoveRegions rendered that reason straight into the
// panel, and ChangeServerRegion returned it as the RPC message. Three customer
// surfaces, one leak.
//
// Every eu machine is wired keyless so the refusal is the capability one
// specifically; both the list reason and the RPC message must name the REGION
// and no machine, and the owner's audit feed must stay clean as well.
func TestRegionMoveRefusalsHideNodeTopology(t *testing.T) {
	s := newTestService(t)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.ModpackPlatform = "CURSEFORGE" })
	s.setNodeCapabilityForTest(t, "eu-1", false)
	s.setNodeCapabilityForTest(t, "eu-2", false)

	list, err := s.ListServerMoveRegions(ownerCtx("acc-1"), &pb.ListServerMoveRegionsRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("ListServerMoveRegions: %v", err)
	}
	var sawCapabilityReason bool
	for _, r := range list.Regions {
		for _, node := range fleetNodeIDs {
			if strings.Contains(r.Reason, node) {
				t.Fatalf("region %s reason leaks node id %q: %q", r.Region, node, r.Reason)
			}
		}
		if r.Region == "eu" {
			sawCapabilityReason = strings.Contains(r.Reason, "CurseForge")
		}
	}
	if !sawCapabilityReason {
		t.Fatal("eu must be refused for the CAPABILITY reason here, or this test is checking the wrong sentence")
	}

	_, err = s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"})
	if err == nil {
		t.Fatal("a CurseForge server must be refused a region of keyless machines")
	}
	msg := err.Error()
	for _, node := range fleetNodeIDs {
		if strings.Contains(msg, node) {
			t.Fatalf("the refusal message leaks node id %q: %q", node, msg)
		}
	}
	assertOwnerFeedHidesTopology(t, s, "s1")
}

// TestRegionCapabilityTellsTheTwoRefusalsApart is IMPORTANT 5. Failing closed
// is right here — Provision runs after the node flip — but the SENTENCE must
// say which of the two things happened. The earlier draft wrapped one inside
// the other and produced an assertion retracted by its own tail: "no machine in
// region "eu" can host this server: we could not verify whether that region can
// host this server — try again".
func TestRegionCapabilityTellsTheTwoRefusalsApart(t *testing.T) {
	t.Run("measured: no machine can", func(t *testing.T) {
		s := newTestService(t)
		s.setServerForTest(t, "s1", func(srv *store.Server) { srv.ModpackPlatform = "CURSEFORGE" })
		s.setNodeCapabilityForTest(t, "eu-1", false)
		s.setNodeCapabilityForTest(t, "eu-2", false)

		_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"})
		msg := status.Convert(err).Message()
		if !strings.Contains(msg, "no machine in EU can install CurseForge content") {
			t.Fatalf("message = %q, want the definite, measured refusal", msg)
		}
		if strings.Contains(msg, "could not") {
			t.Fatalf("message = %q, must not also claim we failed to check — we did check", msg)
		}
	})

	t.Run("unmeasured: we could not check", func(t *testing.T) {
		s := newTestService(t)
		s.setServerForTest(t, "s1", func(srv *store.Server) { srv.ModpackPlatform = "CURSEFORGE" })
		unreadableNode(s, "eu-1")
		unreadableNode(s, "eu-2")

		_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"})
		msg := status.Convert(err).Message()
		if !strings.Contains(msg, "could not check whether EU can host this server") {
			t.Fatalf("message = %q, want the honest 'we could not check'", msg)
		}
		if strings.Contains(msg, "no machine") {
			t.Fatalf("message = %q, must not assert that no machine can host it — that was never established", msg)
		}
	})

	t.Run("one unreadable machine outranks the measured ones", func(t *testing.T) {
		s := newTestService(t)
		s.setServerForTest(t, "s1", func(srv *store.Server) { srv.ModpackPlatform = "CURSEFORGE" })
		s.setNodeCapabilityForTest(t, "eu-1", false) // measured: cannot
		unreadableNode(s, "eu-2")                    // never answered

		_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"})
		msg := status.Convert(err).Message()
		if strings.Contains(msg, "no machine") {
			t.Fatalf("message = %q: one machine we could not read means 'no machine can' was never established", msg)
		}
	})
}
