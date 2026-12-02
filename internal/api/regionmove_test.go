package api

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeRegionMoveStore is a minimal RegionMoveStore for ChangeServerRegion
// tests: records which server ids had MarkServerRegionChanged called.
// Mutex-guarded because runRegionChange calls it from the background
// goroutine ChangeServerRegion spawns, concurrently with the test's own
// polling read (mirrors fakeCache's mu, service_test.go).
type fakeRegionMoveStore struct {
	mu      sync.Mutex
	stamped map[string]bool
}

func (f *fakeRegionMoveStore) MarkServerRegionChanged(_ context.Context, serverID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stamped == nil {
		f.stamped = map[string]bool{}
	}
	f.stamped[serverID] = true
	return nil
}

func (f *fakeRegionMoveStore) isStamped(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stamped[id]
}

// regionMoveStoreOf returns the *fakeRegionMoveStore newTestService wired,
// for tests that need to assert on the cooldown stamp (white-box, mirrors
// routerOf/auditOf in admin_migrate_test.go — this file is `package api`).
func regionMoveStoreOf(t *testing.T, s *Service) *fakeRegionMoveStore {
	t.Helper()
	r, ok := s.regionMoveStore.(*fakeRegionMoveStore)
	if !ok {
		t.Fatalf("regionMoveStoreOf: s.regionMoveStore is %T, not *fakeRegionMoveStore", s.regionMoveStore)
	}
	return r
}

