package assistant_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"mchost/internal/assistant"
	"mchost/internal/assistant/assistanttest"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

type ownAPI struct{ assistant.ServerAPI }

// Mimics ownServer: only acc/srv exists; anyone else gets NotFound.
func (ownAPI) GetServer(ctx context.Context, r *pb.GetServerRequest) (*pb.Server, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if r.Id != "srv" || md.Get("x-account-id")[0] != "acc" {
		return nil, status.Error(codes.NotFound, "server not found")
	}
	return &pb.Server{Id: "srv", Plan: "metered"}, nil
}

type members map[string]string // user -> role on "acc"

func (m members) Membership(_ context.Context, acc, user string) (string, error) {
	if acc != "acc" {
		return "", nil
	}
	return m[user], nil
}

type repo struct {
	*assistanttest.Store
	mu        sync.Mutex
	threads   map[string]store.AssistantThread
	escalated map[string]bool
	solved    map[string]bool
	closed    map[string]bool
}

func newRepo() *repo {
	return &repo{Store: assistanttest.NewStore(), threads: map[string]store.AssistantThread{},
		escalated: map[string]bool{}, solved: map[string]bool{}, closed: map[string]bool{}}
}
func (r *repo) LatestOpen(_ context.Context, srv, user string) (store.AssistantThread, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.threads[srv+"/"+user]
	if ok && r.closed[t.ID] {
		return store.AssistantThread{}, false, nil
	}
	return t, ok, nil
}
func (r *repo) Create(_ context.Context, t store.AssistantThread) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.threads[t.ServerID+"/"+t.UserID] = t
	return nil
}

// Close records the id it closed, so a test can assert a thread was closed
// (not merely replaced in the map).
func (r *repo) Close(_ context.Context, id, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed[id] = true
	return nil
}

// Delete actually removes the thread keyed by (server, user) when its id
// matches, so a test can assert a thread survives or is gone — a no-op stub
// would make "the stale thread must not be deleted" pass vacuously.
func (r *repo) Delete(_ context.Context, id, user string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, t := range r.threads {
		if t.ID == id && t.UserID == user {
			delete(r.threads, k)
		}
	}
	return nil
}
func (r *repo) MonthConsumption(context.Context, string) (int64, error) { return 0, nil }

// MarkEscalated and SetSolved record the call (thread id / thread+solved
// value) so tests can assert they actually ran — a no-op stub would make
// "the flag was set" pass vacuously.
func (r *repo) MarkEscalated(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.escalated[id] = true
	return nil
}
func (r *repo) SetSolved(_ context.Context, id, _ string, solved bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.solved[id] = solved
	return nil
}
func (r *repo) AdminList(context.Context, int32) ([]store.AssistantThreadRow, error) { return nil, nil }

// Get finds a thread by id among the open ones; escalatedAt mirrors the
// escalated set, so an admin read sees what MarkEscalated recorded.
func (r *repo) Get(_ context.Context, id string) (store.AssistantThread, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.threads {
		if t.ID == id {
			now := time.Now()
			if r.escalated[id] {
				t.EscalatedAt = &now
			}
			if r.closed[id] {
				t.ClosedAt = &now
			}
			return t, true, nil
		}
	}
	return store.AssistantThread{}, false, nil
}

// errLatestOpenRepo, errCloseRepo, errDeleteRepo and errMonthCostRepo wrap a
// *repo and fail exactly one method, to drive the store-error paths (fix
// round 1, findings 2 and 4) without a real store.
type errLatestOpenRepo struct{ *repo }

func (errLatestOpenRepo) LatestOpen(context.Context, string, string) (store.AssistantThread, bool, error) {
	return store.AssistantThread{}, false, fmt.Errorf("boom")
}

type errCloseRepo struct{ *repo }

func (errCloseRepo) Close(context.Context, string, string) error { return fmt.Errorf("boom") }

type errDeleteRepo struct{ *repo }

func (errDeleteRepo) Delete(context.Context, string, string) error { return fmt.Errorf("boom") }

type errMonthCostRepo struct{ *repo }

func (errMonthCostRepo) MonthCost(context.Context, string) (int64, error) {
	return 0, fmt.Errorf("boom")
}

// errListMessagesRepo, errMarkEscalatedRepo and errSetSolvedRepo drive the
// escalate/solved store-error paths (task-12-carry #3) the same way the
// errors above drive turn/thread/new/delete's.
type errListMessagesRepo struct{ *repo }

func (errListMessagesRepo) ListMessages(context.Context, string) ([]assistant.StoredMessage, error) {
	return nil, fmt.Errorf("boom")
}

type errMarkEscalatedRepo struct{ *repo }

func (errMarkEscalatedRepo) MarkEscalated(context.Context, string) error { return fmt.Errorf("boom") }

type errSetSolvedRepo struct{ *repo }

func (errSetSolvedRepo) SetSolved(context.Context, string, string, bool) error {
	return fmt.Errorf("boom")
}

// fakeSupport is a SupportSender that records every call and optionally
// fails, driving escalate's send-succeeds / send-fails paths.
type fakeSupport struct {
	mu    sync.Mutex
	calls []*pb.SubmitSupportRequestRequest
	err   error
}

