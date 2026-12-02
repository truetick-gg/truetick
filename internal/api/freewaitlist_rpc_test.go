package api

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// fakeWaitlist is the in-memory stand-in for the FreeWaitlist port (mirrors
// fakeSpendCap's style). It reproduces just enough of B1's real semantics —
// one entry per account (UNIQUE account_id), 1-based GLOBAL FIFO position
// across regions ordered by insertion (matching the notify order) — for the
// RPC layer's tests, without touching internal/store/freewaitlist.go itself.
//
// ids/nextID/notifiedIDs/claimedAccts back the Task B4 additions
// (OldestUnnotifiedWaitlist/MarkWaitlistNotified/MarkWaitlistClaimed): each
// InsertWaitlist call is assigned an auto-incrementing id (mirroring the real
// store's serial primary key), notifiedIDs tracks which ids have been
// notified, and claimedAccts tracks which accounts have claimed (both make an
// entry ineligible for OldestUnnotifiedWaitlist, matching B1's real query).
//
// mu guards every field below (Task 10 fix round 1): every method call this
// fake sees from the RPC-layer tests below is synchronous, single-goroutine,
// so the lock costs nothing there — but ChangeServerRegion's success path
// (regionmove.go) runs notifyRegionDeparture from a background goroutine
// (go s.runRegionChange(...)), and a region-move test polling this fake's
// state from the TEST goroutine while that background goroutine concurrently
// calls OldestUnnotifiedWaitlist/MarkWaitlistNotified is exactly the shape
// fakeRegionMoveStore's own mutex exists for (regionmove_test.go) — without
// one here, go test -race legitimately flags the unsynchronized access, and
// even without -race a plain read can race ahead of the write and observe a
// stale (pre-notify) value.
type fakeWaitlist struct {
	mu           sync.Mutex
	region       map[string]string // accountID -> region, absent = not on a list
	order        []string          // accountIDs in insertion order (global FIFO; positions are global ranks)
	ids          map[string]int64  // accountID -> assigned waitlist id
	nextID       int64
	notifiedIDs  map[int64]bool // waitlist id -> notified
	claimedAccts map[string]bool
	insertErr    error
	getErr       error
	positionErr  error
	deleteErr    error
	oldestErr    error
	notifyErr    error
	claimErr     error
	insertCalls  int
	deleteCalled []string
	notifyCalled []int64
	claimCalled  []string
}

func (f *fakeWaitlist) InsertWaitlist(_ context.Context, accountID, region string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.insertCalls++
	if f.insertErr != nil {
		return false, f.insertErr
	}
	if f.region == nil {
		f.region = map[string]string{}
	}
	if _, ok := f.region[accountID]; ok {
		if !f.claimedAccts[accountID] {
			return false, nil // still waiting — idempotent no-op
		}
		// Claimed row re-joins as a fresh entry at the back (real query's
		// ON CONFLICT ... DO UPDATE WHERE claimed_at IS NOT NULL).
		delete(f.claimedAccts, accountID)
		delete(f.notifiedIDs, f.ids[accountID])
		for i, a := range f.order {
			if a == accountID {
				f.order = append(f.order[:i], f.order[i+1:]...)
				break
			}
		}
		f.region[accountID] = region
		f.order = append(f.order, accountID)
		return true, nil
	}
	f.region[accountID] = region
	f.order = append(f.order, accountID)
	if f.ids == nil {
		f.ids = map[string]int64{}
	}
	f.nextID++
	f.ids[accountID] = f.nextID
	return true, nil
}

func (f *fakeWaitlist) GetWaitlistByAccount(_ context.Context, accountID string) (*store.WaitlistEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	region, ok := f.region[accountID]
	if !ok {
		return nil, nil
	}
	e := &store.WaitlistEntry{AccountID: accountID, Region: region}
	if f.claimedAccts[accountID] {
		claimed := time.Now()
		e.ClaimedAt = &claimed
	}
	return e, nil
}

func (f *fakeWaitlist) WaitlistPosition(_ context.Context, accountID string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.positionErr != nil {
		return 0, f.positionErr
	}
	if _, ok := f.region[accountID]; !ok {
		return 0, nil
	}
	// Global rank across all regions, matching the real query and the global
	// notify FIFO (the fake tracks no claims-affecting-position case here).
	pos := 0
	for _, a := range f.order {
		pos++
		if a == accountID {
			return pos, nil
		}
	}
	return 0, nil
}

