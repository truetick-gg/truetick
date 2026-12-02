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

	"mchost/internal/clouddns"
	"mchost/internal/cluster"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/servermove"
	"mchost/internal/store"
)

// renameService is newTestService wired for renames: one sleeping flat server
// "maple" on eu-5, DNS on, owner button on, a real Inflight as the latch.
func renameService(t *testing.T, mutate func(*store.Server)) (*Service, *fakeRouter, *clouddns.Fake) {
	t.Helper()
	s := newTestService(t)
	dns := clouddns.NewFake(clouddns.MarkerFor("truetick.gg"))
	s.SetCloudDNS(dns)
	s.SetDomain("truetick.gg")
	s.SetRegionlessHostnames(true)
	s.SetNodeRegistry([]store.Node{{ID: "eu-5", Region: "eu", State: "active", PublicHost: "eu5.truetick.gg", PublicIP: "203.0.113.50"}})
	names := &fakeNames{}
	s.SetNameStore(names)
	s.SetRenameLatch(servermove.NewInflight())
	s.SetServerRenameOwnerEnabled(true)
	s.SetAuditStore(&fakeAuditStore{})
	// R3's 2 s pauses between commit re-reads are recorded, not slept.
	s.renameRereadWait = func(time.Duration) {}
	// setServerForTest only edits a seeded server; newTestService seeds "s1"
	// alone, so "maple" goes straight into the fake cache.
	srv := store.Server{ID: "maple", Hostname: "maple.truetick.gg", Container: "mc_maple",
		AccountID: "acc-1", NodeID: "eu-5", State: "hibernated", Plan: "flat", RamMB: 16384}
	if mutate != nil {
		mutate(&srv)
	}
	fc := s.cache.(*fakeCache)
	fc.m["maple"] = srv
	// The fake cache's rows double as the database the settler reads.
	names.findServer = func(id string) (store.Server, bool) {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		v, ok := fc.m[id]
		return v, ok
	}
	return s, s.router.(*fakeRouter), dns
}

func renameReq(id, name string) *pb.RenameServerRequest {
	return &pb.RenameServerRequest{Id: id, NewName: name}
}

func latchHeld(s *Service, id string) bool {
	return s.renameLatch.(*servermove.Inflight).Moving(id)
}

func renameAudited(s *Service, serverID, action string) bool {
	return s.auditStore.(*fakeAuditStore).hasAction(serverID, action)
}

// assertRenameUntouched: the database still knows the server by its old name
// and nothing under the new one.
func assertRenameUntouched(t *testing.T, s *Service) {
	t.Helper()
	if _, ok := s.cache.GetServer(context.Background(), "maple"); !ok {
		t.Fatal("the database lost maple")
	}
	if _, ok := s.cache.GetServer(context.Background(), "quince"); ok {
		t.Fatal("the database has quince — the rename was committed")
	}
}

// assertReleased: a definitive outcome frees both ids and leaves no stuck record.
func assertReleased(t *testing.T, s *Service) {
	t.Helper()
	if latchHeld(s, "maple") || latchHeld(s, "quince") {
		t.Fatalf("latch not released (maple=%v quince=%v)", latchHeld(s, "maple"), latchHeld(s, "quince"))
	}
	if to, ok := s.renameStuckTarget("maple"); ok {
		t.Fatalf("a finished rename left a stuck record maple -> %s", to)
	}
}

// assertHeld: an incomplete rename keeps BOTH ids latched (ruling R4) — the
// first join on the old name would otherwise go ContainerMissing →
// Reprovision: a fresh port and an empty world.
func assertHeld(t *testing.T, s *Service) {
	t.Helper()
	if !latchHeld(s, "maple") || !latchHeld(s, "quince") {
		t.Fatalf("incomplete rename released a latch (maple=%v quince=%v)", latchHeld(s, "maple"), latchHeld(s, "quince"))
	}
	if to, ok := s.renameStuckTarget("maple"); !ok || to != "quince" {
		t.Fatalf("stuck record = %q, %v — want maple -> quince", to, ok)
	}
}

const reverseCall = "eu-5:quince->maple"

func TestRenameServerHappyPath(t *testing.T) {
	s, router, dns := renameService(t, nil)
	dns.Records["maple.truetick.gg"] = "203.0.113.50"
	dns.Comments["maple.truetick.gg"] = clouddns.MarkerFor("truetick.gg")

	got, err := s.RenameServer(ownerCtx("acc-1"), &pb.RenameServerRequest{Id: "maple", NewName: "quince"})
	if err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	if got.Id != "quince" || got.Hostname != "quince.truetick.gg" {
		t.Fatalf("response = %s / %s", got.Id, got.Hostname)
	}
	if len(router.renames) != 1 || router.renames[0] != "eu-5:maple->quince" {
		t.Fatalf("node renames = %v", router.renames)
	}
	if dns.Records["quince.truetick.gg"] != "203.0.113.50" {
		t.Fatalf("new primary record missing: %+v", dns.Records)
	}
	if dns.Comments["maple.truetick.gg"] != clouddns.AliasPinComment {
		t.Fatalf("old primary still carries the sweep marker (%q) — the next reconcile would delete it", dns.Comments["maple.truetick.gg"])
	}
	srv, _ := s.cache.GetServer(context.Background(), "quince")
	if len(srv.HostnameAliases) == 0 || srv.HostnameAliases[len(srv.HostnameAliases)-1] != "maple.truetick.gg" {
		t.Fatalf("old primary not kept as an alias: %v", srv.HostnameAliases)
	}
	if s.renameLatch.(*servermove.Inflight).Moving("maple") || s.renameLatch.(*servermove.Inflight).Moving("quince") {
		t.Fatal("latch not released")
	}
	if !renameAudited(s, "quince", auditActionRename) {
		t.Fatal("no server.rename audit row under the new id")
	}
}