func (f *fakeSupport) SubmitSupportRequest(_ context.Context, r *pb.SubmitSupportRequestRequest) (*pb.SubmitSupportRequestResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r)
	if f.err != nil {
		return nil, f.err
	}
	return &pb.SubmitSupportRequestResponse{}, nil
}

// fakeUsers is a UserEmails backed by a plain map; a missing id mirrors
// store.GetUserByID's real convention of returning a zero User (ID=="",
// Email=="") rather than an error.
type fakeUsers map[string]store.User

func (f fakeUsers) GetUserByID(_ context.Context, id string) (store.User, error) {
	return f[id], nil
}

// createGateRepo synchronises on Create() ITSELF — before it returns —
// rather than on the model call. That is the actual race window the round-1
// fix closed: the pre-fix reservation was taken only AFTER openThread
// returned, keyed by the newly-minted thread id, so a request blocked inside
// Create had reserved nothing yet and a concurrent request could slip
// through untouched. The first Create call closes entered (so a test can
// wait until the request is provably inside openThread, with no thread row
// committed yet) and blocks on gate; every call increments createCalls under
// mu regardless, so a test can assert exactly one thread was ever created.
type createGateRepo struct {
	*repo
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once

	mu          sync.Mutex
	createCalls int
}

func newCreateGateRepo(entered, gate chan struct{}) *createGateRepo {
	return &createGateRepo{repo: newRepo(), entered: entered, gate: gate}
}

func (c *createGateRepo) Create(ctx context.Context, t store.AssistantThread) error {
	c.mu.Lock()
	c.createCalls++
	c.mu.Unlock()
	c.once.Do(func() {
		close(c.entered)
		<-c.gate
	})
	return c.repo.Create(ctx, t)
}

// blockingProvider blocks Complete on gate until it is closed. If entered is
// non-nil it is closed the moment Complete is entered (once), giving tests a
// way to synchronise on "the turn is provably inside the model call" without
// a sleep.
type blockingProvider struct {
	*assistanttest.Provider
	gate    chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (b *blockingProvider) Complete(ctx context.Context, req assistant.ProviderRequest) (assistant.ProviderReply, error) {
	if b.entered != nil {
		b.once.Do(func() { close(b.entered) })
	}
	<-b.gate
	return b.Provider.Complete(ctx, req)
}

func handlerWith(p assistant.Provider, m members) http.Handler {
	rp := newRepo()
	h := assistant.NewHandler(assistant.Deps{
		APIKey: "svc", API: ownAPI{}, Members: m, Threads: rp,
		Budget: assistant.BudgetPolicy{CoefBps: 500, MinMicros: 500_000, MaxMicros: 5_000_000, FreeMicros: 200_000},
		Beta:   map[string]bool{"acc": true}, TurnTimeout: 5 * time.Second,
		NewLoop: func() *assistant.Loop {
			return &assistant.Loop{Provider: p, Tools: assistant.NewRegistry(ownAPI{}, assistant.ReadTools()...), Store: rp,
				Prices: map[string]assistant.Prices{"fake-model": {}}, System: assistant.SystemPrompt, MaxToolCalls: 25}
		},
	})
	mux := http.NewServeMux()
	h.Register(mux)
	return mux
}

func handler(p *assistanttest.Provider, m members) http.Handler {
	return handlerWith(p, m)
}

func turnReq(user string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/servers/srv/assistant/turn", strings.NewReader(`{"text":"why lag"}`))
	r.Header.Set("x-api-key", "svc")
	r.Header.Set("X-Account-Id", "acc")
	r.Header.Set("X-User-Id", user)
	return r
}

func actionReq(action, user string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/servers/srv/assistant/"+action, nil)
	r.Header.Set("x-api-key", "svc")
	r.Header.Set("X-Account-Id", "acc")
	r.Header.Set("X-User-Id", user)
	return r
}

func bodyActionReq(action, user, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/servers/srv/assistant/"+action, strings.NewReader(body))
	r.Header.Set("x-api-key", "svc")
	r.Header.Set("X-Account-Id", "acc")
	r.Header.Set("X-User-Id", user)
	return r
}

func threadReq(user string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/v1/servers/srv/assistant/thread", nil)
	r.Header.Set("x-api-key", "svc")
	r.Header.Set("X-Account-Id", "acc")
	r.Header.Set("X-User-Id", user)
	return r
}

// noopLoop never has RunTurn called against it in these tests — POST /new
// or /delete don't touch NewLoop. GET /thread builds one only to read the
// current provider name and model (final review F2), so it carries a
// provider that is never asked to complete anything.
func noopLoop() *assistant.Loop { return &assistant.Loop{Provider: &assistanttest.Provider{}} }

func testDeps(threads assistant.ThreadRepo, m members) assistant.Deps {
	return assistant.Deps{
		APIKey: "svc", API: ownAPI{}, Members: m, Threads: threads,
		Budget:      assistant.BudgetPolicy{CoefBps: 500, MinMicros: 500_000, MaxMicros: 5_000_000, FreeMicros: 200_000},
		Beta:        map[string]bool{"acc": true},
		TurnTimeout: 5 * time.Second,
		NewLoop:     noopLoop,
	}
}

// testDepsWithSupport is testDeps plus the escalate/solved dependencies
// (Task 12): a SupportSender and UserEmails.
func testDepsWithSupport(threads assistant.ThreadRepo, m members, sup assistant.SupportSender, users assistant.UserEmails) assistant.Deps {
	d := testDeps(threads, m)
	d.Support = sup
	d.Users = users
	return d
}

// handlerOn wires a Handler whose Threads AND Loop.Store are both threads
// (so a turn's thread bookkeeping goes through the same repo a test
// inspects), and whose Loop.Provider is p.
func handlerOn(threads assistant.ThreadRepo, p assistant.Provider, m members) *assistant.Handler {
	d := testDeps(threads, m)
	d.NewLoop = func() *assistant.Loop {
		return &assistant.Loop{Provider: p, Tools: assistant.NewRegistry(ownAPI{}, assistant.ReadTools()...), Store: threads,
			Prices: map[string]assistant.Prices{"fake-model": {}}, System: assistant.SystemPrompt, MaxToolCalls: 25}
	}
	return assistant.NewHandler(d)
}

// serveAsync runs req against h in its own goroutine (tracked by wg) and
// delivers its recorder on the returned channel once ServeHTTP returns.
func serveAsync(wg *sync.WaitGroup, h http.Handler, req *http.Request) <-chan *httptest.ResponseRecorder {
	wg.Add(1)
	out := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		defer wg.Done()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		out <- rec
	}()
	return out
}

