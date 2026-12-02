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

// fakeAuditStore is an in-memory implementation of AuditStore.
type fakeAuditStore struct {
	// mu guards inserted. Every existing test in this package drives an RPC
	// to completion (InsertAudit returns before the test reads `inserted`),
	// so the lock was never load-bearing before MoveServerToNodeWithRoom
	// (ownermove.go): that RPC returns immediately and runs its own audit
	// write on a background goroutine (`go s.runOwnerMove`), so a test
	// polling for that write (ownermove_test.go's hasAudit, via waitFor) now
	// genuinely races the append below under `go test -race`. Only
	// InsertAudit and hasAction take this lock — direct `.inserted` reads
	// elsewhere in the package remain unlocked, which stays correct because
	// none of them run concurrently with a writer.
	mu            sync.Mutex
	inserted      []store.AuditEntry
	listedSince   time.Time // what the last ListAuditSince was bounded by
	listedAccount string
	cannedList    []store.AuditEntry
	insertError   error
	listError     error

	// lastCtx records the context the most recent InsertAudit call was
	// handed (detached-snapshot audit-context regression, Task 3 round 1):
	// asserting InsertAudit "was called" cannot distinguish a live context
	// from an already-cancelled one, which is exactly the bug the review
	// finding was about (CreateBackup's fast-path recordAudit using the
	// caller's raw, possibly-cancelled ctx instead of a detached one).
	//
	// lastCtxErrAtCall snapshots ctx.Err() AT THE MOMENT InsertAudit runs,
	// not read later (Task 3 round 2 gotcha): CreateBackup's auditCtx now
	// carries its own `cancel` (context.WithTimeout + defer cancelAudit()),
	// so the SAME underlying context object that lastCtx points to gets
	// mutated to Canceled once CreateBackup returns and its defers fire —
	// after InsertAudit already ran against a still-live context. A test
	// that stores the ctx reference and calls .Err() on it later (as
	// round 1's did) is checking the context's state AFTER the RPC handler
	// has already returned, not the state InsertAudit actually saw — and
	// fails even though nothing was wrong at call time. Real pgx has the
	// same call-time-vs-later-read distinction; this field mirrors what
	// production code actually depends on.
	lastCtx          context.Context
	lastCtxErrAtCall error
}

func (f *fakeAuditStore) InsertAudit(ctx context.Context, e store.AuditEntry) error {
	f.lastCtx = ctx
	f.lastCtxErrAtCall = ctx.Err()
	// Reject an already-dead context, the way pgx does: its Exec fails
	// instantly on one, and recordAuditFor logs-and-swallows that error, so the
	// row silently does not exist. A fake that accepts a cancelled context
	// cannot fail on that bug — every handler that hands recordAudit a raw
	// request ctx stays green here and loses the row in production (whole-branch
	// review, Finding 1). Ordering matters: this precedes insertError so a test
	// that wants a specific store failure still gets it on a live context.
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.insertError != nil {
		return f.insertError
	}
	f.mu.Lock()
	f.inserted = append(f.inserted, e)
	f.mu.Unlock()
	return nil
}

// hasAction reports whether an entry for serverID/action has been inserted,
// under the same lock InsertAudit appends under — see mu's doc comment.
// Ownermove_test.go's hasAudit is the one caller that needs this: it polls
// from a `waitFor` loop while a background goroutine (runOwnerMove) may
// still be appending.
func (f *fakeAuditStore) hasAction(serverID, action string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.inserted {
		if e.ServerID == serverID && e.Action == action {
			return true
		}
	}
	return false
}