func TestRenameServerGates(t *testing.T) {
	recent := time.Now().Add(-time.Hour)
	cases := []struct {
		name    string
		mutate  func(*store.Server)
		newName string
		want    codes.Code
	}{
		{"running", func(srv *store.Server) { srv.State = "running" }, "quince", codes.FailedPrecondition},
		{"in a network", func(srv *store.Server) { srv.NetworkID = "net1" }, "quince", codes.FailedPrecondition},
		{"within the cooldown", func(srv *store.Server) { srv.RenamedAt = &recent }, "quince", codes.FailedPrecondition},
		{"same name", nil, "maple", codes.InvalidArgument},
		{"not a DNS label", nil, "Pan_Cake", codes.InvalidArgument},
		{"reserved", nil, "www", codes.InvalidArgument},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, router, _ := renameService(t, c.mutate)
			_, err := s.RenameServer(ownerCtx("acc-1"), &pb.RenameServerRequest{Id: "maple", NewName: c.newName})
			if status.Code(err) != c.want {
				t.Fatalf("code = %v (%v), want %v", status.Code(err), err, c.want)
			}
			if len(router.renames) != 0 {
				t.Fatal("a refused rename must not reach the node")
			}
		})
	}
}

// A reserved name is refused as reserved, not as malformed — "cluster"
// included, which files.ValidateServerID also refuses (na-1 keeps its cluster
// certificates in <dataRoot>/cluster) although it is a well-formed label
// (2026-09-23 review of B08, M4).
func TestRenameServerToAReservedNameSaysReserved(t *testing.T) {
	for _, name := range []string{"www", "cluster"} {
		s, router, _ := renameService(t, nil)
		_, err := s.RenameServer(ownerCtx("acc-1"), &pb.RenameServerRequest{Id: "maple", NewName: name})
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), "reserved") {
			t.Fatalf("rename to %q: err = %v, want InvalidArgument saying the name is reserved", name, err)
		}
		if len(router.renames) != 0 {
			t.Fatalf("rename to %q reached the node", name)
		}
	}
}