// TestListServerMoveRegionsMarksCurrentRegionIneligible proves the list never
// offers a no-op: the server's own region is present (so the panel can show
// where it is) but not selectable, with a reason that says so.
//
// Fix round 1, IMPORTANT 2: asserts the reason's exact CONTENT, not just that
// it is non-empty — a stub that always returns (false, "some reason") for
// every region used to pass this test.
func TestListServerMoveRegionsMarksCurrentRegionIneligible(t *testing.T) {
	s := newTestService(t)
	resp, err := s.ListServerMoveRegions(ownerCtx("acc-1"), &pb.ListServerMoveRegionsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range resp.Regions {
		if r.Region != "na" {
			continue
		}
		found = true
		if r.Eligible {
			t.Fatal("the server's own region must not be offered as a move target")
		}
		if r.Reason != regionMoveAlreadyThere("na") {
			t.Fatalf("na reason = %q, want the current-region reason specifically (%q)", r.Reason, regionMoveAlreadyThere("na"))
		}
	}
	if !found {
		t.Fatal("the server's own region must be present in the list")
	}
}

// TestListServerMoveRegionsRefusesForeignAccount proves the read is
// account-scoped like every other id-operation: a caller from another tenant
// gets NotFound, not a list.
func TestListServerMoveRegionsRefusesForeignAccount(t *testing.T) {
	s := newTestService(t)
	_, err := s.ListServerMoveRegions(ownerCtx("acc-other"), &pb.ListServerMoveRegionsRequest{Id: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("want NotFound for a foreign caller, got %v", err)
	}
}

// TestListServerMoveRegionsNamesTheBlocker proves a refusal carries the reason
// the owner needs, not a bare false: a server in a network cannot move at all,
// and the panel has to be able to say why instead of rendering a dead control.
//
// Fix round 1, IMPORTANT 2: for every region OTHER than the server's own, the
// reason must specifically name the network blocker — not merely be
// non-empty. The current region is skipped here because it is refused for
// its OWN, different reason (TestListServerMoveRegionsMarksCurrentRegionIneligible
// covers that one) regardless of any blocker.
func TestListServerMoveRegionsNamesTheBlocker(t *testing.T) {
	s := newTestService(t)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.NetworkID = "net-1" })

	resp, err := s.ListServerMoveRegions(ownerCtx("acc-1"), &pb.ListServerMoveRegionsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	var checkedForeign bool
	for _, r := range resp.Regions {
		if r.Eligible {
			t.Fatalf("region %s offered for a server that cannot move at all", r.Region)
		}
		if r.Reason == "" {
			t.Fatalf("region %s refused with no reason", r.Region)
		}
		if r.Region == "na" {
			continue
		}
		if !strings.Contains(r.Reason, "member of a server network") {
			t.Fatalf("region %s reason = %q, want it to name the network blocker specifically", r.Region, r.Reason)
		}
		checkedForeign = true
	}
	if !checkedForeign {
		t.Fatal("fixture must offer at least one non-current region to prove the blocker's reason content")
	}
}

// TestListServerMoveRegionsOffersAnEligibleRegion is fix round 1, IMPORTANT
// 2's second half: a genuine happy-path assertion. Without one, a regression
// that refuses every region unconditionally passes the whole suite silently
// — the other tests only ever exercise refusals. eu is the default fixture's
// only real candidate for s1 (na is s1's own region, always refused).
func TestListServerMoveRegionsOffersAnEligibleRegion(t *testing.T) {
	s := newTestService(t)
	resp, err := s.ListServerMoveRegions(ownerCtx("acc-1"), &pb.ListServerMoveRegionsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range resp.Regions {
		if r.Region != "eu" {
			continue
		}
		found = true
		if !r.Eligible {
			t.Fatalf("eu should be eligible for s1 in the default fixture, got reason %q", r.Reason)
		}
		if r.Reason != "" {
			t.Fatalf("an eligible region must carry no reason, got %q", r.Reason)
		}
	}
	if !found {
		t.Fatal("eu region missing from the response")
	}
}

// TestListServerMoveRegionsRefusesWhileAlreadyMoving is fix round 1, CRITICAL
// 1: a region change holds State == "hibernated" for the whole copy, so
// without consulting s.moves.Moving every gate below the hibernated check
// reads a server that looks idle, and this list would keep offering other
// regions as eligible for as long as the move already in flight takes.
// Mirrors TestOwnerMoveTargetSilentWhileMoving's fixture shape
// (ownermove_test.go): reusing fakeMoveWatcher from that file, same package.
func TestListServerMoveRegionsRefusesWhileAlreadyMoving(t *testing.T) {
	s := newTestService(t)
	s.SetMoveWatcher(fakeMoveWatcher{"s1": true})

	resp, err := s.ListServerMoveRegions(ownerCtx("acc-1"), &pb.ListServerMoveRegionsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range resp.Regions {
		if r.Region == "na" {
			continue // current region is refused for its own reason regardless of the latch
		}
		if r.Eligible {
			t.Fatalf("region %s offered while a move is already in flight", r.Region)
		}
		if !strings.Contains(r.Reason, "already moving") {
			t.Fatalf("region %s reason = %q, want it to name the in-flight move", r.Region, r.Reason)
		}
	}
}

// TestListServerMoveRegionsKeepsCurrentRegionWhenItsLastNodeIsInactive is fix
// round 1, IMPORTANT 3: SetNodeRegistry indexes nodeRegistry by ACTIVE nodes
// only, so a region whose last active node just dropped out (cordoned here)
// is not a key in nodeRegistry at all — while regionForNode still resolves
// it from nodeByID, which is not so filtered. s1 still lives on na-1, so
// "na" must still appear in the response, ineligible, with the current-region
// reason — never silently missing.
func TestListServerMoveRegionsKeepsCurrentRegionWhenItsLastNodeIsInactive(t *testing.T) {
	s := newTestService(t)
	s.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "cordoned"}, // s1's own node, now inactive
		{ID: "eu-1", Region: "eu", State: "active"},
		{ID: "eu-2", Region: "eu", State: "active"},
	})

	resp, err := s.ListServerMoveRegions(ownerCtx("acc-1"), &pb.ListServerMoveRegionsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range resp.Regions {
		if r.Region != "na" {
			continue
		}
		found = true
		if r.Eligible {
			t.Fatal("the current region must not be eligible even though its last node is inactive")
		}
		if r.Reason != regionMoveAlreadyThere("na") {
			t.Fatalf("na reason = %q, want the current-region reason (%q)", r.Reason, regionMoveAlreadyThere("na"))
		}
	}
	if !found {
		t.Fatal("the current region must still be present in the response when its last active node drops out")
	}
}

// TestListServerMoveRegionsCooldownReasonHasNoSecondsComponent is fix round
// 1, finding 4 (the coordinator's ruling, overriding the brief's raw
// fmt.Sprintf("%s", left)): the cooldown reason must read as a sentence a
// person wrote, not Go's default Duration format ("23h45m0s"). Regex rather
// than a hardcoded value because the exact remaining minute is a live
// measurement and this test cannot control the clock down to the
// millisecond.
func TestListServerMoveRegionsCooldownReasonHasNoSecondsComponent(t *testing.T) {
	s := newTestService(t)
	changedAt := time.Now().Add(-1 * time.Hour) // ~23h left on the 24h cooldown
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.RegionChangedAt = &changedAt })

	resp, err := s.ListServerMoveRegions(ownerCtx("acc-1"), &pb.ListServerMoveRegionsRequest{Id: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	want := regexp.MustCompile(`^this server changed region recently. You can change it again in (\d+h( \d+m)?|\d+m)$`)
	for _, r := range resp.Regions {
		if r.Region != "eu" {
			continue
		}
		if r.Eligible {
			t.Fatal("eu must be refused during the region-change cooldown")
		}
		if !want.MatchString(r.Reason) {
			t.Fatalf("reason = %q, want a human-formatted duration (no seconds, no trailing zero unit)", r.Reason)
		}
	}
}

// TestMoveCooldownMessageFormatsForAPerson is a direct, non-flaky check of
// moveCooldownMessage's formatting and rounding rules (fix round 1, finding
// 4): hours+minutes only, no zero-unit padding, and always rounds UP to the
// next whole minute so the message never promises the control unlocks sooner
// than it actually will (30s left must read "1m", never the dishonest "0m").
func TestMoveCooldownMessageFormatsForAPerson(t *testing.T) {
	cases := []struct {
		left time.Duration
		want string
	}{
		{23*time.Hour + 45*time.Minute, "23h 45m"},
		{2 * time.Hour, "2h"},
		{59 * time.Minute, "59m"},
		{90 * time.Second, "2m"}, // ceils up from 1m30s
		{30 * time.Second, "1m"}, // ceils up from under a minute — never "0m"
	}
	for _, c := range cases {
		if got := moveCooldownMessage(c.left); got != c.want {
			t.Errorf("moveCooldownMessage(%s) = %q, want %q", c.left, got, c.want)
		}
	}
}

// TestChangeServerRegionRefusesRunningServer is decision #2 of ADR-0079 in a
// test: we never kick players off to move their server. The refusal must
// come BEFORE anything is touched — proven here by wiring a real Mover and
// asserting it is never invoked, not merely by checking the error code.
func TestChangeServerRegionRefusesRunningServer(t *testing.T) {
	s := newTestService(t)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.State = "running" })
	var moverCalled bool
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		moverCalled = true
		return nil
	}))

	_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition for a running server, got %v", err)
	}
	if moverCalled {
		t.Fatal("a running server must never reach the mover")
	}
}