// ListAuditSince is ListAudit bounded like the real store: a row of another
// account, or with a time before since, is not listed (a row a test inserted
// without a time is). since and accountID are kept for the test to read.
func (f *fakeAuditStore) ListAuditSince(ctx context.Context, serverID, accountID string, since time.Time, limit int) ([]store.AuditEntry, error) {
	f.mu.Lock()
	f.listedSince, f.listedAccount = since, accountID
	f.mu.Unlock()
	all, err := f.ListAudit(ctx, serverID, limit)
	if err != nil {
		return nil, err
	}
	var out []store.AuditEntry
	for _, e := range all {
		if e.AccountID == accountID && (e.CreatedAt.IsZero() || !e.CreatedAt.Before(since)) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *fakeAuditStore) ListAudit(_ context.Context, serverID string, _ int) ([]store.AuditEntry, error) {
	if f.listError != nil {
		return nil, f.listError
	}
	if f.cannedList != nil {
		return f.cannedList, nil
	}
	// Otherwise behave like the real store and replay what was inserted for
	// this server, so a test can drive an RPC and then read the OWNER path
	// end-to-end (ownerAuditDetail redaction, audit_redaction_test.go).
	var out []store.AuditEntry
	for _, e := range f.inserted {
		if e.ServerID == serverID {
			out = append(out, e)
		}
	}
	return out, nil
}

// auditCtx returns a context carrying both x-account-id and x-user-id metadata,
// as if the panel forwarded both headers for a multi-tenant request.
func auditCtx(acc, user string) context.Context {
	pairs := []string{"x-account-id", acc}
	if user != "" {
		pairs = append(pairs, "x-user-id", user)
	}
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(pairs...))
}

// auditSvc builds a minimal Service wired to an optional AuditStore.
func auditSvc(fc *fakeCache, as AuditStore) *Service {
	svc := NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{},
		nil, &fakeAdmin{}, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "", nil, 0, &fakeRouter{})
	if as != nil {
		svc.SetAuditStore(as)
	}
	return svc
}

// TestRecordAuditNilStore verifies that recordAudit is a no-op when auditStore
// is nil — it must not panic or return an error.
func TestRecordAuditNilStore(t *testing.T) {
	svc := auditSvc(newFakeCache(), nil) // no store wired
	ctx := auditCtx("acct", "user1")
	// Must not panic.
	svc.recordAudit(ctx, "server-1", "start", "manual")
}

// TestRecordAuditInsertsEntry verifies that recordAudit inserts an AuditEntry
// with AccountID and UserID resolved from the context and the correct action/detail.
func TestRecordAuditInsertsEntry(t *testing.T) {
	as := &fakeAuditStore{}
	svc := auditSvc(newFakeCache(), as)
	ctx := auditCtx("acct-42", "user-99")

	svc.recordAudit(ctx, "srv-1", "stop", "scheduled")

	if len(as.inserted) != 1 {
		t.Fatalf("inserted %d entries, want 1", len(as.inserted))
	}
	e := as.inserted[0]
	if e.ServerID != "srv-1" {
		t.Errorf("ServerID = %q, want srv-1", e.ServerID)
	}
	if e.AccountID != "acct-42" {
		t.Errorf("AccountID = %q, want acct-42", e.AccountID)
	}
	if e.UserID != "user-99" {
		t.Errorf("UserID = %q, want user-99", e.UserID)
	}
	if e.Action != "stop" {
		t.Errorf("Action = %q, want stop", e.Action)
	}
	if e.Detail != "scheduled" {
		t.Errorf("Detail = %q, want scheduled", e.Detail)
	}
	if e.ID == "" {
		t.Error("ID must not be empty")
	}
}

// TestRecordAuditStoreErrorDoesNotPanic verifies that a store insert error is
// logged and swallowed — recordAudit must not propagate the error.
func TestRecordAuditStoreErrorDoesNotPanic(t *testing.T) {
	as := &fakeAuditStore{insertError: errors.New("db down")}
	svc := auditSvc(newFakeCache(), as)
	ctx := auditCtx("acct", "user1")
	// Must not panic; error is logged (we can't easily assert the log).
	svc.recordAudit(ctx, "srv-1", "create", "test")
}