// expectStatus waits up to ~2s for a response on ch and asserts its status
// code. Fix round 3: a request that is EXPECTED to be rejected immediately
// (409, because another request is holding the in-flight lock) must not be
// called synchronously — on a regression that moves the reservation after
// openThread, such a request instead blocks inside createGateRepo.Create's
// sync.Once until the test releases the gate, which (in the old, synchronous
// version of these tests) happened later in program order: an unconditional
// deadlock bounded only by `go test`'s 10-minute default (no -timeout
// override exists in scripts/merge-gate.sh or CI). Running the request in
// its own goroutine and asserting via select+time.After turns that into a
// fast, diagnostic failure instead.
func expectStatus(t *testing.T, ch <-chan *httptest.ResponseRecorder, want int, what string) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case rec := <-ch:
		if rec.Code != want {
			t.Fatalf("%s code = %d, want %d", what, rec.Code, want)
		}
		return rec
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: in-flight lock regression (blocked in Create)", what)
		return nil
	}
}

func TestTurnStreamsSSEForAMember(t *testing.T) {
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "Measured nothing yet.", Stop: assistant.StopEnd}}}
	rec := httptest.NewRecorder()
	handler(p, members{"owner-1": "owner"}).ServeHTTP(rec, turnReq("owner-1"))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("code=%d type=%q body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	var sawDone bool
	sc := bufio.NewScanner(rec.Body)
	for sc.Scan() {
		sawDone = sawDone || strings.Contains(sc.Text(), `"type":"done"`)
	}
	if !sawDone {
		t.Fatal("stream ended without a done event")
	}
}

// Review Focus 1: a platform admin who is not a member gets 404 and the model
// is never called on the customer's budget.
func TestNonMemberIsNotFoundAndCostsNothing(t *testing.T) {
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "x", Stop: assistant.StopEnd}}}
	rec := httptest.NewRecorder()
	handler(p, members{"owner-1": "owner"}).ServeHTTP(rec, turnReq("platform-admin"))
	if rec.Code != http.StatusNotFound || len(p.Requests) != 0 {
		t.Fatalf("code=%d modelCalls=%d, want 404 and 0", rec.Code, len(p.Requests))
	}
}

// The beta list gates every route; AllAccounts opens it without one, and the
// membership/ownership checks behind it stay.
func TestAllAccountsOpensTheBetaGate(t *testing.T) {
	d := testDeps(newRepo(), members{"owner-1": "owner"})
	d.Beta = nil
	serve := func(user string) int {
		mux := http.NewServeMux()
		assistant.NewHandler(d).Register(mux)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, threadReq(user))
		return rec.Code
	}
	if code := serve("owner-1"); code != http.StatusNotFound {
		t.Fatalf("no beta, no allAccounts: code=%d, want 404", code)
	}
	d.AllAccounts = true
	for user, want := range map[string]int{"owner-1": http.StatusOK, "stranger": http.StatusNotFound} {
		if code := serve(user); code != want {
			t.Fatalf("allAccounts, user %s: code=%d, want %d", user, code, want)
		}
	}
}

func TestWrongServiceKeyIsUnauthorized(t *testing.T) {
	r := turnReq("owner-1")
	r.Header.Set("x-api-key", "nope")
	rec := httptest.NewRecorder()
	handler(&assistanttest.Provider{}, members{"owner-1": "owner"}).ServeHTTP(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d", rec.Code)
	}
}