func TestRenameServerOwnerFlagOff(t *testing.T) {
	s, _, _ := renameService(t, nil)
	s.SetServerRenameOwnerEnabled(false)
	_, err := s.RenameServer(ownerCtx("acc-1"), &pb.RenameServerRequest{Id: "maple", NewName: "quince"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition while the owner button is off", status.Code(err))
	}
}

func TestRenameServerOldAgentRefusesBeforeTheDB(t *testing.T) {
	s, router, _ := renameService(t, nil)
	router.renameErr = cluster.ErrRenameUnsupported
	_, err := s.RenameServer(ownerCtx("acc-1"), &pb.RenameServerRequest{Id: "maple", NewName: "quince"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", status.Code(err))
	}
	if _, ok := s.cache.GetServer(context.Background(), "maple"); !ok {
		t.Fatal("the DB must not have been touched")
	}
}

func TestRenameServerCommitFailureReversesTheNode(t *testing.T) {
	s, router, _ := renameService(t, nil)
	s.cache.(*fakeCache).renameErr = errors.New("db down")
	_, err := s.RenameServer(ownerCtx("acc-1"), &pb.RenameServerRequest{Id: "maple", NewName: "quince"})
	if err == nil {
		t.Fatal("want an error")
	}
	if len(router.renames) != 2 || router.renames[1] != "eu-5:quince->maple" {
		t.Fatalf("node renames = %v — the node step must be reversed when the commit fails", router.renames)
	}
	if !strings.Contains(status.Convert(err).Message(), "nothing changed") {
		t.Fatalf("err = %v — a reversed commit failure is a definitive 'nothing changed'", err)
	}
	assertReleased(t, s)
}

func TestRenameServerTakenNameIsAlreadyExists(t *testing.T) {
	s, router, _ := renameService(t, nil)
	s.cache.(*fakeCache).renameErr = store.ErrNameTaken
	_, err := s.RenameServer(ownerCtx("acc-1"), &pb.RenameServerRequest{Id: "maple", NewName: "quince"})
	if status.Code(err) != codes.AlreadyExists || !strings.Contains(status.Convert(err).Message(), "taken") {
		t.Fatalf("err = %v, want AlreadyExists 'that name is taken'", err)
	}
	if len(router.renames) != 2 {
		t.Fatalf("node renames = %v — a lost race still reverses the node", router.renames)
	}
	assertReleased(t, s)
}

// The request can die mid-operation (undici's 300 s header timeout killed a
// MigrateServer on 2026-09-20). After the gates, the work must not care.
func TestRenameServerSurvivesACancelledRequest(t *testing.T) {
	s, router, _ := renameService(t, nil)
	ctx, cancel := context.WithCancel(ownerCtx("acc-1"))
	router.onRename = cancel // the client goes away while the node step runs
	_, _ = s.RenameServer(ctx, &pb.RenameServerRequest{Id: "maple", NewName: "quince"})
	if _, ok := s.cache.GetServer(context.Background(), "quince"); !ok {
		t.Fatal("the commit did not run after the request was cancelled")
	}
	if !renameAudited(s, "quince", auditActionRename) {
		t.Fatal("the success audit row was lost with the cancelled request")
	}
}

// Ruling R1 + R2: the node step's refusal is branched on its sentinel, each
// with its own honest message; the reverse is always attempted; the DB is not
// touched. Ruling R2 says "nothing changed" only when the node is confirmed
// back at the old name — by a reverse that returned nil, or (this branch's
// refinement) by a FORWARD refusal that both legs only ever return before
// touching anything (Unsupported, Running, Staging, NotFound, and — Task 16b
// item 6 — the pre-check Conflict). On a real leg the reverse of such a
// refusal refuses with the same sentinel — the checks are symmetric — so
// treating that as "not confirmed" would freeze every refused server for
// good. The conflict provision.Rename's moveDir raises after the container
// was already renamed is its own sentinel, ErrRenameConflictMidway: a midway
// conflict whose reverse fails is held.
func TestRenameServerNodeRefusalsBySentinel(t *testing.T) {
	cases := []struct {
		name        string
		err         error
		reverseErr  bool // the reverse refuses with the same error (a real leg)
		wantCode    codes.Code
		wantMessage string
		wantHeld    bool
	}{
		{"unsupported", cluster.ErrRenameUnsupported, false, codes.FailedPrecondition, "This server's machine hasn't been updated for renames yet. Try again later.", false},
		{"unsupported, reverse refuses too", cluster.ErrRenameUnsupported, true, codes.FailedPrecondition, "This server's machine hasn't been updated for renames yet. Try again later.", false},
		{"running", fmt.Errorf("%w: rpc error: code = FailedPrecondition", lifecycle.ErrRenameRunning), false, codes.FailedPrecondition, "The server is still running on its machine. Stop it and try again.", false},
		{"running, reverse refuses too", lifecycle.ErrRenameRunning, true, codes.FailedPrecondition, "The server is still running on its machine. Stop it and try again.", false},
		{"staging", fmt.Errorf("%w: /srv/mchost/data/maple.restore", lifecycle.ErrRenameStaging), false, codes.FailedPrecondition, "The server's files are busy (a restore or import is running). Try again when it finishes.", false},
		{"staging, reverse refuses too", lifecycle.ErrRenameStaging, true, codes.FailedPrecondition, "The server's files are busy (a restore or import is running). Try again when it finishes.", false},
		{"conflict", fmt.Errorf("%w: both mc_maple and mc_quince exist", lifecycle.ErrRenameConflict), false, codes.FailedPrecondition, "This server's machine already holds files under that name. Contact support.", false},
		{"not found", lifecycle.ErrRenameNotFound, false, codes.Internal, "This server's files weren't found on its machine. Contact support.", false},
		{"not found, reverse refuses too", lifecycle.ErrRenameNotFound, true, codes.Internal, "This server's files weren't found on its machine. Contact support.", false},
		{"other", errors.New("rpc error: code = Unavailable desc = connection reset"), false, codes.Internal, "The rename could not start. Nothing was changed. Try again.", false},
		// No node registered under srv.NodeID: nothing was called at all.
		{"unknown node, reverse refuses too", fmt.Errorf("cluster: RenameServerOnNode: %w %q", cluster.ErrUnknownNode, "eu-5"), true, codes.Internal, "The rename could not start. Nothing was changed. Try again.", false},
		{"conflict, reverse refuses too", fmt.Errorf("%w: both /srv/mchost/data/maple and /srv/mchost/data/quince exist", lifecycle.ErrRenameConflict), true, codes.FailedPrecondition, "This server's machine already holds files under that name. Contact support.", false},
		{"midway conflict", fmt.Errorf("%w: both /srv/mchost/data/maple and /srv/mchost/data/quince exist", lifecycle.ErrRenameConflictMidway), false, codes.FailedPrecondition, "This server's machine already holds files under that name. Contact support.", false},
		{"midway conflict, reverse refuses too", fmt.Errorf("%w: both /srv/mchost/data/maple and /srv/mchost/data/quince exist", lifecycle.ErrRenameConflictMidway), true, codes.Internal, "already holds files under that name. The server is frozen so nothing is lost", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, router, _ := renameService(t, nil)
			if c.reverseErr {
				router.renameErrs = []error{c.err, c.err}
			} else {
				router.renameErr = c.err
			}
			_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
			if status.Code(err) != c.wantCode || !strings.Contains(status.Convert(err).Message(), c.wantMessage) {
				t.Fatalf("err = %v, want %v %q", err, c.wantCode, c.wantMessage)
			}
			if len(router.renames) != 2 || router.renames[1] != reverseCall {
				t.Fatalf("node renames = %v — the reverse must always be attempted after a node error", router.renames)
			}
			assertRenameUntouched(t, s)
			if c.wantHeld {
				assertHeld(t, s)
				if !renameAudited(s, "maple", auditActionRenameIncomplete) {
					t.Fatal("no server.rename_incomplete audit row")
				}
				return
			}
			assertReleased(t, s)
			if !renameAudited(s, "maple", auditActionRenameRefused) {
				t.Fatal("no server.rename_refused audit row")
			}
		})
	}
}

// Ruling R2 → R4: a node error whose reverse also fails leaves the node in an
// unknown place. Both ids stay latched and the answer says so.
//
// fix round 1, M9 (honesty): since Task 16b, a held rename is finished or
// undone by the settler — the caller does not need to retry it themselves.
// The message must say exactly that, and (assertNoInventedETA) must not
// promise a duration: the settler's interval is an implementation detail,
// not a number this text gets to print. This test previously only
// substring-matched "stopped half-way", which the old "try the same rename
// again in a minute" wording — itself now-false advice, and itself a
// duration ("a minute") — would also have passed; assert the exact text
// against a LITERAL copy (not the constant under test — comparing msg to
// renameMsgIncomplete itself can never catch a wording regression, since
// the constant always equals itself).
//
// fix round 2, M9 nuance: round 1's wording said "automatically" — not
// literally true while the pair's node stays unreachable (the settler
// retries every pass, but a wedged node can hold a pair for a while before
// an operator alert fires, renameHeldAlertPasses). "for you" keeps the same
// promise (the caller does nothing) without asserting a guaranteed mechanism.
const renameMsgIncompleteWant = "The rename stopped half-way. The server is frozen so nothing is lost. It will be finished or undone for you, and you don't need to do anything."

func TestRenameServerReverseFailureAfterNodeErrorHoldsBothLatches(t *testing.T) {
	s, router, _ := renameService(t, nil)
	router.renameErrs = []error{errors.New("agent unreachable"), errors.New("agent unreachable")}
	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want Internal", err)
	}
	msg := status.Convert(err).Message()
	if msg != renameMsgIncompleteWant {
		t.Fatalf("message = %q, want exactly %q", msg, renameMsgIncompleteWant)
	}
	if msg != renameMsgIncomplete {
		t.Fatalf("message = %q does not match the renameMsgIncomplete constant (%q) — RenameServer is sending something else", msg, renameMsgIncomplete)
	}
	if strings.Contains(msg, "try the same rename again") {
		t.Fatalf("message = %q, still tells the customer to retry — the settler does this for them (Task 16b)", msg)
	}
	if strings.Contains(msg, "automatically") {
		t.Fatalf("message = %q, claims 'automatically' — not literally true while a node is unreachable (fix round 2, M9 nuance)", msg)
	}
	assertNoInventedETA(t, msg)
	assertRenameUntouched(t, s)
	assertHeld(t, s)
	if !renameAudited(s, "maple", auditActionRenameIncomplete) {
		t.Fatal("no server.rename_incomplete audit row")
	}
}