func (f *fakeWaitlist) DeleteWaitlist(_ context.Context, accountID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalled = append(f.deleteCalled, accountID)
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.region, accountID)
	for i, a := range f.order {
		if a == accountID {
			f.order = append(f.order[:i], f.order[i+1:]...)
			break
		}
	}
	return nil
}

// OldestUnnotifiedWaitlist mirrors B1's real query: the oldest (by insertion
// order) entry ACROSS ALL REGIONS that hasn't been notified or claimed yet,
// or nil. Global FIFO (scale-up spec §3.3) — no region filter, matching the
// real store's region-agnostic selection.
func (f *fakeWaitlist) OldestUnnotifiedWaitlist(_ context.Context) (*store.WaitlistEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.oldestErr != nil {
		return nil, f.oldestErr
	}
	for _, a := range f.order {
		if f.claimedAccts[a] {
			continue
		}
		id := f.ids[a]
		if f.notifiedIDs[id] {
			continue
		}
		return &store.WaitlistEntry{ID: id, AccountID: a, Region: f.region[a]}, nil
	}
	return nil, nil
}

func (f *fakeWaitlist) MarkWaitlistNotified(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notifyCalled = append(f.notifyCalled, id)
	if f.notifyErr != nil {
		return f.notifyErr
	}
	if f.notifiedIDs == nil {
		f.notifiedIDs = map[int64]bool{}
	}
	f.notifiedIDs[id] = true
	return nil
}

func (f *fakeWaitlist) MarkWaitlistClaimed(_ context.Context, accountID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimCalled = append(f.claimCalled, accountID)
	if f.claimErr != nil {
		return f.claimErr
	}
	if f.claimedAccts == nil {
		f.claimedAccts = map[string]bool{}
	}
	f.claimedAccts[accountID] = true
	return nil
}

// notifiedIDsSnapshot returns a copy of notifyCalled under the lock — the
// safe way for a test goroutine to poll (or make a final assertion on) this
// fake's notified state while a background goroutine may still be calling
// MarkWaitlistNotified concurrently (Task 10 fix round 1: region-move tests
// exercise ChangeServerRegion's async pipeline, everything else in this file
// calls the fake synchronously).
func (f *fakeWaitlist) notifiedIDsSnapshot() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.notifyCalled...)
}