// task-11-carry #1: LatestOpenAssistantThread has no account_id predicate,
// so after a manual ownership transfer an old thread can carry a stale
// AccountID. A turn from the current scope's account must never read or
// charge that thread — it closes the stale one and opens a fresh thread
// under the current account instead.
func TestStaleAccountThreadIsClosedAndFreshThreadOpened(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "old-thread", ServerID: "srv", AccountID: "old-acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "fresh", Stop: assistant.StopEnd}}}
	h := assistant.NewHandler(assistant.Deps{
		APIKey: "svc", API: ownAPI{}, Members: members{"owner-1": "owner"}, Threads: rp,
		Budget: assistant.BudgetPolicy{CoefBps: 500, MinMicros: 500_000, MaxMicros: 5_000_000, FreeMicros: 200_000},
		Beta:   map[string]bool{"acc": true}, TurnTimeout: 5 * time.Second,
		NewLoop: func() *assistant.Loop {
			return &assistant.Loop{Provider: p, Tools: assistant.NewRegistry(ownAPI{}, assistant.ReadTools()...), Store: rp,
				Prices: map[string]assistant.Prices{"fake-model": {}}, System: assistant.SystemPrompt, MaxToolCalls: 25}
		},
	})
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, turnReq("owner-1"))
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	rp.mu.Lock()
	got := rp.threads["srv/owner-1"]
	rp.mu.Unlock()
	if got.ID == "old-thread" || got.AccountID != "acc" {
		t.Fatalf("thread not replaced: %+v", got)
	}
}

// Review Focus 2.
func TestSecondConcurrentTurnOnOneThreadIsConflict(t *testing.T) {
	block := make(chan struct{})
	p := &blockingProvider{Provider: &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "a", Stop: assistant.StopEnd}}}, gate: block}
	h := handlerWith(p, members{"owner-1": "owner"})
	first := httptest.NewRecorder()
	go h.ServeHTTP(first, turnReq("owner-1"))
	time.Sleep(100 * time.Millisecond)
	second := httptest.NewRecorder()
	h.ServeHTTP(second, turnReq("owner-1"))
	close(block)
	if second.Code != http.StatusConflict {
		t.Fatalf("second turn code = %d, want 409", second.Code)
	}
}

// Fix round 2, finding 1: the round-1 regression tests synchronised on the
// MODEL call (Complete), by which point openThread had already returned and
// committed a thread row — so even the pre-fix, thread-id-keyed lock also
// happened to yield 409 there, and the tests did not actually guard the fix.
// This test instead synchronises on Create() itself, so turn 1 is caught
// provably INSIDE openThread with no thread row committed yet — the exact
// window the pre-fix code left unguarded. See the fix report for the RED
// run against the pre-fix handler.go proving this actually fails there.
func TestSecondTurnDuringOpenThreadCreateIsConflict(t *testing.T) {
	entered := make(chan struct{})
	gate := make(chan struct{})
	var closeGate sync.Once
	release := func() { closeGate.Do(func() { close(gate) }) }

	crp := newCreateGateRepo(entered, gate)
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "a", Stop: assistant.StopEnd}}}
	h := handlerOn(crp, p, members{"owner-1": "owner"})
	mux := http.NewServeMux()
	h.Register(mux)

	var wg sync.WaitGroup
	// Fix round 3: release the gate on cleanup (idempotent via sync.Once) so
	// a FAILED test (assertion, or the fast timeout below) still unblocks
	// whatever is stuck in Create instead of leaking those goroutines past
	// the test.
	t.Cleanup(func() { release(); wg.Wait() })

	firstCh := serveAsync(&wg, mux, turnReq("owner-1"))
	<-entered // turn 1 is provably inside openThread's Create call — no row committed yet

	secondCh := serveAsync(&wg, mux, turnReq("owner-1"))
	expectStatus(t, secondCh, http.StatusConflict, "second turn")

	release()
	wg.Wait()
	first := <-firstCh
	if first.Code != 200 {
		t.Fatalf("first turn code = %d, body=%s", first.Code, first.Body)
	}
	crp.mu.Lock()
	n := crp.createCalls
	crp.mu.Unlock()
	if n != 1 {
		t.Fatalf("createCalls = %d, want 1", n)
	}
}

// Fix round 2, finding 1: same window, for /delete and /new — both must be
// refused while a turn is inside openThread, not just while it's inside the
// model call.
func TestDeleteAndNewDuringOpenThreadCreateAreConflict(t *testing.T) {
	entered := make(chan struct{})
	gate := make(chan struct{})
	var closeGate sync.Once
	release := func() { closeGate.Do(func() { close(gate) }) }

	crp := newCreateGateRepo(entered, gate)
	p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "a", Stop: assistant.StopEnd}}}
	h := handlerOn(crp, p, members{"owner-1": "owner"})
	mux := http.NewServeMux()
	h.Register(mux)

	var wg sync.WaitGroup
	// Fix round 3: see TestSecondTurnDuringOpenThreadCreateIsConflict — same
	// cleanup-releases-the-gate reasoning applies here.
	t.Cleanup(func() { release(); wg.Wait() })

	turnCh := serveAsync(&wg, mux, turnReq("owner-1"))
	<-entered

	delCh := serveAsync(&wg, mux, actionReq("delete", "owner-1"))
	expectStatus(t, delCh, http.StatusConflict, "delete")

	newCh := serveAsync(&wg, mux, actionReq("new", "owner-1"))
	expectStatus(t, newCh, http.StatusConflict, "new")

	release()
	wg.Wait()
	turnRec := <-turnCh
	if turnRec.Code != 200 {
		t.Fatalf("turn code = %d, body=%s", turnRec.Code, turnRec.Body)
	}
	crp.mu.Lock()
	n := crp.createCalls
	crp.mu.Unlock()
	if n != 1 {
		t.Fatalf("createCalls = %d, want 1", n)
	}
}