// Ruling R4: the commit failed (and provably did not land), but the node can
// not be put back — same as above.
func TestRenameServerCommitFailureAndReverseFailureHoldsBothLatches(t *testing.T) {
	s, router, _ := renameService(t, nil)
	router.renameErrs = []error{nil, errors.New("reverse: agent unreachable")}
	s.cache.(*fakeCache).renameErr = errors.New("commit: deadlock detected")
	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if status.Code(err) != codes.Internal || !strings.Contains(status.Convert(err).Message(), "stopped half-way") {
		t.Fatalf("err = %v, want Internal 'stopped half-way'", err)
	}
	if len(router.renames) != 2 || router.renames[1] != reverseCall {
		t.Fatalf("node renames = %v", router.renames)
	}
	assertRenameUntouched(t, s)
	assertHeld(t, s)
	if !renameAudited(s, "maple", auditActionRenameIncomplete) {
		t.Fatal("no server.rename_incomplete audit row")
	}
}

// Ruling R3 + R4: a commit whose outcome cannot be read back (3 attempts, 2 s
// apart, each on a fresh context) is held with the node left where it is; a
// retry to another name is refused; a retry of the same pair finishes it and
// frees both ids.
func TestRenameServerUnknownCommitOutcome(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	var waits []time.Duration
	s.renameRereadWait = func(d time.Duration) { waits = append(waits, d) }
	fc := s.cache.(*fakeCache)
	fc.renameErr = errors.New("commit: connection reset by peer")
	router.onRename = func() { names.failLookups(3) } // after the name pre-check

	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if status.Code(err) != codes.Internal || !strings.Contains(status.Convert(err).Message(), "stopped half-way") {
		t.Fatalf("err = %v, want Internal 'stopped half-way'", err)
	}
	if len(router.renames) != 1 {
		t.Fatalf("node renames = %v — an unknown commit must leave the node where it is", router.renames)
	}
	if got := len(names.lookups); got != 4 { // 1 pre-check + 3 failed re-reads
		t.Fatalf("LookupName calls = %v, want the pre-check plus 3 re-read attempts", names.lookups)
	}
	if len(waits) != 2 || waits[0] != 2*time.Second || waits[1] != 2*time.Second {
		t.Fatalf("re-read pauses = %v, want [2s 2s]", waits)
	}
	assertRenameUntouched(t, s)
	assertHeld(t, s)
	if !renameAudited(s, "maple", auditActionRenameIncomplete) {
		t.Fatal("no server.rename_incomplete audit row")
	}

	// Another name while the first rename is unfinished: refused, nothing moves.
	router.onRename = nil
	_, err = s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "waffle"))
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(status.Convert(err).Message(), "The rename to quince is still being finished or undone for you") {
		t.Fatalf("err = %v, want FailedPrecondition 'The rename to quince is still being finished or undone for you'", err)
	}
	if len(router.renames) != 1 {
		t.Fatalf("node renames = %v — a refused retry must not reach the node", router.renames)
	}
	assertHeld(t, s)

	// The same pair again, database reachable: it picks up where it stopped.
	fc.renameErr = nil
	got, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if err != nil {
		t.Fatalf("retry of the same pair: %v", err)
	}
	if got.Id != "quince" {
		t.Fatalf("retry response id = %s", got.Id)
	}
	if len(router.renames) != 2 || router.renames[1] != "eu-5:maple->quince" {
		t.Fatalf("node renames = %v — the retry resumes the (idempotent) node step", router.renames)
	}
	assertReleased(t, s)
}