// TestRecordAuditDetachedSurvivesDeadContext covers every detached call site at
// once: the helper is what they all share, so a handler that goes back to a raw
// request ctx loses the guarantee asserted here. The failure mode is silent in
// production — recordAuditFor logs and swallows the insert error — so a test is
// the only place it can surface.
func TestRecordAuditDetachedSurvivesDeadContext(t *testing.T) {
	as := &fakeAuditStore{}
	svc := auditSvc(newFakeCache(), as)
	ctx, cancel := context.WithCancel(auditCtx("acct-7", "user-7"))
	cancel() // the browser walked away while the RemoveAll was still running
	if ctx.Err() == nil {
		t.Fatal("setup: the context must already be Done()")
	}

	svc.recordAuditDetached(ctx, "srv-1", "file.delete", "world")

	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1 — a dead caller context must not take the row with it", len(as.inserted))
	}
	if err := as.lastCtxErrAtCall; err != nil {
		t.Fatalf("InsertAudit ctx.Err() at call time = %v, want nil", err)
	}
	// Only the cancellation is dropped: the actor has to survive, or the row
	// lands attributed to nobody.
	e := as.inserted[0]
	if e.AccountID != "acct-7" || e.UserID != "user-7" {
		t.Fatalf("actor = %q/%q, want acct-7/user-7 — WithoutCancel keeps the metadata", e.AccountID, e.UserID)
	}
	// And it keeps a bound of its own: an unbounded audit context lets a
	// contended DB hang the handler goroutine (backups.go, review round 2).
	if _, ok := as.lastCtx.Deadline(); !ok {
		t.Fatal("the detached context has no deadline — s.auditWriteTimeout must bound it")
	}
}

// TestRecordSystemAuditUsesServerAccount verifies the two things that make
// RecordSystemAudit different from recordAudit: there is no caller (the
// plugin-verdict revalidator runs on a background loop, not a request), so
// the account has to come from the server row rather than from ctx metadata,
// and UserID is stamped as the reserved "system" marker rather than left
// blank (review round 1, I4 — a blank UserID does NOT render specially in
// the Audit tab; it is indistinguishable from a real action with no captured
// user). The context here deliberately carries no x-account-id/x-user-id at
// all.
func TestRecordSystemAuditUsesServerAccount(t *testing.T) {
	as := &fakeAuditStore{}
	fc := newFakeCache()
	fc.put("s1", "acct-owner", "hibernated")
	svc := auditSvc(fc, as)

	svc.RecordSystemAudit(context.Background(), "s1", "mods.unavailable", "modrinth chunky: ok -> no_build")

	if len(as.inserted) != 1 {
		t.Fatalf("inserted %d entries, want 1", len(as.inserted))
	}
	e := as.inserted[0]
	if e.ServerID != "s1" {
		t.Errorf("ServerID = %q, want s1", e.ServerID)
	}
	if e.AccountID != "acct-owner" {
		t.Errorf("AccountID = %q, want acct-owner (from the server row, not the caller)", e.AccountID)
	}
	if e.UserID != reservedSystemUserID {
		t.Errorf("UserID = %q, want %q (reserved marker, not blank)", e.UserID, reservedSystemUserID)
	}
	if e.Action != "mods.unavailable" || e.Detail != "modrinth chunky: ok -> no_build" {
		t.Errorf("action/detail = %q/%q, want mods.unavailable/%q", e.Action, e.Detail, "modrinth chunky: ok -> no_build")
	}
}

// A server that vanished between the sweep reading it and the write (deleted
// mid-sweep) must not produce a row attributed to nobody — RecordSystemAudit
// is a no-op rather than writing with an empty AccountID.
func TestRecordSystemAuditMissingServerIsNoop(t *testing.T) {
	as := &fakeAuditStore{}
	svc := auditSvc(newFakeCache(), as) // no server "ghost" in the cache

	svc.RecordSystemAudit(context.Background(), "ghost", "mods.unavailable", "detail")

	if len(as.inserted) != 0 {
		t.Fatalf("inserted %d entries, want 0 for a server the cache doesn't have", len(as.inserted))
	}
}

