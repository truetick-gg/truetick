package api

import (
	"context"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// mutateServer edits server id's row in the Service's underlying fakeCache
// (white-box — this file is `package api`), so a test can give the shared
// s1 fixture exactly one move-blocking property.
func mutateServer(t *testing.T, s *Service, id string, f func(*store.Server)) {
	t.Helper()
	fc, ok := s.cache.(*fakeCache)
	if !ok {
		t.Fatalf("mutateServer: s.cache is %T, not *fakeCache", s.cache)
	}
	srv, ok := fc.m[id]
	if !ok {
		t.Fatalf("mutateServer: server %q not seeded", id)
	}
	f(&srv)
	fc.m[id] = srv
}

// dbStoreOf returns the *fakeDatabaseStore newTestService wired, for tests
// that need to give a server a per-server managed database.
func dbStoreOf(t *testing.T, s *Service) *fakeDatabaseStore {
	t.Helper()
	fds, ok := s.databaseStore.(*fakeDatabaseStore)
	if !ok {
		t.Fatalf("dbStoreOf: s.databaseStore is %T, not *fakeDatabaseStore", s.databaseStore)
	}
	return fds
}

// blockedServers enumerates every hard exclusion a node move breaks
// (rebalance.Blockers — the list ADR-0059 calls «честный список того, что
// перенос ломает»), each as a mutation of the shared s1 fixture. Every one
// of these is reachable on a NEVER-STARTED server: AttachServer and
// SetExternalBackend have no started-server precondition, and CreateServerDatabase
// does not either — so the reactive rescue in StartServer, which fires on the
// customer's own Start click, can hit all four.
func blockedServers() []struct {
	name    string
	mutate  func(*store.Server)
	seedsDB bool
} {
	return []struct {
		name    string
		mutate  func(*store.Server)
		seedsDB bool
	}{
		{
			// ADR-0050: a network member is bound to a node-local Velocity
			// proxy port; AttachServer itself enforces that the member runs on
			// the proxy's node, so moving it off that node breaks exactly the
			// invariant the API refuses to let a customer break.
			name:   "network member",
			mutate: func(srv *store.Server) { srv.NetworkID = "net-1" },
		},
		{
			// The port half of the same fact. A row can carry an allocated
			// NetworkPort while NetworkID is momentarily empty (detach writes
			// the two columns separately), and the port is what the proxy
			// actually dials — so it blocks a move on its own.
			name:   "network port allocated",
			mutate: func(srv *store.Server) { srv.NetworkPort = 34001 },
		},
		{
			// ADR-0052: the client has this port hard-coded in their own
			// Velocity config; moving the server changes the address they dial.
			name:   "external backend port",
			mutate: func(srv *store.Server) { srv.ExternalBackendPort = 33007 },
		},
		{
			// The per-server MariaDB database is created on the owning node
			// and does not follow the server across a move.
			name:    "per-server database",
			mutate:  func(srv *store.Server) {},
			seedsDB: true,
		},
	}
}

// TestStartDoesNotMigrateBlockedServer is the CRITICAL finding of the
// whole-branch review: the reactive rescue path gated only on
// LastActiveAt/size/capacity, so a customer's own Start click could move a
// networked / external-port / DB-backed server and silently break it. Every
// exclusion must refuse the move and fall back to the honest capacity refusal.
func TestStartDoesNotMigrateBlockedServer(t *testing.T) {
	for _, tc := range blockedServers() {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestService(t)
			mutateServer(t, s, "s1", tc.mutate)
			if tc.seedsDB {
				dbStoreOf(t, s).m["s1"] = store.ServerDatabase{ServerID: "s1", DBName: "s_s1"}
			}
			refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
			s.SetMover(moverFunc(func(context.Context, string, string, string) error {
				t.Fatalf("a server blocked by %q must never be moved", tc.name)
				return nil
			}))
			_, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"})
			if status.Code(err) != codes.ResourceExhausted {
				t.Fatalf("want the honest capacity refusal (ResourceExhausted), got %v", err)
			}
		})
	}
}

// TestMigrateServerRefusesBlockedServer is the same list on the admin handle.
// An operator is in the loop here, so the severity is lower — but the live
// production smoke runs through exactly this RPC, and a refusal an operator
// can read beats a move that quietly breaks a network.
func TestMigrateServerRefusesBlockedServer(t *testing.T) {
	for _, tc := range blockedServers() {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestService(t)
			mutateServer(t, s, "s1", tc.mutate)
			if tc.seedsDB {
				dbStoreOf(t, s).m["s1"] = store.ServerDatabase{ServerID: "s1", DBName: "s_s1"}
			}
			s.SetMover(moverFunc(func(context.Context, string, string, string) error {
				t.Fatalf("a server blocked by %q must never be moved", tc.name)
				return nil
			}))
			_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("want FailedPrecondition, got %v", err)
			}
		})
	}
}

// TestMigrateServerRefusesWhenDatabaseStoreUnwired proves the blocker check
// fails CLOSED: with no managed-database store wired there is no way to tell
// whether this server has a per-server database, and "we could not check" must
// refuse rather than pass.
func TestMigrateServerRefusesWhenDatabaseStoreUnwired(t *testing.T) {
	s := newTestService(t)
	s.databaseStore = nil
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("an unverifiable blocker check must never reach the mover")
		return nil
	}))
	_, err := s.MigrateServer(adminCtx(), &pb.MigrateServerRequest{ServerId: "s1", TargetNode: "na-2"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition, got %v", err)
	}
}

// TestStartDoesNotMigrateWhenDatabaseStoreUnwired is the same fail-closed
// rule on the rescue path: it declines the rescue and the client sees the
// honest capacity refusal it would have seen anyway.
func TestStartDoesNotMigrateWhenDatabaseStoreUnwired(t *testing.T) {
	s := newTestService(t)
	s.databaseStore = nil
	refuseOnce(t, s, "s1", lifecycle.ErrNodeAtCapacity)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("an unverifiable blocker check must never reach the mover")
		return nil
	}))
	_, err := s.StartServer(ownerCtx("acc-1"), &pb.StartServerRequest{Id: "s1"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want the honest capacity refusal (ResourceExhausted), got %v", err)
	}
}

// ── Honest mapping of a mid-move refusal (whole-branch review, IMPORTANT 3) ──

// The Router now refuses data-mutating operations while a node move is in
// flight (cluster.Router.refuseIfMoving). Those refusals arrive at the API's
// two error funnels, and both used to fall through to a generic "internal
// error" — which is not what happened and gives the customer nothing to act
// on. Neither may reuse ErrServerMovingText: that one promises *starting*
// works again, which is not what a file write asked about.
func TestMidMoveErrorsMapHonestly(t *testing.T) {
	s := newTestService(t)
	wrapped := fmt.Errorf("cluster: WriteFile s1: %w", lifecycle.ErrServerMoving)
	for _, tc := range []struct {
		name string
		got  error
	}{
		{"fileErr", s.fileErr(wrapped)},
		{"backupErr", backupErr("restore", wrapped)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status.Code(tc.got) != codes.FailedPrecondition {
				t.Fatalf("want FailedPrecondition, got %v", tc.got)
			}
			if status.Convert(tc.got).Message() != lifecycle.ErrServerMovingBusyText {
				t.Fatalf("want the single-source busy text, got %q", status.Convert(tc.got).Message())
			}
		})
	}
}