// Ruling R5: the commit call errored but the database shows it landed — the
// cache is re-keyed from the database (AdoptRename), the node is NOT reversed,
// and the rename finishes as a success.
func TestRenameServerCommitLandedDespiteError(t *testing.T) {
	s, router, dns := renameService(t, nil)
	names := s.names.(*fakeNames)
	fc := s.cache.(*fakeCache)
	fc.renameErr = errors.New("commit: connection reset by peer")
	fc.renameLands = true
	router.onRename = func() {
		names.setName("quince", "quince", "primary")
		names.setName("maple", "quince", "hold")
	}

	got, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	if got.Id != "quince" {
		t.Fatalf("response id = %s, want quince", got.Id)
	}
	if len(fc.adopted) != 1 || fc.adopted[0] != "maple->quince" {
		t.Fatalf("AdoptRename calls = %v", fc.adopted)
	}
	if len(router.renames) != 1 {
		t.Fatalf("node renames = %v — a landed commit must not be reversed on the node", router.renames)
	}
	if dns.Records["quince.truetick.gg"] != "203.0.113.50" {
		t.Fatalf("new primary record missing: %+v", dns.Records)
	}
	if !renameAudited(s, "quince", auditActionRename) {
		t.Fatal("no server.rename audit row")
	}
	assertReleased(t, s)
}

// The commit re-read must prove the commit was THIS rename, not merely that
// the new name is somebody's primary: a CreateServer that won the name race
// also makes "quince" the primary of a server called quince. Adopting that
// row would hand the caller another account's server and leave their own
// node renamed under a database that still says maple. The signature of
// our commit is the OLD name held by the new id.
func TestRenameServerNameWonByAnotherServerIsNotAdopted(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	fc := s.cache.(*fakeCache)
	fc.renameErr = errors.New("commit: connection reset by peer")
	router.onRename = func() {
		names.setName("quince", "quince", "primary") // somebody else's new server
		names.setName("maple", "maple", "primary")
	}
	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if status.Code(err) != codes.Internal || !strings.Contains(status.Convert(err).Message(), "nothing changed") {
		t.Fatalf("err = %v, want the rolled-back failure", err)
	}
	if len(fc.adopted) != 0 {
		t.Fatalf("AdoptRename calls = %v — another server's row was adopted", fc.adopted)
	}
	if len(router.renames) != 2 || router.renames[1] != reverseCall {
		t.Fatalf("node renames = %v — the node must be reversed", router.renames)
	}
	assertRenameUntouched(t, s)
	assertReleased(t, s)
}

// A retry of a held rename whose commit had in fact landed: the row now lives
// under the new id, so ownServer(old) no longer finds it. The retry must still
// finish (adopt, DNS, audit, release) rather than answer NotFound and leave
// the renamed server frozen — and a stranger must not get past ownership.
func TestRenameServerRetryAfterALandedCommitFinishesIt(t *testing.T) {
	s, router, dns := renameService(t, nil)
	names := s.names.(*fakeNames)
	fc := s.cache.(*fakeCache)
	fc.renameErr = errors.New("commit: connection reset by peer")
	fc.renameLands = true
	router.onRename = func() {
		names.setName("quince", "quince", "primary")
		names.setName("maple", "quince", "hold")
		names.failLookups(3)
	}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); status.Code(err) != codes.Internal {
		t.Fatalf("first attempt: err = %v, want the held Internal", err)
	}
	assertHeld(t, s)
	router.onRename = nil

	if _, err := s.RenameServer(ownerCtx("acc-2"), renameReq("maple", "quince")); status.Code(err) != codes.NotFound {
		t.Fatalf("stranger retry: err = %v, want NotFound", err)
	}
	assertHeld(t, s)

	got, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if err != nil {
		t.Fatalf("owner retry: %v", err)
	}
	if got.Id != "quince" {
		t.Fatalf("response id = %s", got.Id)
	}
	if len(fc.adopted) != 1 || fc.adopted[0] != "maple->quince" {
		t.Fatalf("AdoptRename calls = %v", fc.adopted)
	}
	if len(router.renames) != 1 {
		t.Fatalf("node renames = %v — a landed commit needs no second node step", router.renames)
	}
	if dns.Records["quince.truetick.gg"] != "203.0.113.50" {
		t.Fatalf("new primary record missing: %+v", dns.Records)
	}
	assertReleased(t, s)
}

// Two retries of the same held rename must not run at once: the second is
// refused while the first holds the stuck record, so neither can End a latch
// the other still needs.
func TestRenameServerConcurrentRetryOfAHeldRenameIsRefused(t *testing.T) {
	s, router, _ := renameService(t, nil)
	router.renameErrs = []error{errors.New("agent unreachable"), errors.New("agent unreachable")}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); status.Code(err) != codes.Internal {
		t.Fatalf("first attempt: err = %v", err)
	}
	assertHeld(t, s)

	var nested error
	router.onRename = func() {
		router.onRename = nil
		_, nested = s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if status.Code(nested) != codes.FailedPrecondition || !strings.Contains(status.Convert(nested).Message(), "being moved or renamed right now") {
		t.Fatalf("concurrent retry: err = %v, want FailedPrecondition 'being moved or renamed right now'", nested)
	}
	assertReleased(t, s)
}