// Fix round 1, finding 2: a MonthCost error must leave budgetLeftPct null
// (honest empty state), never a false 100%-left.
func TestThreadBudgetLeftPctNullOnMonthCostError(t *testing.T) {
	rp := newRepo()
	h := assistant.NewHandler(testDeps(errMonthCostRepo{rp}, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, threadReq("owner-1"))
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	var resp struct {
		BudgetLeftPct *int `json:"budgetLeftPct"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (body=%s)", err, rec.Body)
	}
	if resp.BudgetLeftPct != nil {
		t.Fatalf("budgetLeftPct = %d, want null", *resp.BudgetLeftPct)
	}
}

// Fix round 1, finding 4: newThread must 500 on a store error, not swallow
// it into a false 204.
func TestNewThreadInternalErrorOnLatestOpenFailure(t *testing.T) {
	rp := newRepo()
	h := assistant.NewHandler(testDeps(errLatestOpenRepo{rp}, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, actionReq("new", "owner-1"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", rec.Code)
	}
}

func TestNewThreadInternalErrorOnCloseFailure(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	h := assistant.NewHandler(testDeps(errCloseRepo{rp}, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, actionReq("new", "owner-1"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", rec.Code)
	}
}

// Fix round 1, finding 4: deleteThread must 500 on a store error too.
func TestDeleteThreadInternalErrorOnLatestOpenFailure(t *testing.T) {
	rp := newRepo()
	h := assistant.NewHandler(testDeps(errLatestOpenRepo{rp}, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, actionReq("delete", "owner-1"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", rec.Code)
	}
}

func TestDeleteThreadInternalErrorOnDeleteFailure(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	h := assistant.NewHandler(testDeps(errDeleteRepo{rp}, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, actionReq("delete", "owner-1"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", rec.Code)
	}
}

// deleteThread with nothing open is still a no-op 204 (not an error).
func TestDeleteThreadNoOpenThreadIsNoContent(t *testing.T) {
	rp := newRepo()
	h := assistant.NewHandler(testDeps(rp, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, actionReq("delete", "owner-1"))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204", rec.Code)
	}
}

// Fix round 2, finding 2 (confirmed gap of carry #1): a thread left behind
// under a DIFFERENT account by a manual ownership transfer is not this
// scope's thread to delete. openThread and GET /thread already treat it as
// "no open thread"; deleteThread must too — 204, and the stale thread must
// survive untouched (not hard-deleted out from under its real owner).
func TestDeleteThreadStaleAccountThreadIsNotDeleted(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "old-thread", ServerID: "srv", AccountID: "old-acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	h := assistant.NewHandler(testDeps(rp, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, actionReq("delete", "owner-1"))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204", rec.Code)
	}
	rp.mu.Lock()
	got, ok := rp.threads["srv/owner-1"]
	rp.mu.Unlock()
	if !ok || got.ID != "old-thread" {
		t.Fatalf("stale thread was deleted: ok=%v got=%+v", ok, got)
	}
}

// --- Task 12: escalate / solved ---

// TestEscalateSendsSupportRequestAndMarksThread: a normal escalate sends the
// note plus the tools the assistant ran to the support inbox under the
// owner's own email, and marks the thread escalated.
func TestEscalateSendsSupportRequestAndMarksThread(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	rp.Messages["t1"] = []assistant.StoredMessage{{
		ThreadID: "t1", Display: []assistant.Event{{Type: "tool_call", Tool: "get_logs"}},
	}}
	sup := &fakeSupport{}
	users := fakeUsers{"owner-1": store.User{ID: "owner-1", Email: "owner@example.com"}}
	h := assistant.NewHandler(testDepsWithSupport(rp, members{"owner-1": "owner"}, sup, users))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", `{"note":"still lagging"}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204, body=%s", rec.Code, rec.Body)
	}
	sup.mu.Lock()
	defer sup.mu.Unlock()
	if len(sup.calls) != 1 {
		t.Fatalf("SubmitSupportRequest calls = %d, want 1", len(sup.calls))
	}
	call := sup.calls[0]
	if call.Email != "owner@example.com" || call.AccountId != "acc" {
		t.Fatalf("call = %+v", call)
	}
	if !strings.Contains(call.Message, "t1") || !strings.Contains(call.Message, "get_logs") || !strings.Contains(call.Message, "still lagging") {
		t.Fatalf("message = %q", call.Message)
	}
	rp.mu.Lock()
	escalated := rp.escalated["t1"]
	rp.mu.Unlock()
	if !escalated {
		t.Fatal("thread was not marked escalated")
	}
}

// task-12-carry #1: same stale-account guard as openThread/thread/deleteThread
// -- a thread under a DIFFERENT account is never escalated for this scope.
func TestEscalateAccountMismatchIsNothingToSendYet(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "old-thread", ServerID: "srv", AccountID: "old-acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	sup := &fakeSupport{}
	users := fakeUsers{"owner-1": store.User{ID: "owner-1", Email: "owner@example.com"}}
	h := assistant.NewHandler(testDepsWithSupport(rp, members{"owner-1": "owner"}, sup, users))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", `{"note":"help"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, body=%s", rec.Code, rec.Body)
	}
	sup.mu.Lock()
	n := len(sup.calls)
	sup.mu.Unlock()
	if n != 0 {
		t.Fatalf("SubmitSupportRequest calls = %d, want 0", n)
	}
	rp.mu.Lock()
	escalated := rp.escalated["old-thread"]
	rp.mu.Unlock()
	if escalated {
		t.Fatal("stale thread was escalated")
	}
}