// RecordSystemAudit must survive the caller's context being cancelled after
// it returns — the sweep loop's ctx is process-lifetime and the write must
// not race a goroutine teardown elsewhere. Same WithoutCancel + bounded-
// timeout contract as recordAuditDetached.
func TestRecordSystemAuditSurvivesCancelledContext(t *testing.T) {
	as := &fakeAuditStore{}
	fc := newFakeCache()
	fc.put("s1", "acct-owner", "hibernated")
	svc := auditSvc(fc, as)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ctx.Err() == nil {
		t.Fatal("setup: ctx must already be Done()")
	}

	svc.RecordSystemAudit(ctx, "s1", "mods.available", "detail")

	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1 — a cancelled ctx must not take the row with it", len(as.inserted))
	}
	if err := as.lastCtxErrAtCall; err != nil {
		t.Fatalf("InsertAudit ctx.Err() at call time = %v, want nil", err)
	}
}

// TestRecordSystemAuditForAccountSkipsTheServerLookup verifies the whole
// point of the cheaper twin (review round 2, Min-2): a caller that already
// knows the account id (internal/modcheck's Change carries it from the same
// snapshot the check used) gets the row written WITHOUT any cache.GetServer
// call — a server with N changed plugins in one run would otherwise cost N
// identical lookups for the same account. The cache here has NO entry for
// "s1" at all, so a version that fell back to a lookup would silently no-op
// (RecordSystemAudit's contract) instead of writing the row.
func TestRecordSystemAuditForAccountSkipsTheServerLookup(t *testing.T) {
	as := &fakeAuditStore{}
	svc := auditSvc(newFakeCache(), as) // empty cache — "s1" is not in it

	svc.RecordSystemAuditForAccount(context.Background(), "s1", "acct-9", "mods.unavailable", "detail")

	if len(as.inserted) != 1 {
		t.Fatalf("inserted %d entries, want 1 — the account id was supplied directly, no lookup needed", len(as.inserted))
	}
	e := as.inserted[0]
	if e.AccountID != "acct-9" {
		t.Errorf("AccountID = %q, want acct-9", e.AccountID)
	}
	if e.UserID != reservedSystemUserID {
		t.Errorf("UserID = %q, want %q", e.UserID, reservedSystemUserID)
	}
	if e.ServerID != "s1" || e.Action != "mods.unavailable" || e.Detail != "detail" {
		t.Errorf("entry = %+v", e)
	}
}

func TestRecordSystemAuditForAccountSurvivesCancelledContext(t *testing.T) {
	as := &fakeAuditStore{}
	svc := auditSvc(newFakeCache(), as)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	svc.RecordSystemAuditForAccount(ctx, "s1", "acct-9", "mods.available", "detail")

	if len(as.inserted) != 1 {
		t.Fatalf("audit rows = %d, want 1 — a cancelled ctx must not take the row with it", len(as.inserted))
	}
	if err := as.lastCtxErrAtCall; err != nil {
		t.Fatalf("InsertAudit ctx.Err() at call time = %v, want nil", err)
	}
}

// TestListServerAuditOwnerGated verifies that a non-owner gets NotFound.
func TestListServerAuditOwnerGated(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "owner-acct", "hibernated")
	svc := auditSvc(fc, &fakeAuditStore{})

	_, err := svc.ListServerAudit(ownerCtx("other-acct"), &pb.ListServerAuditRequest{Id: "s1"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("non-owner: want NotFound, got %v", err)
	}
}