// The latch is the move tracker: a move in flight refuses the rename, and a
// target name mid-operation refuses it without leaking the old id's latch.
func TestRenameServerLatch(t *testing.T) {
	t.Run("a move in flight", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		s.renameLatch.Begin("maple")
		_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("err = %v, want FailedPrecondition", err)
		}
		if len(router.renames) != 0 || latchHeld(s, "quince") {
			t.Fatalf("node renames = %v, quince latched = %v", router.renames, latchHeld(s, "quince"))
		}
	})
	t.Run("the target name mid-operation", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		s.renameLatch.Begin("quince")
		_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
		// M5 (final review): no "try again in a minute" — a held rename INTO
		// that name may be finished by the settler, and then retrying loses.
		if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != "That name is in use by another operation right now. Pick a different name." {
			t.Fatalf("err = %v, want FailedPrecondition with the pick-another-name refusal", err)
		}
		if len(router.renames) != 0 {
			t.Fatalf("node renames = %v", router.renames)
		}
		if latchHeld(s, "maple") {
			t.Fatal("the old id's latch leaked after the target's Begin failed")
		}
	})
}

// Every node call gets its own bounded budget — the local leg (na-1) has no
// timeout of its own, and a wedged dockerd must not hold both locks and the
// latch forever — and none inherits the request's cancellation. The reverse
// gets a FRESH budget: a forward that failed by running out of time must not
// hand the reverse an already-expired context.
func TestRenameServerNodeCallsAreBoundedAndDetached(t *testing.T) {
	s, router, _ := renameService(t, nil)
	s.cache.(*fakeCache).renameErr = errors.New("db down") // forward, then reverse
	ctx, cancel := context.WithCancel(ownerCtx("acc-1"))
	router.onRename = cancel
	_, _ = s.RenameServer(ctx, renameReq("maple", "quince"))
	if len(router.renameCtxs) != 2 {
		t.Fatalf("node calls = %v", router.renames)
	}
	for i, c := range router.renameCtxs {
		if !c.hasDeadline {
			t.Fatalf("node call %d (%s) has no deadline", i, router.renames[i])
		}
		if left := time.Until(c.deadline); left > renameNodeStepTimeout || left < renameNodeStepTimeout-time.Minute {
			t.Fatalf("node call %d budget = %v, want about %v", i, left, renameNodeStepTimeout)
		}
		if c.err != nil {
			t.Fatalf("node call %d ran on a cancelled context: %v", i, c.err)
		}
	}
	if router.renameCtxs[1].deadline.Before(router.renameCtxs[0].deadline) {
		t.Fatal("the reverse reused the forward's budget instead of a fresh one")
	}
}

// Both ids' controller locks are taken, in sorted order (a concurrent reverse
// rename cannot deadlock against this one).
func TestRenameServerTakesBothLocksSorted(t *testing.T) {
	s, _, _ := renameService(t, nil)
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "alpha")); err != nil {
		t.Fatal(err)
	}
	locked := s.ctl.(*fakeCtl).locked
	if len(locked) != 2 || locked[0] != "alpha" || locked[1] != "maple" {
		t.Fatalf("locks taken = %v, want [alpha maple]", locked)
	}
}

func TestRenameServerWhoMayRename(t *testing.T) {
	recent := time.Now().Add(-time.Hour)
	t.Run("a member who is not an owner", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		s.members.(*fakeMembers).roles = map[string]map[string]string{"acc-1": {"u-mem": "member"}}
		_, err := s.RenameServer(userCtx("acc-1", "u-mem"), renameReq("maple", "quince"))
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("err = %v, want PermissionDenied", err)
		}
		if len(router.renames) != 0 {
			t.Fatal("reached the node")
		}
	})
	t.Run("staff (read-only)", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		s.members.(*fakeMembers).userSecurityData["u-staff"] = fakeUserSecurity{role: "staff"}
		_, err := s.RenameServer(userCtx("acc-1", "u-staff"), renameReq("maple", "quince"))
		if err == nil || len(router.renames) != 0 {
			t.Fatalf("staff renamed a server: err = %v, node renames = %v", err, router.renames)
		}
	})
	t.Run("a platform admin, flag off, within the cooldown", func(t *testing.T) {
		s, _, _ := renameService(t, func(srv *store.Server) { srv.RenamedAt = &recent })
		s.SetServerRenameOwnerEnabled(false)
		got, err := s.RenameServer(userCtx("acc-1", adminUserOf(adminAcct)), renameReq("maple", "quince"))
		if err != nil {
			t.Fatalf("admin rename: %v", err)
		}
		if got.Id != "quince" {
			t.Fatalf("response id = %s", got.Id)
		}
	})
}

// The namespace pre-check: another server's hold refuses even once expired
// (only the sweep frees it); the server's own hold may be taken back.
func TestRenameServerNamePrecheck(t *testing.T) {
	t.Run("another server's hold", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		s.names.(*fakeNames).setName("quince", "someone-else", "hold")
		_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
		if status.Code(err) != codes.AlreadyExists {
			t.Fatalf("err = %v, want AlreadyExists", err)
		}
		if len(router.renames) != 0 {
			t.Fatal("reached the node")
		}
		assertReleased(t, s)
	})
	t.Run("another server's primary", func(t *testing.T) {
		s, router, _ := renameService(t, nil)
		s.names.(*fakeNames).setName("quince", "quince", "primary")
		_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
		if status.Code(err) != codes.AlreadyExists || len(router.renames) != 0 {
			t.Fatalf("err = %v, node renames = %v", err, router.renames)
		}
	})
	t.Run("its own hold", func(t *testing.T) {
		s, _, _ := renameService(t, func(srv *store.Server) {
			srv.HostnameAliases = []string{"quince.truetick.gg"}
		})
		s.names.(*fakeNames).setName("quince", "maple", "hold")
		if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
			t.Fatalf("return into its own hold: %v", err)
		}
		srv, _ := s.cache.GetServer(context.Background(), "quince")
		if len(srv.HostnameAliases) != 1 || srv.HostnameAliases[0] != "maple.truetick.gg" {
			t.Fatalf("aliases = %v, want only the name it left", srv.HostnameAliases)
		}
	})
}