func TestEscalateNoThreadIsBadRequest(t *testing.T) {
	rp := newRepo()
	sup := &fakeSupport{}
	users := fakeUsers{"owner-1": store.User{ID: "owner-1", Email: "owner@example.com"}}
	h := assistant.NewHandler(testDepsWithSupport(rp, members{"owner-1": "owner"}, sup, users))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", `{}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, body=%s", rec.Code, rec.Body)
	}
}

func TestEscalateLatestOpenErrorIsInternalError(t *testing.T) {
	rp := newRepo()
	sup := &fakeSupport{}
	users := fakeUsers{"owner-1": store.User{ID: "owner-1", Email: "owner@example.com"}}
	h := assistant.NewHandler(testDepsWithSupport(errLatestOpenRepo{rp}, members{"owner-1": "owner"}, sup, users))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", `{}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", rec.Code)
	}
}

// task-12-carry #3: a ListMessages error must not send an escalation with a
// silently empty tool list -- 500, and nothing gets sent.
func TestEscalateListMessagesErrorIsInternalError(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	sup := &fakeSupport{}
	users := fakeUsers{"owner-1": store.User{ID: "owner-1", Email: "owner@example.com"}}
	h := assistant.NewHandler(testDepsWithSupport(errListMessagesRepo{rp}, members{"owner-1": "owner"}, sup, users))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", `{}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500, body=%s", rec.Code, rec.Body)
	}
	sup.mu.Lock()
	n := len(sup.calls)
	sup.mu.Unlock()
	if n != 0 {
		t.Fatalf("SubmitSupportRequest calls = %d, want 0", n)
	}
}

func TestEscalateMissingUserEmailIsInternalError(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	sup := &fakeSupport{}
	users := fakeUsers{} // no entry -> zero User, empty email
	h := assistant.NewHandler(testDepsWithSupport(rp, members{"owner-1": "owner"}, sup, users))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", `{}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500, body=%s", rec.Code, rec.Body)
	}
}

func TestEscalateSupportSendFailureIsServiceUnavailable(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	sup := &fakeSupport{err: fmt.Errorf("smtp down")}
	users := fakeUsers{"owner-1": store.User{ID: "owner-1", Email: "owner@example.com"}}
	h := assistant.NewHandler(testDepsWithSupport(rp, members{"owner-1": "owner"}, sup, users))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", `{}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503, body=%s", rec.Code, rec.Body)
	}
	rp.mu.Lock()
	escalated := rp.escalated["t1"]
	rp.mu.Unlock()
	if escalated {
		t.Fatal("thread was marked escalated despite the send failing")
	}
}

// task-12-carry #3: MarkEscalated failing AFTER the support email was
// already sent is bookkeeping only -- the human has the message -- so
// escalate still returns 204.
func TestEscalateMarkEscalatedFailureStillReturnsNoContent(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	sup := &fakeSupport{}
	users := fakeUsers{"owner-1": store.User{ID: "owner-1", Email: "owner@example.com"}}
	h := assistant.NewHandler(testDepsWithSupport(errMarkEscalatedRepo{rp}, members{"owner-1": "owner"}, sup, users))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", `{}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204, body=%s", rec.Code, rec.Body)
	}
	sup.mu.Lock()
	n := len(sup.calls)
	sup.mu.Unlock()
	if n != 1 {
		t.Fatalf("SubmitSupportRequest calls = %d, want 1", n)
	}
}

func TestSolvedSetsFlag(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	h := assistant.NewHandler(testDeps(rp, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("solved", "owner-1", `{"solved":true}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204, body=%s", rec.Code, rec.Body)
	}
	rp.mu.Lock()
	got, ok := rp.solved["t1"]
	rp.mu.Unlock()
	if !ok || !got {
		t.Fatalf("solved recorded = %v, ok=%v, want true/true", got, ok)
	}
}

func TestSolvedFalseSetsFlag(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	h := assistant.NewHandler(testDeps(rp, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("solved", "owner-1", `{"solved":false}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204, body=%s", rec.Code, rec.Body)
	}
	rp.mu.Lock()
	got, ok := rp.solved["t1"]
	rp.mu.Unlock()
	if !ok || got {
		t.Fatalf("solved recorded = %v, ok=%v, want false/true", got, ok)
	}
}

// task-12-carry #1: same stale-account guard as escalate.
func TestSolvedAccountMismatchIsNoConversation(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "old-thread", ServerID: "srv", AccountID: "old-acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	h := assistant.NewHandler(testDeps(rp, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("solved", "owner-1", `{"solved":true}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, body=%s", rec.Code, rec.Body)
	}
	rp.mu.Lock()
	_, ok := rp.solved["old-thread"]
	rp.mu.Unlock()
	if ok {
		t.Fatal("stale thread was marked solved")
	}
}