// TestListServerAuditLimitDefault verifies that limit=0 defaults to 100.
func TestListServerAuditLimitDefault(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	// Inspect which limit is forwarded to the store via a custom fakeAuditStore.
	var capturedLimit int
	as := &captureAuditStore{}
	svc := auditSvc(fc, as)

	_, err := svc.ListServerAudit(ownerCtx("acct"), &pb.ListServerAuditRequest{Id: "s1", Limit: 0})
	if err != nil {
		t.Fatalf("ListServerAudit: %v", err)
	}
	_ = capturedLimit // reassigned below when as.limit is checked
	if as.capturedLimit != 100 {
		t.Errorf("limit=0 should default to 100, got %d", as.capturedLimit)
	}
}

// TestListServerAuditLimitClamp verifies that limit=999 is clamped to 500.
func TestListServerAuditLimitClamp(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	as := &captureAuditStore{}
	svc := auditSvc(fc, as)

	_, err := svc.ListServerAudit(ownerCtx("acct"), &pb.ListServerAuditRequest{Id: "s1", Limit: 999})
	if err != nil {
		t.Fatalf("ListServerAudit: %v", err)
	}
	if as.capturedLimit != 500 {
		t.Errorf("limit=999 should clamp to 500, got %d", as.capturedLimit)
	}
}

// captureAuditStore records the limit passed to ListAudit so tests can assert it.
type captureAuditStore struct {
	capturedLimit int
}

func (c *captureAuditStore) InsertAudit(_ context.Context, _ store.AuditEntry) error { return nil }
func (c *captureAuditStore) ListAudit(_ context.Context, _ string, limit int) ([]store.AuditEntry, error) {
	c.capturedLimit = limit
	return nil, nil
}

// ListAuditSince is the owner's read (ListServerAudit), bounded to the
// server's life; the limit is captured the same way.
func (c *captureAuditStore) ListAuditSince(_ context.Context, _, _ string, _ time.Time, limit int) ([]store.AuditEntry, error) {
	c.capturedLimit = limit
	return nil, nil
}

// TestListServerAuditNilStoreReturnsEmpty verifies that a nil auditStore returns
// an empty list rather than an error.
func TestListServerAuditNilStoreReturnsEmpty(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	svc := auditSvc(fc, nil) // no store wired

	out, err := svc.ListServerAudit(ownerCtx("acct"), &pb.ListServerAuditRequest{Id: "s1"})
	if err != nil {
		t.Fatalf("nil store should return empty list, got error: %v", err)
	}
	if len(out.Entries) != 0 {
		t.Errorf("nil store: want 0 entries, got %d", len(out.Entries))
	}
}

// TestListServerAuditMapsEntries verifies that entries are mapped to pb.AuditEntry
// with correct field mapping and RFC3339 CreatedAt.
func TestListServerAuditMapsEntries(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	ts := time.Date(2026, 6, 25, 12, 0, 0, 0, time.UTC)
	as := &fakeAuditStore{
		cannedList: []store.AuditEntry{
			{
				ID:        "e1",
				ServerID:  "s1",
				AccountID: "acct",
				UserID:    "usr1",
				Action:    "start",
				Detail:    "manual",
				CreatedAt: ts,
			},
		},
	}
	svc := auditSvc(fc, as)

	out, err := svc.ListServerAudit(ownerCtx("acct"), &pb.ListServerAuditRequest{Id: "s1", Limit: 10})
	if err != nil {
		t.Fatalf("ListServerAudit: %v", err)
	}
	if len(out.Entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(out.Entries))
	}
	e := out.Entries[0]
	if e.AccountId != "acct" {
		t.Errorf("AccountId = %q, want acct", e.AccountId)
	}
	if e.UserId != "usr1" {
		t.Errorf("UserId = %q, want usr1", e.UserId)
	}
	if e.Action != "start" {
		t.Errorf("Action = %q, want start", e.Action)
	}
	if e.Detail != "manual" {
		t.Errorf("Detail = %q, want manual", e.Detail)
	}
	want := ts.Format(time.RFC3339)
	if e.CreatedAt != want {
		t.Errorf("CreatedAt = %q, want %q", e.CreatedAt, want)
	}
}