func newWaitlistTestService(t *testing.T, fw *fakeWaitlist) *Service {
	t.Helper()
	svc := NewService(&fakeCache{m: map[string]store.Server{}}, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{}, &fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{}, nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	svc.SetWaitlistStore(fw)
	return svc
}

// Case 1: Join inserts a new waitlist entry for the context's account, not a
// client-supplied one — the request's account_id is the panel-trusted value,
// re-validated by requireMemberOf against the caller in ctx.
func TestJoinFreeWaitlist(t *testing.T) {
	fw := &fakeWaitlist{}
	svc := newWaitlistTestService(t, fw)

	_, err := svc.JoinFreeWaitlist(ownerCtx("acc-1"), &pb.JoinFreeWaitlistRequest{AccountId: "acc-1", Region: "eu"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if fw.region["acc-1"] != "eu" {
		t.Fatalf("region[acc-1] = %q, want eu", fw.region["acc-1"])
	}
}

// Case 2: Join is idempotent — joining twice leaves the account on the list
// with no error (B1's InsertWaitlist ON CONFLICT DO NOTHING).
func TestJoinFreeWaitlistIdempotent(t *testing.T) {
	fw := &fakeWaitlist{}
	svc := newWaitlistTestService(t, fw)

	if _, err := svc.JoinFreeWaitlist(ownerCtx("acc-1"), &pb.JoinFreeWaitlistRequest{AccountId: "acc-1", Region: "eu"}); err != nil {
		t.Fatalf("first join: err = %v, want nil", err)
	}
	if _, err := svc.JoinFreeWaitlist(ownerCtx("acc-1"), &pb.JoinFreeWaitlistRequest{AccountId: "acc-1", Region: "eu"}); err != nil {
		t.Fatalf("second join: err = %v, want nil", err)
	}
	if fw.insertCalls != 2 {
		t.Fatalf("insertCalls = %d, want 2", fw.insertCalls)
	}
	status, err := svc.GetWaitlistStatus(ownerCtx("acc-1"), &pb.GetWaitlistStatusRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("status err = %v, want nil", err)
	}
	if !status.OnList || status.Position != 1 {
		t.Fatalf("status = %+v, want on_list=true position=1", status)
	}
}

// Case 3: a caller may not join on behalf of a different account (account
// mismatch between ctx and the request's account_id).
func TestJoinFreeWaitlistWrongAccount(t *testing.T) {
	fw := &fakeWaitlist{}
	svc := newWaitlistTestService(t, fw)

	_, err := svc.JoinFreeWaitlist(ownerCtx("other"), &pb.JoinFreeWaitlistRequest{AccountId: "acc-1", Region: "eu"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
	if fw.insertCalls != 0 {
		t.Fatal("store.InsertWaitlist should not have been called for a wrong-account caller")
	}
}

// Case 4: a non-owner member is denied Join (owner-scoped, mirrors SetSpendCap).
func TestJoinFreeWaitlistRejectsNonOwner(t *testing.T) {
	fw := &fakeWaitlist{}
	svc := newWaitlistTestService(t, fw)
	svc.members = &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"u2": "member"},
	}}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1", "x-user-id", "u2"))

	_, err := svc.JoinFreeWaitlist(ctx, &pb.JoinFreeWaitlistRequest{AccountId: "acc-1", Region: "eu"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
}

// Case 5: missing account_id is InvalidArgument.
func TestJoinFreeWaitlistRequiresAccountID(t *testing.T) {
	svc := newWaitlistTestService(t, &fakeWaitlist{})

	_, err := svc.JoinFreeWaitlist(context.Background(), &pb.JoinFreeWaitlistRequest{Region: "eu"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}

// Case 6: missing region is InvalidArgument.
func TestJoinFreeWaitlistRequiresRegion(t *testing.T) {
	svc := newWaitlistTestService(t, &fakeWaitlist{})

	_, err := svc.JoinFreeWaitlist(ownerCtx("acc-1"), &pb.JoinFreeWaitlistRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}

// Case 7: a store error surfaces as Internal, not a leaked driver error.
func TestJoinFreeWaitlistStoreError(t *testing.T) {
	fw := &fakeWaitlist{insertErr: errors.New("db down")}
	svc := newWaitlistTestService(t, fw)

	_, err := svc.JoinFreeWaitlist(ownerCtx("acc-1"), &pb.JoinFreeWaitlistRequest{AccountId: "acc-1", Region: "eu"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want Internal", err)
	}
}

// Case 8: an account not on any list gets an honest empty status, not an error.
func TestGetWaitlistStatusNotOnList(t *testing.T) {
	svc := newWaitlistTestService(t, &fakeWaitlist{})

	resp, err := svc.GetWaitlistStatus(ownerCtx("acc-1"), &pb.GetWaitlistStatusRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.OnList || resp.Position != 0 || resp.Region != "" {
		t.Fatalf("resp = %+v, want on_list=false position=0 region=\"\"", resp)
	}
}

// Case 8b: an entry whose slot was already claimed (CreateServer's free
// success path stamps claimed_at) is off the list — the account got its free
// server. Reporting it as "on the waitlist, position N" left a free-server
// owner staring at a number that never moves and an email that never comes
// (the notifier skips claimed rows).
func TestGetWaitlistStatusClaimedIsNotOnList(t *testing.T) {
	fw := &fakeWaitlist{}
	svc := newWaitlistTestService(t, fw)

	if _, err := svc.JoinFreeWaitlist(ownerCtx("acc-1"), &pb.JoinFreeWaitlistRequest{AccountId: "acc-1", Region: "eu"}); err != nil {
		t.Fatalf("join: %v", err)
	}
	if err := fw.MarkWaitlistClaimed(context.Background(), "acc-1"); err != nil {
		t.Fatalf("claim: %v", err)
	}

	resp, err := svc.GetWaitlistStatus(ownerCtx("acc-1"), &pb.GetWaitlistStatusRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.OnList || resp.Position != 0 || resp.Region != "" {
		t.Fatalf("resp = %+v, want on_list=false position=0 region=\"\"", resp)
	}
}

// Case 9: cross-account isolation — acct B joining after acct A does not
// change acct A's status, and each sees its own correct FIFO position.
func TestGetWaitlistStatusCrossAccountIsolation(t *testing.T) {
	fw := &fakeWaitlist{}
	svc := newWaitlistTestService(t, fw)

	if _, err := svc.JoinFreeWaitlist(ownerCtx("acc-a"), &pb.JoinFreeWaitlistRequest{AccountId: "acc-a", Region: "eu"}); err != nil {
		t.Fatalf("join acc-a: %v", err)
	}
	if _, err := svc.JoinFreeWaitlist(ownerCtx("acc-b"), &pb.JoinFreeWaitlistRequest{AccountId: "acc-b", Region: "eu"}); err != nil {
		t.Fatalf("join acc-b: %v", err)
	}

	aStatus, err := svc.GetWaitlistStatus(ownerCtx("acc-a"), &pb.GetWaitlistStatusRequest{AccountId: "acc-a"})
	if err != nil {
		t.Fatalf("acc-a status err = %v, want nil", err)
	}
	if !aStatus.OnList || aStatus.Position != 1 || aStatus.Region != "eu" {
		t.Fatalf("acc-a status = %+v, want on_list=true position=1 region=eu", aStatus)
	}

	bStatus, err := svc.GetWaitlistStatus(ownerCtx("acc-b"), &pb.GetWaitlistStatusRequest{AccountId: "acc-b"})
	if err != nil {
		t.Fatalf("acc-b status err = %v, want nil", err)
	}
	if !bStatus.OnList || bStatus.Position != 2 || bStatus.Region != "eu" {
		t.Fatalf("acc-b status = %+v, want on_list=true position=2 region=eu", bStatus)
	}
}

// Case 10: a caller may not read a different account's waitlist status.
func TestGetWaitlistStatusWrongAccount(t *testing.T) {
	fw := &fakeWaitlist{region: map[string]string{"acc-1": "eu"}, order: []string{"acc-1"}}
	svc := newWaitlistTestService(t, fw)

	_, err := svc.GetWaitlistStatus(ownerCtx("other"), &pb.GetWaitlistStatusRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
}

// Case 10b: a non-owner member of the account may read GetWaitlistStatus —
// it's a pure, non-destructive read, matching GetFreeUsage (not owner-gated
// like Join/Leave, which consume/release the account's waitlist slot).
func TestGetWaitlistStatusAllowsMember(t *testing.T) {
	fw := &fakeWaitlist{region: map[string]string{"acc-1": "eu"}, order: []string{"acc-1"}}
	svc := newWaitlistTestService(t, fw)
	svc.members = &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"u2": "member"},
	}}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1", "x-user-id", "u2"))

	resp, err := svc.GetWaitlistStatus(ctx, &pb.GetWaitlistStatusRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("member GetWaitlistStatus: err = %v, want nil", err)
	}
	if !resp.OnList || resp.Position != 1 || resp.Region != "eu" {
		t.Fatalf("resp = %+v, want on_list=true position=1 region=eu", resp)
	}
}

// Case 10c: a stranger to the account (x-user-id not in its membership roles)
// is still denied GetWaitlistStatus — the "member" gate requires membership,
// not just an account-id match.
func TestGetWaitlistStatusRejectsStranger(t *testing.T) {
	fw := &fakeWaitlist{region: map[string]string{"acc-1": "eu"}, order: []string{"acc-1"}}
	svc := newWaitlistTestService(t, fw)
	svc.members = &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"u2": "member"},
	}}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1", "x-user-id", "ghost"))

	_, err := svc.GetWaitlistStatus(ctx, &pb.GetWaitlistStatusRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("stranger: want NotFound, got %v (code=%v)", err, status.Code(err))
	}
}

// Case 11: missing account_id is InvalidArgument.
func TestGetWaitlistStatusRequiresAccountID(t *testing.T) {
	svc := newWaitlistTestService(t, &fakeWaitlist{})

	_, err := svc.GetWaitlistStatus(context.Background(), &pb.GetWaitlistStatusRequest{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}

// Case 12: a store error on the initial lookup surfaces as Internal.
func TestGetWaitlistStatusLookupStoreError(t *testing.T) {
	fw := &fakeWaitlist{getErr: errors.New("db down")}
	svc := newWaitlistTestService(t, fw)

	_, err := svc.GetWaitlistStatus(ownerCtx("acc-1"), &pb.GetWaitlistStatusRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want Internal", err)
	}
}

// Case 13: a store error on the position round-trip also surfaces as
// Internal (not a panic/zero-value success — the TOCTOU gap between the two
// round-trips is accepted for the pilot, but a hard error must still surface).
func TestGetWaitlistStatusPositionStoreError(t *testing.T) {
	fw := &fakeWaitlist{region: map[string]string{"acc-1": "eu"}, order: []string{"acc-1"}, positionErr: errors.New("db down")}
	svc := newWaitlistTestService(t, fw)

	_, err := svc.GetWaitlistStatus(ownerCtx("acc-1"), &pb.GetWaitlistStatusRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want Internal", err)
	}
}

// Case 14: Leave removes the account's entry; a subsequent status check is
// an honest "not on a list".
func TestLeaveFreeWaitlist(t *testing.T) {
	fw := &fakeWaitlist{region: map[string]string{"acc-1": "eu"}, order: []string{"acc-1"}}
	svc := newWaitlistTestService(t, fw)

	if _, err := svc.LeaveFreeWaitlist(ownerCtx("acc-1"), &pb.LeaveFreeWaitlistRequest{AccountId: "acc-1"}); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if _, ok := fw.region["acc-1"]; ok {
		t.Fatal("acc-1 should no longer be on the waitlist")
	}

	resp, err := svc.GetWaitlistStatus(ownerCtx("acc-1"), &pb.GetWaitlistStatusRequest{AccountId: "acc-1"})
	if err != nil {
		t.Fatalf("status err = %v, want nil", err)
	}
	if resp.OnList {
		t.Fatalf("resp = %+v, want on_list=false after leave", resp)
	}
}

// Case 15: leaving when never on a list is a no-op, not an error.
func TestLeaveFreeWaitlistNotOnList(t *testing.T) {
	svc := newWaitlistTestService(t, &fakeWaitlist{})

	if _, err := svc.LeaveFreeWaitlist(ownerCtx("acc-1"), &pb.LeaveFreeWaitlistRequest{AccountId: "acc-1"}); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

// Case 16: a caller may not remove a different account's waitlist entry.
func TestLeaveFreeWaitlistWrongAccount(t *testing.T) {
	fw := &fakeWaitlist{region: map[string]string{"acc-1": "eu"}, order: []string{"acc-1"}}
	svc := newWaitlistTestService(t, fw)

	_, err := svc.LeaveFreeWaitlist(ownerCtx("other"), &pb.LeaveFreeWaitlistRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
	if len(fw.deleteCalled) != 0 {
		t.Fatal("store.DeleteWaitlist should not have been called for a wrong-account caller")
	}
	if _, ok := fw.region["acc-1"]; !ok {
		t.Fatal("acc-1's entry must survive an unauthorized leave attempt")
	}
}

// Case 17: a non-owner member is denied Leave (owner-scoped, mirrors SetSpendCap).
func TestLeaveFreeWaitlistRejectsNonOwner(t *testing.T) {
	fw := &fakeWaitlist{region: map[string]string{"acc-1": "eu"}, order: []string{"acc-1"}}
	svc := newWaitlistTestService(t, fw)
	svc.members = &fakeMembers{roles: map[string]map[string]string{
		"acc-1": {"u2": "member"},
	}}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-1", "x-user-id", "u2"))

	_, err := svc.LeaveFreeWaitlist(ctx, &pb.LeaveFreeWaitlistRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err = %v, want PermissionDenied", err)
	}
}

// Case 18: missing account_id is InvalidArgument.
func TestLeaveFreeWaitlistRequiresAccountID(t *testing.T) {
	svc := newWaitlistTestService(t, &fakeWaitlist{})

	_, err := svc.LeaveFreeWaitlist(context.Background(), &pb.LeaveFreeWaitlistRequest{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}

// Case 19: a store error on delete surfaces as Internal.
func TestLeaveFreeWaitlistStoreError(t *testing.T) {
	fw := &fakeWaitlist{region: map[string]string{"acc-1": "eu"}, order: []string{"acc-1"}, deleteErr: errors.New("db down")}
	svc := newWaitlistTestService(t, fw)

	_, err := svc.LeaveFreeWaitlist(ownerCtx("acc-1"), &pb.LeaveFreeWaitlistRequest{AccountId: "acc-1"})
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want Internal", err)
	}
}