// TestChangeServerRegionRefusesWithinCooldown pins the 24h policy and, with
// the test below it, that it is a SEPARATE policy from the rescue move's
// hour (ownerMoveCooldown).
func TestChangeServerRegionRefusesWithinCooldown(t *testing.T) {
	s := newTestService(t)
	recent := time.Now().Add(-2 * time.Hour)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.RegionChangedAt = &recent })

	_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("want FailedPrecondition inside the 24h cooldown, got %v", err)
	}
}

// TestChangeServerRegionIgnoresNodeMoveCooldown proves the two cooldowns are
// independent: a server that took a rescue move to another machine an hour
// ago may still change region — sharing one column would have made each
// lock out the other.
func TestChangeServerRegionIgnoresNodeMoveCooldown(t *testing.T) {
	s := newTestService(t)
	recent := time.Now().Add(-10 * time.Minute)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.NodeMovedAt = &recent })
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))

	if _, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"}); err != nil {
		t.Fatalf("node_moved_at must not gate a region change: %v", err)
	}
}

// TestChangeServerRegionRequiresOwnerRank proves the gate is the OWNER rank,
// not ownServer's "limited" floor: a member who may start and stop a server
// may not decide where in the world it lives. Mirrors
// TestAddServerDomainRefusesPlainMember (domains_test.go) — a real per-user
// "member" role, not ownerCtx's actor-kind=account fast path, which would
// bypass the role lookup entirely (see ownerCtx's own doc comment).
func TestChangeServerRegionRequiresOwnerRank(t *testing.T) {
	s := newTestService(t)
	fm := s.members.(*fakeMembers)
	fm.roles = map[string]map[string]string{"acc-1": {"mem-1": "member"}}

	// An INVALID body on purpose (spec 9 / whole-branch review, MINOR 7):
	// "not-a-region" is not a region this fleet has, so a request that reaches
	// validation cannot come back PermissionDenied. Getting 403 anyway is what
	// proves the rank gate runs BEFORE the body is looked at — with a valid
	// region, the test passes just as happily against an implementation that
	// checks the rank last, and pins nothing about ordering (the ADR-0078
	// instrument).
	_, err := s.ChangeServerRegion(userCtx("acc-1", "mem-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "not-a-region"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied for a non-owner, got %v", err)
	}
	// ...and the body really is invalid, so the 403 above cannot be explained
	// away as the request having passed validation. The owner gets the
	// validation refusal the member never reached.
	_, ownerErr := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "not-a-region"})
	if status.Code(ownerErr) != codes.FailedPrecondition {
		t.Fatalf("the owner must reach validation and be refused there, got %v", ownerErr)
	}
}

// TestChangeServerRegionRefusesSameRegion keeps the caller's own input error
// out of the mover, which would refuse it as a self-move with a generic
// Internal (the same reasoning MigrateServer's same-node check uses).
func TestChangeServerRegionRefusesSameRegion(t *testing.T) {
	s := newTestService(t)
	_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "na"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("want InvalidArgument for the server's own region, got %v", err)
	}
}

// TestChangeServerRegionMovesToTheNamedRegion is the happy path: the mover
// is called with a target INSIDE the requested region, and the cooldown is
// stamped once the background pipeline completes.
func TestChangeServerRegionMovesToTheNamedRegion(t *testing.T) {
	s := newTestService(t)
	moves := make(chan string, 1)
	s.SetMover(moverFunc(func(_ context.Context, id, from, to string) error {
		moves <- to
		return nil
	}))

	if _, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"}); err != nil {
		t.Fatal(err)
	}
	select {
	case to := <-moves:
		if to != "eu-1" {
			t.Fatalf("moved to %q, want a node in eu", to)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the background move never ran")
	}
	waitFor(t, 2*time.Second, func() bool { return regionMoveStoreOf(t, s).isStamped("s1") })
}