func TestSolvedNoThreadIsBadRequest(t *testing.T) {
	rp := newRepo()
	h := assistant.NewHandler(testDeps(rp, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("solved", "owner-1", `{"solved":true}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, body=%s", rec.Code, rec.Body)
	}
}

func TestSolvedLatestOpenErrorIsInternalError(t *testing.T) {
	rp := newRepo()
	h := assistant.NewHandler(testDeps(errLatestOpenRepo{rp}, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("solved", "owner-1", `{"solved":true}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", rec.Code)
	}
}

func TestSolvedMissingBodyIsBadRequest(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	h := assistant.NewHandler(testDeps(rp, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("solved", "owner-1", `{}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, body=%s", rec.Code, rec.Body)
	}
}

func TestSolvedSetSolvedErrorIsInternalError(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	h := assistant.NewHandler(testDeps(errSetSolvedRepo{rp}, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("solved", "owner-1", `{"solved":true}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", rec.Code)
	}
}

// --- Final review F2: a provider/model change strands no thread ---

// A thread written by another provider or model cannot be continued: its
// thinking blocks are bound to the model that produced them, and its
// operator-channel messages are rejected by a model without that channel. A
// turn closes it and opens a fresh thread for the current provider/model —
// the same treatment as a stale-account thread.
func TestTurnOnThreadFromAnotherModelOpensAFreshThread(t *testing.T) {
	for name, old := range map[string]store.AssistantThread{
		"model":    {Provider: "fake", Model: "old-model"},
		"provider": {Provider: "other-provider", Model: "fake-model"},
	} {
		t.Run(name, func(t *testing.T) {
			rp := newRepo()
			old.ID, old.ServerID, old.AccountID, old.UserID = "old-thread", "srv", "acc", "owner-1"
			rp.threads["srv/owner-1"] = old
			rp.Messages["old-thread"] = []assistant.StoredMessage{{ThreadID: "old-thread", Role: "user", Raw: []byte(`{"role":"user","text":"before"}`),
				Display: []assistant.Event{{Type: "user", Text: "before"}}}}
			p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "fresh", Stop: assistant.StopEnd}}}
			mux := http.NewServeMux()
			handlerOn(rp, p, members{"owner-1": "owner"}).Register(mux)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, turnReq("owner-1"))
			if rec.Code != 200 {
				t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
			}
			rp.mu.Lock()
			got, closed := rp.threads["srv/owner-1"], rp.closed["old-thread"]
			rp.mu.Unlock()
			if got.ID == "old-thread" || got.Provider != "fake" || got.Model != "fake-model" || !closed {
				t.Fatalf("thread = %+v, old closed = %v; want a fresh fake/fake-model thread and the old one closed", got, closed)
			}
			if len(p.Requests) != 1 || len(p.Requests[0].History) != 1 {
				t.Fatalf("the old thread's history reached the new model: %+v", p.Requests)
			}
		})
	}
}

// GET /thread must not show a transcript the next turn will not continue.
func TestThreadHidesThreadFromAnotherModel(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "old-thread", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "old-model"}
	rp.Messages["old-thread"] = []assistant.StoredMessage{{ThreadID: "old-thread", Display: []assistant.Event{{Type: "user", Text: "before"}}}}
	mux := http.NewServeMux()
	handlerOn(rp, &assistanttest.Provider{}, members{"owner-1": "owner"}).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, threadReq("owner-1"))
	var resp struct {
		ThreadID string            `json:"threadId"`
		Events   []assistant.Event `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != 200 {
		t.Fatalf("code=%d decode=%v body=%s", rec.Code, err, rec.Body)
	}
	if resp.ThreadID != "" || len(resp.Events) != 0 {
		t.Fatalf("a thread from another model was shown: %+v", resp)
	}
}

// Positive control for the guard above: a thread of the current provider and
// model is shown as before.
func TestThreadShowsThreadFromTheCurrentModel(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	rp.Messages["t1"] = []assistant.StoredMessage{{ThreadID: "t1", Display: []assistant.Event{{Type: "user", Text: "before"}}}}
	mux := http.NewServeMux()
	handlerOn(rp, &assistanttest.Provider{}, members{"owner-1": "owner"}).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, threadReq("owner-1"))
	var resp struct {
		ThreadID string            `json:"threadId"`
		Events   []assistant.Event `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ThreadID != "t1" || len(resp.Events) != 1 {
		t.Fatalf("current-model thread not shown: err=%v resp=%+v", err, resp)
	}
}

// --- Final review F5: body caps sit above what the panel forwards ---