// The owner's audit feed must not carry the node detail a refusal or an
// incomplete rename records for the operator (node ids, host paths).
func TestRenameServerOwnerAuditHidesNodeDetail(t *testing.T) {
	s, router, _ := renameService(t, nil)
	router.renameErrs = []error{
		fmt.Errorf("%w: both /srv/mchost/data/maple and /srv/mchost/data/quince exist", lifecycle.ErrRenameConflict),
		nil,
	}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err == nil {
		t.Fatal("want the conflict refusal")
	}
	router.renames, router.renameErrs = nil, []error{errors.New("eu-5 unreachable"), errors.New("eu-5 unreachable")}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err == nil {
		t.Fatal("want the incomplete failure")
	}
	list, err := s.ListServerAudit(ownerCtx("acc-1"), &pb.ListServerAuditRequest{Id: "maple"})
	if err != nil {
		t.Fatal(err)
	}
	var sawRefused, sawIncomplete bool
	for _, e := range list.Entries {
		if strings.Contains(e.Detail, "eu-5") || strings.Contains(e.Detail, "/srv") {
			t.Fatalf("owner audit entry %q leaks node detail: %q", e.Action, e.Detail)
		}
		sawRefused = sawRefused || e.Action == auditActionRenameRefused
		sawIncomplete = sawIncomplete || e.Action == auditActionRenameIncomplete
	}
	if !sawRefused || !sawIncomplete {
		t.Fatalf("owner feed = %+v — both outcomes must still be visible", list.Entries)
	}
}

func TestValidLabel(t *testing.T) {
	for label, want := range map[string]bool{
		"quince": true, "a": true, "a1-b2": true, strings.Repeat("a", 63): true,
		"": false, "-a": false, "a-": false, "Pan": false, "a_b": false, "a.b": false, strings.Repeat("a", 64): false,
	} {
		if got := ValidLabel(label); got != want {
			t.Errorf("ValidLabel(%q) = %v, want %v", label, got, want)
		}
	}
}

// Task 16 fix I3: a name held by an unfinished rename is not free to create —
// the new server's files would land in the directory of the held world.
func TestCreateServerRefusesALatchedName(t *testing.T) {
	s, router, _ := renameService(t, nil)
	router.renameErrs = []error{errors.New("agent unreachable"), errors.New("agent unreachable")}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); status.Code(err) != codes.Internal {
		t.Fatalf("setup: want a held rename, got %v", err)
	}
	assertHeld(t, s)

	create := func(id string) error {
		_, err := s.CreateServer(ownerCtx("acc-1"), &pb.CreateServerRequest{Id: id, AccountId: "acc-1", RamMb: 2048, Region: "eu"})
		return err
	}
	err := create("quince")
	if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != "That name is in use by another operation right now. Pick a different name." {
		t.Fatalf("CreateServer(quince) = %v, want the latched-name refusal", err)
	}
	if _, ok := s.cache.GetServer(context.Background(), "quince"); ok {
		t.Fatal("a server row was inserted under the latched name")
	}
	if router.provisioned != "" {
		t.Fatalf("Provision ran for %q", router.provisioned)
	}
	// The same request for a free name gets through (the refusal above is the
	// latch, not some earlier gate).
	if err := create("waffle"); err != nil {
		t.Fatalf("CreateServer(waffle): %v", err)
	}
	if router.provisioned != "waffle" {
		t.Fatalf("provisioned = %q, want waffle", router.provisioned)
	}
}

// Task 16 fix I4: before the namespace is re-read to settle an errored commit,
// a blocking read waits out any rename transaction still holding the row — a
// cancelled COMMIT can land after a plain read — for BOTH ids (the row carries
// either), each on a bounded context.
func TestRenameServerSettlesTheRowBeforeReadingTheOutcome(t *testing.T) {
	s, _, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	s.cache.(*fakeCache).renameErr = errors.New("commit: context deadline exceeded")
	_, _ = s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))

	want := []string{"lookup:quince", "settle:maple", "settle:quince", "lookup:quince"}
	if len(names.events) < len(want) {
		t.Fatalf("name store calls = %v, want them to start %v", names.events, want)
	}
	for i, w := range want {
		if names.events[i] != w {
			t.Fatalf("name store calls = %v, want them to start %v (pre-check, then settle both ids, then the re-read)", names.events, want)
		}
	}
	for i, has := range names.settleCtxs {
		if !has {
			t.Fatalf("settle call %d ran without a deadline", i)
		}
	}
}

// A settle read that cannot finish (the row stays locked past its bound) is a
// failed attempt like an unreadable lookup: 3 of them leave the rename held.
func TestRenameServerUnsettledRowIsAnUnknownOutcome(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	s.cache.(*fakeCache).renameErr = errors.New("commit: context deadline exceeded")
	router.onRename = func() { names.settleErrs = 3 }
	_, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince"))
	if status.Code(err) != codes.Internal || !strings.Contains(status.Convert(err).Message(), "stopped half-way") {
		t.Fatalf("err = %v, want the held Internal", err)
	}
	if len(names.lookups) != 1 {
		t.Fatalf("lookups = %v — no re-read may run on an unsettled row", names.lookups)
	}
	assertHeld(t, s)
}