// --- Task 10: notifyRegionDeparture wakes the OLD region's free waitlist ---

// wireFreeWaitlistObserver wires a waitlist store with one un-notified entry
// for account "acc-2" (joined for fromRegion — the entry's own region plays
// no role in who gets picked, notifyNextWaitlisted's selection is a single
// global FIFO across all regions, freeslotnotify.go's doc), plus a mailer and
// a resolvable email address, so a test can observe both WHETHER
// notifyRegionDeparture fired and WHICH region it named. This is the exact
// fixture shape TestDeleteServerFreeServerTriggersNotify /
// TestDeleteServerPaidServerDoesNotNotify use (freeslotnotify_test.go) —
// reused here rather than built as a parallel set of doubles.
func wireFreeWaitlistObserver(t *testing.T, s *Service, fromRegion string) (*fakeWaitlist, *fakeMailer) {
	t.Helper()
	fa, ok := s.auth.(*fakeAuth)
	if !ok {
		t.Fatalf("wireFreeWaitlistObserver: s.auth is %T, not *fakeAuth", s.auth)
	}
	fa.users["waiter@x.com"] = store.User{AccountID: "acc-2", Email: "waiter@x.com"}
	fw := &fakeWaitlist{
		region: map[string]string{"acc-2": fromRegion},
		order:  []string{"acc-2"},
		ids:    map[string]int64{"acc-2": 7},
	}
	s.SetWaitlistStore(fw)
	fm := &fakeMailer{}
	s.mailer = fm
	s.publicBaseURL = "https://truetick.gg"
	return fw, fm
}

// waitForMove polls until the background pipeline's cooldown stamp lands
// (MarkServerRegionChanged) — the same synchronization point
// TestChangeServerRegionMovesToTheNamedRegion already relies on as proof the
// whole runRegionChange body has run.
//
// Task 10 fix round 1: this is NOT a valid proxy for "notifyRegionDeparture
// has run" — the stamp is written BEFORE notifyRegionDeparture is called
// (runRegionChange: stamp, then recordAuditFor, then notifyRegionDeparture),
// so a test asserting on the waitlist/mailer right after this can observe
// the window before the notification happened. go test -race -count=30
// caught exactly that as a flaky TestRegionChangeNotifiesTheOldRegionsWaitlist
// failure. Only use this where the assertion that follows does NOT depend on
// anything notifyRegionDeparture does — TestRegionChangeDoesNotNotifyForPaidServers
// below is safe because notifyRegionDeparture returns immediately for a paid
// plan, never touching the waitlist/mailer fakes at all, so there is nothing
// for those fakes to race on in that test. Anything that needs to observe
// the notification itself must wait on the notification's own fake state
// (fakeWaitlist.notifiedIDsSnapshot, freewaitlist_rpc_test.go), not this stamp.
func waitForMove(t *testing.T, s *Service) {
	t.Helper()
	waitFor(t, 2*time.Second, func() bool { return regionMoveStoreOf(t, s).isStamped("s1") })
}

// TestRegionChangeNotifiesTheOldRegionsWaitlist: a free server leaving a
// region frees an existence slot there, exactly as deleting one does
// (internal/api/service.go, DeleteServer's notifyNextWaitlisted call).
// Without this the next person in the queue keeps waiting on a slot that is
// already open. Pins the DIRECTION: the email must name na (the region s1
// LEFT), never eu (the region it arrived in) — both are in scope at the
// runRegionChange call site, and passing the wrong one would wake the wrong
// queue with no other test catching it.
func TestRegionChangeNotifiesTheOldRegionsWaitlist(t *testing.T) {
	s := newTestService(t)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.Plan = "free" })
	// newTestService's default fixture opts no node into the free tier at
	// all — fine for the metered server the other ChangeServerRegion tests
	// use, but a free-plan server is admitted against the free-pool CORES
	// budget (capacityGateFits, admin_migrate.go) and, since the whole-branch
	// review, against the target region's free EXISTENCE cap
	// (freeExistenceRefusal). Without both, the move is refused long before
	// it can reach notifyRegionDeparture. wireFreeRegionCap wires them
	// consistently — the node ROWS and the router SNAPSHOT agreeing about the
	// free budget, as they do in production — with every eu slot still open.
	wireFreeRegionCap(t, s, 0)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	fw, fm := wireFreeWaitlistObserver(t, s, "na")

	if _, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"}); err != nil {
		t.Fatal(err)
	}
	// Wait on the notification itself, not the cooldown stamp that precedes
	// it (Task 10 fix round 1) — the stamp lands before notifyRegionDeparture
	// even runs, so polling it here can observe the window before the
	// waitlist entry is actually marked notified. notifiedIDsSnapshot is
	// mutex-guarded (freewaitlist_rpc_test.go) so this is also race-free
	// under go test -race against MarkWaitlistNotified's concurrent write.
	waitFor(t, 2*time.Second, func() bool { return len(fw.notifiedIDsSnapshot()) > 0 })

	notified := fw.notifiedIDsSnapshot()
	if len(notified) != 1 || notified[0] != 7 {
		t.Fatalf("notifyCalled = %v, want [7] (the waitlist entry marked notified)", notified)
	}
	// fm.sent is read here WITHOUT its own lock, and that is safe: within
	// notifyNextWaitlisted the mailer.Send call (which appends to fm.sent)
	// happens-before MarkWaitlistNotified's write to notifyCalled, in the
	// SAME background goroutine (program order) — and this goroutine only
	// reaches this line after synchronizing with that write via the
	// notifiedIDsSnapshot lock above, so the happens-before chain (program
	// order -> mutex unlock/lock -> program order) covers fm.sent too.
	if len(fm.sent) != 1 {
		t.Fatalf("sent = %d emails, want 1", len(fm.sent))
	}
	if !strings.Contains(fm.sent[0].body, "opened in NA") {
		t.Fatalf("email body = %q, want it to name NA — the region the server LEFT", fm.sent[0].body)
	}
	if strings.Contains(fm.sent[0].body, "opened in EU") {
		t.Fatalf("email body = %q, must not name EU — the destination region, not the one that just opened a slot", fm.sent[0].body)
	}
}