// The panel forwards up to 8,000 UTF-16 code units of turn text
// (route.ts .slice(0, 8000)). JSON-encoded, that is up to 2 bytes each for
// Cyrillic, 3 for CJK, and 6 for a control character escaped as \u00XX — all
// must fit the turn body cap, or the owner sees "unavailable".
func TestTurnAcceptsThePanelsLongestText(t *testing.T) {
	for name, unit := range map[string]string{"cyrillic": "ж", "cjk": "日", "escaped-control": "\x1b"} {
		t.Run(name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]string{"text": strings.Repeat(unit, 8000)})
			r := httptest.NewRequest(http.MethodPost, "/v1/servers/srv/assistant/turn", strings.NewReader(string(body)))
			r.Header.Set("x-api-key", "svc")
			r.Header.Set("X-Account-Id", "acc")
			r.Header.Set("X-User-Id", "owner-1")
			p := &assistanttest.Provider{Replies: []assistant.ProviderReply{{Text: "ok", Stop: assistant.StopEnd}}}
			rec := httptest.NewRecorder()
			handler(p, members{"owner-1": "owner"}).ServeHTTP(rec, r)
			if rec.Code != 200 {
				t.Fatalf("%d-byte body refused: code=%d body=%s", len(body), rec.Code, rec.Body)
			}
		})
	}
}

// Same for escalate's 4,000-unit note slice: pasted console output carries
// ANSI escape bytes, each 6 bytes JSON-encoded. Over the cap, the note was
// silently dropped to "(no note)".
func TestEscalateKeepsThePanelsLongestNote(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	sup := &fakeSupport{}
	users := fakeUsers{"owner-1": store.User{ID: "owner-1", Email: "owner@example.com"}}
	mux := http.NewServeMux()
	assistant.NewHandler(testDepsWithSupport(rp, members{"owner-1": "owner"}, sup, users)).Register(mux)
	note := strings.Repeat("\x1b", 4000)
	body, _ := json.Marshal(map[string]string{"note": note})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", string(body)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d, body=%s", rec.Code, rec.Body)
	}
	sup.mu.Lock()
	defer sup.mu.Unlock()
	if len(sup.calls) != 1 || !strings.Contains(sup.calls[0].Message, note) {
		t.Fatalf("the %d-byte note did not reach support intact", len(body))
	}
}

// Re-review of the final fix wave: after a provider/model change GET /thread
// hides the old thread, so escalate and solved must not act on it either.
func TestEscalateThreadFromAnotherModelIsNothingToSendYet(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "old-thread", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "old-model"}
	sup := &fakeSupport{}
	users := fakeUsers{"owner-1": store.User{ID: "owner-1", Email: "owner@example.com"}}
	h := assistant.NewHandler(testDepsWithSupport(rp, members{"owner-1": "owner"}, sup, users))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("escalate", "owner-1", `{"note":"help"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, body=%s", rec.Code, rec.Body)
	}
	sup.mu.Lock()
	n := len(sup.calls)
	sup.mu.Unlock()
	rp.mu.Lock()
	escalated := rp.escalated["old-thread"]
	rp.mu.Unlock()
	if n != 0 || escalated {
		t.Fatalf("hidden thread escalated: support calls=%d marked=%v", n, escalated)
	}
}

func TestSolvedThreadFromAnotherModelIsNoConversation(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "old-thread", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "other", Model: "fake-model"}
	h := assistant.NewHandler(testDeps(rp, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("solved", "owner-1", `{"solved":true}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, body=%s", rec.Code, rec.Body)
	}
	rp.mu.Lock()
	_, ok := rp.solved["old-thread"]
	rp.mu.Unlock()
	if ok {
		t.Fatal("hidden thread was marked solved")
	}
}

// Delete deliberately ignores the model guard: the hidden thread is still the
// owner's data and delete is their only way to remove it early.
func TestDeleteRemovesThreadFromAnotherModel(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "old-thread", ServerID: "srv", AccountID: "acc", UserID: "owner-1", Provider: "fake", Model: "old-model"}
	h := assistant.NewHandler(testDeps(rp, members{"owner-1": "owner"}))
	mux := http.NewServeMux()
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, bodyActionReq("delete", "owner-1", `{}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204, body=%s", rec.Code, rec.Body)
	}
	rp.mu.Lock()
	_, still := rp.threads["srv/owner-1"]
	rp.mu.Unlock()
	if still {
		t.Fatal("thread from another model was not deleted")
	}
}

// GET /thread's account guard in isolation: same provider and model, stale
// account (manual ownership transfer) — still hidden.
func TestThreadHidesThreadFromAnotherAccount(t *testing.T) {
	rp := newRepo()
	rp.threads["srv/owner-1"] = store.AssistantThread{ID: "old-thread", ServerID: "srv", AccountID: "old-acc", UserID: "owner-1", Provider: "fake", Model: "fake-model"}
	rp.Messages["old-thread"] = []assistant.StoredMessage{{ThreadID: "old-thread", Display: []assistant.Event{{Type: "user", Text: "before"}}}}
	mux := http.NewServeMux()
	handlerOn(rp, &assistanttest.Provider{}, members{"owner-1": "owner"}).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, threadReq("owner-1"))
	var resp struct {
		ThreadID string            `json:"threadId"`
		Events   []assistant.Event `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != 200 {
		t.Fatalf("code=%d decode=%v body=%s", rec.Code, err, rec.Body)
	}
	if resp.ThreadID != "" || len(resp.Events) != 0 {
		t.Fatalf("a thread from another account was shown: %+v", resp)
	}
}