// The commit, the adopt and the read-back each run on their own bounded
// context: a wedged database must not hold both controller locks and the
// latch forever.
func TestRenameServerBoundsTheCommitTheAdoptAndTheReadBack(t *testing.T) {
	s, router, _ := renameService(t, nil)
	names := s.names.(*fakeNames)
	fc := s.cache.(*fakeCache)
	fc.renameErr = errors.New("commit: connection reset by peer")
	fc.renameLands = true
	router.onRename = func() {
		names.setName("quince", "quince", "primary")
		names.setName("maple", "quince", "hold")
	}
	budgets := map[string]time.Duration{}
	fc.onCtx = func(op, id string, ctx context.Context) {
		if id != "quince" {
			return
		}
		dl, ok := ctx.Deadline()
		if !ok {
			budgets[op] = -1
			return
		}
		budgets[op] = time.Until(dl) // "get" keeps the last one: the read-back
	}
	if _, err := s.RenameServer(ownerCtx("acc-1"), renameReq("maple", "quince")); err != nil {
		t.Fatalf("RenameServer: %v", err)
	}
	for _, op := range []string{"rename", "adopt", "get"} {
		b, ok := budgets[op]
		if !ok {
			t.Fatalf("no %s call seen (budgets %v)", op, budgets)
		}
		if b < renameCommitTimeout-10*time.Second || b > renameCommitTimeout {
			t.Fatalf("%s budget = %v, want about %v (budgets %v)", op, b, renameCommitTimeout, budgets)
		}
	}
}

// --- Task 17: LookupServerName, next_rename_at, previous_names -------------

type lookupNames struct {
	fakeNames
	owner, kind string
	exp         time.Time
}

func (l *lookupNames) LookupName(context.Context, string) (string, string, time.Time, error) {
	return l.owner, l.kind, l.exp, nil
}

func TestLookupServerName(t *testing.T) {
	s, _, _ := renameService(t, nil) // "maple" belongs to acc-1
	future := time.Now().Add(time.Hour)
	cases := []struct {
		name, owner, kind, caller string
		wantAvail                 bool
		wantReason, wantRedirect  string
	}{
		{"free", "", "", "acc-1", true, "", ""},
		{"Bad_Name", "", "", "acc-1", false, "invalid", ""},
		{"www", "", "", "acc-1", false, "reserved", ""},
		// files.ValidateServerID refuses "cluster" too (na-1's cluster certs
		// live in <dataRoot>/cluster), but the name itself is a well-formed
		// label: the answer is "reserved" (2026-09-23 review of B08, M4).
		{"cluster", "", "", "acc-1", false, "reserved", ""},
		{"taken", "someone", "primary", "acc-1", false, "taken", ""},
		{"oldname", "maple", "hold", "acc-1", false, "held", "maple"},
		{"oldname", "maple", "hold", "acc-2", false, "taken", ""}, // outsiders learn only "taken" (spec §8, final review M5)
	}
	for _, c := range cases {
		s.SetNameStore(&lookupNames{owner: c.owner, kind: c.kind, exp: future})
		got, err := s.LookupServerName(ownerCtx(c.caller), &pb.LookupServerNameRequest{Name: c.name})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.Available != c.wantAvail || got.Reason != c.wantReason || got.RedirectId != c.wantRedirect {
			t.Errorf("%s as %s = %+v, want avail=%v reason=%q redirect=%q", c.name, c.caller, got, c.wantAvail, c.wantReason, c.wantRedirect)
		}
	}
}

func TestGetServerShowsNextRenameAndPreviousNames(t *testing.T) {
	recent := time.Now().Add(-time.Hour)
	s, _, _ := renameService(t, func(srv *store.Server) { srv.RenamedAt = &recent })
	s.SetNameStore(&holdsNames{holds: []store.NameHold{{Name: "older", ServerID: "maple", ExpiresAt: recent.Add(nameHoldDuration)}}})
	got, err := s.GetServer(ownerCtx("acc-1"), &pb.GetServerRequest{Id: "maple"})
	if err != nil {
		t.Fatal(err)
	}
	if want := recent.Add(renameCooldown).UTC().Format(time.RFC3339); got.NextRenameAt != want {
		t.Fatalf("next_rename_at = %q, want %q", got.NextRenameAt, want)
	}
	if len(got.PreviousNames) != 1 || got.PreviousNames[0].Name != "older" {
		t.Fatalf("previous_names = %+v", got.PreviousNames)
	}
	hold, err := time.Parse(time.RFC3339, got.RenameHoldUntil)
	if err != nil || hold.Sub(time.Now()) < nameHoldDuration-time.Minute {
		t.Fatalf("rename_hold_until = %q, want ~now+%v", got.RenameHoldUntil, nameHoldDuration)
	}
	if _, err := time.Parse(time.RFC3339, got.RenameNextIfNow); err != nil {
		t.Fatalf("rename_next_if_now = %q: %v", got.RenameNextIfNow, err)
	}
}

type holdsNames struct {
	fakeNames
	holds []store.NameHold
}

func (h *holdsNames) ListLiveNameHolds(context.Context, string) ([]store.NameHold, error) {
	return h.holds, nil
}