// TestRegionChangeDoesNotNotifyForPaidServers: the waitlist is a free-tier
// queue. A paid server leaving frees cores, not an existence slot, and
// waking the queue for it would be a message about something that did not
// happen. The waitlist/mailer are wired exactly as in the free-plan test
// above (an entry genuinely waiting, a working mailer) so that if the plan
// gate in notifyRegionDeparture were removed, this test would catch it.
func TestRegionChangeDoesNotNotifyForPaidServers(t *testing.T) {
	s := newTestService(t) // s1 defaults to Plan "metered"
	s.SetMover(moverFunc(func(context.Context, string, string, string) error { return nil }))
	fw, fm := wireFreeWaitlistObserver(t, s, "na")

	if _, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"}); err != nil {
		t.Fatal(err)
	}
	// waitForMove (the stamp) is a safe settle point HERE specifically:
	// notifyRegionDeparture returns immediately for a non-free plan, before
	// ever touching s.waitlist/s.mailer, so unlike the free-plan test above
	// there is no concurrent writer to these fakes to race against — nothing
	// ever calls fw/fm from the background goroutine in this path, only in
	// the positive test above.
	waitForMove(t, s)

	if notified := fw.notifiedIDsSnapshot(); len(notified) != 0 {
		t.Fatalf("notifyCalled = %v, want none — a paid server must not wake the free waitlist", notified)
	}
	if len(fm.sent) != 0 {
		t.Fatalf("sent = %+v, want none — a paid server must not wake the free waitlist", fm.sent)
	}
}

// --- Whole-branch review, CRITICAL 1: the gate must constrain the PICK ------

// regionVerdictFor returns one region's row out of ListServerMoveRegions, so a
// test can assert the READ side's answer for exactly the region the write side
// is about to be asked for.
func regionVerdictFor(t *testing.T, s *Service, id, account, region string) *pb.ServerMoveRegion {
	t.Helper()
	resp, err := s.ListServerMoveRegions(ownerCtx(account), &pb.ListServerMoveRegionsRequest{Id: id})
	if err != nil {
		t.Fatalf("ListServerMoveRegions: %v", err)
	}
	for _, r := range resp.Regions {
		if r.Region == region {
			return r
		}
	}
	t.Fatalf("region %q missing from the response (%+v)", region, resp.Regions)
	return nil
}

// TestRegionChangeNeverPicksAMachineTheGateWouldRefuse is the whole-branch
// review's CRITICAL 1 in a test.
//
// regionCapabilityRefusal answered for the REGION — nil as soon as ONE node in
// it could host the server — and the next statement asked
// pickMigrationTargetIn for a machine, whose only extra predicate checked
// public_ip. Nothing asked whether the machine actually PICKED could build the
// server, and the picker takes the first node in ID order with room.
//
// The fixture is the production shape, not a synthetic one: eu is a
// mixed-capability region (docs/ops/fleet.md — CF_API_KEY mandatory on new EU
// nodes, eu-1 with none), and **eu-1 sorts first**, which is the whole point.
// A test where the capable node sorted first would pass against the bug.
// Provision runs AFTER the node flip, so landing on eu-1 leaves a CurseForge
// server moved, addressed at its new node, and permanently unable to build a
// container.
func TestRegionChangeNeverPicksAMachineTheGateWouldRefuse(t *testing.T) {
	s := newTestService(t)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.ModpackPlatform = "CURSEFORGE" })
	s.setNodeCapabilityForTest(t, "eu-1", false) // sorts FIRST, cannot build CF
	s.setNodeCapabilityForTest(t, "eu-2", true)
	moves := make(chan string, 1)
	s.SetMover(moverFunc(func(_ context.Context, _, _, to string) error {
		moves <- to
		return nil
	}))

	// Read side: eu is offered, because eu-2 genuinely can host this server.
	if v := regionVerdictFor(t, s, "s1", "acc-1", "eu"); !v.Eligible {
		t.Fatalf("eu must stay eligible while eu-2 can host the server, got reason %q", v.Reason)
	}
	// Write side: the machine chosen must be the capable one, never the
	// keyless node that sorts ahead of it.
	if _, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"}); err != nil {
		t.Fatalf("ChangeServerRegion: %v", err)
	}
	select {
	case to := <-moves:
		if to == "eu-1" {
			t.Fatal("moved onto the keyless node — Provision runs after the flip, so this server would arrive with no container")
		}
		if to != "eu-2" {
			t.Fatalf("moved to %q, want eu-2 (the only eu machine that can build a CurseForge spec)", to)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the background move never ran")
	}
}

// TestRegionChangeAgreesWithTheListWhenOnlyTheKeylessNodeHasRoom is the same
// defect seen from the other side: the one machine that CAN build the server
// is full, and the one with room cannot build it. The region has neither a
// usable target nor an honest claim to offer one — and the read side and the
// write side must say so together, because a list that offers a region the RPC
// then refuses is precisely the failure ListServerMoveRegions exists to
// prevent.
//
// Against the old code the list said "eligible" (eu-2 could host) and the RPC
// moved the server onto eu-1 anyway.
func TestRegionChangeAgreesWithTheListWhenOnlyTheKeylessNodeHasRoom(t *testing.T) {
	s := newTestService(t)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.ModpackPlatform = "CURSEFORGE" })
	s.setNodeCapabilityForTest(t, "eu-1", false) // room, but cannot build CF
	// eu-2 is capable AND full — ONE snapshot carrying both facts, because
	// setNodeCapabilityForTest and fullNode each rebuild the node's snapshot
	// from the package default and would silently drop the other's setting.
	capableButFull := routerOf(t, s).capacitySnapshot
	capableButFull.CurseForgeEnabled = true
	capableButFull.RAMUsedMB = capableButFull.RAMUsableMB
	setNodeCapacity(t, s, "eu-2", capableButFull)
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("no eu machine is both capable and free — nothing may reach the pipeline")
		return nil
	}))

	v := regionVerdictFor(t, s, "s1", "acc-1", "eu")
	if v.Eligible {
		t.Fatal("eu must not be offered when its only capable machine is full")
	}
	if v.Reason == "" {
		t.Fatal("an ineligible region must carry a reason")
	}
	_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"})
	if err == nil {
		t.Fatal("the write side must refuse the region the read side just declined")
	}
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want ResourceExhausted (no machine with room), got %v", err)
	}
}

// --- Whole-branch review, IMPORTANT 8: the verdict is memoised -------------

// TestListServerMoveRegionsMemoisesTheVerdict pins the fix for the polled RPC
// storm. Every verdict reaches router.CapacityForNode — a live, uncached
// cluster GetCapacity per candidate node — and this RPC is fetched inside the
// server detail page's Promise.all, which LivePoller re-renders every 4 s per
// open tab. When the target region is full the picker walks every node in it
// before answering "", so an open tab meant several transatlantic round-trips
// fifteen times a minute.
//
// Counting the calls, rather than asserting the response is equal twice, is
// the point: the answer was always right — it was the asking that was the
// defect, and only a counter can see that.
func TestListServerMoveRegionsMemoisesTheVerdict(t *testing.T) {
	s := newTestService(t)
	fr := routerOf(t, s)

	if _, err := s.ListServerMoveRegions(ownerCtx("acc-1"), &pb.ListServerMoveRegionsRequest{Id: "s1"}); err != nil {
		t.Fatal(err)
	}
	first := fr.capacityCalls.Load()
	if first == 0 {
		t.Fatal("the first verdict must actually measure something, or this test proves nothing")
	}
	if _, err := s.ListServerMoveRegions(ownerCtx("acc-1"), &pb.ListServerMoveRegionsRequest{Id: "s1"}); err != nil {
		t.Fatal(err)
	}
	if got := fr.capacityCalls.Load(); got != first {
		t.Fatalf("a second call inside moveSizeTTL made %d more CapacityForNode calls, want 0", got-first)
	}
}

// TestListServerMoveRegionsRetractsOffersImmediatelyWhileMoving is the limit
// the memoisation must respect. Fix round 1's CRITICAL 1: a region change
// holds State == "hibernated" for the whole copy, so a list that keeps
// offering regions during it looks perfectly idle while every click refuses.
// A cached verdict would re-introduce that exact window for a whole TTL —
// this test is what stops the cache from undoing the fix it was added beside.
//
// The first call seeds the cache with "eu is eligible"; the latch then flips,
// and the very next call must already say otherwise.
func TestListServerMoveRegionsRetractsOffersImmediatelyWhileMoving(t *testing.T) {
	s := newTestService(t)
	if v := regionVerdictFor(t, s, "s1", "acc-1", "eu"); !v.Eligible {
		t.Fatalf("fixture must offer eu before the move starts, got %q", v.Reason)
	}

	s.SetMoveWatcher(fakeMoveWatcher{"s1": true})

	v := regionVerdictFor(t, s, "s1", "acc-1", "eu")
	if v.Eligible {
		t.Fatal("a cached verdict must not keep offering a region while a move is in flight")
	}
	if !strings.Contains(v.Reason, "already moving") {
		t.Fatalf("reason = %q, want it to name the in-flight move", v.Reason)
	}
}

// --- Whole-branch review, IMPORTANT 3: the free-tier cap on ARRIVAL --------

// wireFreeRegionCap seeds the eu nodes with a free-tier budget and a count of
// free servers already living on them, so a test can put the region's
// EXISTENCE slots (free_pool_cores x free_existence_factor, migration 0043) in
// a chosen state while leaving its CORES wide open.
//
// With no cpuTiers configured, freeSlotsForNode falls back to 0.5 cores per
// free server, so free_pool_cores 1.0 x factor 1 = 2 existence slots per node,
// 4 across eu. The router snapshot keeps FreePoolCores at 1.0 with nothing
// used, so capacityGateFits' free-core budget always passes — which is the
// whole point: "cores free, existence slots full" is the normal state of a
// healthy free region, and it is exactly the state the old code walked into.
func wireFreeRegionCap(t *testing.T, s *Service, usedPerEUNode int64) {
	t.Helper()
	s.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", State: "active"},
		{ID: "na-2", Region: "na", State: "active"},
		{ID: "na-3", Region: "na", State: "cordoned"},
		{ID: "eu-1", Region: "eu", State: "active", FreePoolCores: 1, FreeExistenceFactor: 1},
		{ID: "eu-2", Region: "eu", State: "active", FreePoolCores: 1, FreeExistenceFactor: 1},
	})
	fb, ok := s.billing.(*fakeBilling)
	if !ok {
		t.Fatalf("wireFreeRegionCap: s.billing is %T, not *fakeBilling", s.billing)
	}
	fb.freeByNode = map[string]int64{"eu-1": usedPerEUNode, "eu-2": usedPerEUNode}
	routerOf(t, s).capacitySnapshot.FreePoolCores = 1 // cores are NOT the constraint here
}

// TestChangeServerRegionRefusesAFullFreeRegion is the whole-branch review's
// IMPORTANT 3. capacityGateFits checks RAM and the free-pool CORES budget and
// never freeExistenceCapForNode — the cap CreateServer enforces,
// GetFreeAvailability publishes and SweepFreeWaitlist sweeps. Because the cap
// is a MULTIPLE of the core budget (sleeping servers cost no cores), a region
// with free cores and no free existence slots is the normal state, and a free
// server could move into it — jumping a waitlist that kept waiting on a slot
// already taken, while /free went on reporting 0 open.
//
// Both sides must say so: the list shows the region ineligible with that
// reason, and the RPC refuses.
func TestChangeServerRegionRefusesAFullFreeRegion(t *testing.T) {
	s := newTestService(t)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.Plan = "free" })
	wireFreeRegionCap(t, s, 2) // 2 of 2 slots used on each eu node — none open
	s.SetMover(moverFunc(func(context.Context, string, string, string) error {
		t.Fatal("a free server must not move into a region with no free slot")
		return nil
	}))

	v := regionVerdictFor(t, s, "s1", "acc-1", "eu")
	if v.Eligible {
		t.Fatal("eu must not be offered to a free server while its free tier is full")
	}
	if !strings.Contains(v.Reason, "free tier in EU is full") {
		t.Fatalf("reason = %q, want it to name the free tier specifically — not the capacity refusal, which would be a fabricated cause", v.Reason)
	}
	_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("want ResourceExhausted for a full free region, got %v", err)
	}
	if !strings.Contains(status.Convert(err).Message(), "free tier in EU is full") {
		t.Fatalf("RPC message = %q, want the same sentence the list showed", status.Convert(err).Message())
	}
}

// TestChangeServerRegionIgnoresTheFreeCapForPaidServers is the other half of
// the ruling: the existence cap is a FREE-tier budget, and refusing a paid
// server against it would be a refusal whose stated reason is not the real
// one. Same region, same full free pool — a metered server moves.
func TestChangeServerRegionIgnoresTheFreeCapForPaidServers(t *testing.T) {
	s := newTestService(t) // s1 defaults to plan "metered"
	wireFreeRegionCap(t, s, 2)
	moves := make(chan string, 1)
	s.SetMover(moverFunc(func(_ context.Context, _, _, to string) error {
		moves <- to
		return nil
	}))

	if v := regionVerdictFor(t, s, "s1", "acc-1", "eu"); !v.Eligible {
		t.Fatalf("a paid server must still be offered eu with the free tier full, got %q", v.Reason)
	}
	if _, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"}); err != nil {
		t.Fatalf("a paid server must not be gated on the free-tier existence cap: %v", err)
	}
	select {
	case <-moves:
	case <-time.After(2 * time.Second):
		t.Fatal("the background move never ran")
	}
}

// TestChangeServerRegionAllowsAFreeRegionWithAnOpenSlot proves the gate is a
// real measurement and not a blanket refusal of free servers: the same fixture
// with one slot still open lets the move through. Without this, a regression
// that refused every free server would pass the test above.
func TestChangeServerRegionAllowsAFreeRegionWithAnOpenSlot(t *testing.T) {
	s := newTestService(t)
	s.setServerForTest(t, "s1", func(srv *store.Server) { srv.Plan = "free" })
	wireFreeRegionCap(t, s, 1) // 1 of 2 used per eu node — two slots open
	moves := make(chan string, 1)
	s.SetMover(moverFunc(func(_ context.Context, _, _, to string) error {
		moves <- to
		return nil
	}))

	if v := regionVerdictFor(t, s, "s1", "acc-1", "eu"); !v.Eligible {
		t.Fatalf("eu has open free slots and must be offered, got %q", v.Reason)
	}
	if _, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"}); err != nil {
		t.Fatalf("ChangeServerRegion: %v", err)
	}
	select {
	case <-moves:
	case <-time.After(2 * time.Second):
		t.Fatal("the background move never ran")
	}
}

// --- Whole-branch review, MINOR 1 and MINOR 4: the copy the owner reads -----

// TestRegionMoveReadAndWriteSpeakOneSentence is MINOR 1. The read side renders
// its reason under a control that will not enable; the write side returns its
// message when a click lands after the fact changed. An owner who presses the
// button the moment it goes stale sees BOTH — and until this branch they were
// worded differently for the same four conditions, which reads as two
// different problems.
//
// Compares the exact strings rather than "both mention stopping", because
// agreement is the property under test.
func TestRegionMoveReadAndWriteSpeakOneSentence(t *testing.T) {
	cases := []struct {
		name   string
		region string
		setup  func(t *testing.T, s *Service)
	}{
		{
			name:   "the server is awake",
			region: "eu",
			setup: func(t *testing.T, s *Service) {
				s.setServerForTest(t, "s1", func(srv *store.Server) { srv.State = "running" })
			},
		},
		{
			name:   "the server is already in that region",
			region: "na",
			setup:  func(t *testing.T, s *Service) {},
		},
		{
			name:   "a move is already in flight",
			region: "eu",
			setup:  func(t *testing.T, s *Service) { s.SetMoveWatcher(fakeMoveWatcher{"s1": true}) },
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newTestService(t)
			c.setup(t, s)

			read := regionVerdictFor(t, s, "s1", "acc-1", c.region).Reason
			_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: c.region})
			if err == nil {
				t.Fatal("the write side must refuse here too, or the two are not answering the same question")
			}
			if write := status.Convert(err).Message(); write != read {
				t.Fatalf("the two sides word one condition differently:\n  under the control: %q\n  in the alert:      %q", read, write)
			}
		})
	}
}

// TestRegionMoveLetsTheInstallBlockerSpeak is MINOR 4. A server that is
// installing (or whose install failed) is not a server anyone can "stop
// first" — there is nothing running to stop. moveBlockerRefusal already owns
// those two states with a sentence that is actually true of them, so the state
// check steps aside for them instead of answering over it.
func TestRegionMoveLetsTheInstallBlockerSpeak(t *testing.T) {
	for _, state := range []string{"installing", "install_failed"} {
		t.Run(state, func(t *testing.T) {
			s := newTestService(t)
			s.setServerForTest(t, "s1", func(srv *store.Server) { srv.State = state })

			read := regionVerdictFor(t, s, "s1", "acc-1", "eu").Reason
			if strings.Contains(read, "stop the server") {
				t.Fatalf("reason = %q: there is nothing to stop on a %s server", read, state)
			}
			if !strings.Contains(read, "mid-install") {
				t.Fatalf("reason = %q, want the install blocker's own sentence", read)
			}
			_, err := s.ChangeServerRegion(ownerCtx("acc-1"), &pb.ChangeServerRegionRequest{Id: "s1", Region: "eu"})
			if msg := status.Convert(err).Message(); msg != read {
				t.Fatalf("write side said %q, read side said %q", msg, read)
			}
		})
	}
}
