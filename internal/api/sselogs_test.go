package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mchost/internal/store"
)

// sseCallbackRouter wraps fakeRouter and delegates ServerLogs to a user function.
// logsFn returning (nil, "", true, nil) causes the SSE handler to exit cleanly.
type sseCallbackRouter struct {
	fakeRouter
	logsFn func(ctx context.Context, id, cursor string, tail int) ([]string, string, bool, error)
}

func (r *sseCallbackRouter) ServerLogs(ctx context.Context, id, cursor string, tail int) ([]string, string, bool, error) {
	if r.logsFn != nil {
		return r.logsFn(ctx, id, cursor, tail)
	}
	return nil, "", true, nil // missing=true → handler exits immediately
}

// sseBlockingRouter blocks ServerLogs until gate is closed. Used to hold
// concurrency slots open so the cap test can verify the 429 path.
type sseBlockingRouter struct {
	fakeRouter
	gate    chan struct{} // close to unblock all blocked goroutines
	entered chan struct{} // receives struct{}{} each time a goroutine enters ServerLogs
}

func (r *sseBlockingRouter) ServerLogs(_ context.Context, _, _ string, _ int) ([]string, string, bool, error) {
	r.entered <- struct{}{} // signal: goroutine is inside ServerLogs, slot already held
	<-r.gate                // block until gate is closed (or test ends)
	return nil, "", true, nil
}

// sseTestSvc builds a minimal Service suitable for SSE handler tests.
func sseTestSvc(fc *fakeCache, fr RouterPort) *Service {
	return NewService(fc, &fakeCtl{}, &fakeBilling{}, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}}, nil, &fakeBackupStore{},
		nil, nil, &fakeMembers{}, 0, 0, 0, "", nil, nil, false, "", nil, 0, fr)
}

// sseResolver is a KeyResolver where "ttk_good" maps to account "acct-1" with servers:read.
func sseResolver() KeyResolver {
	return func(_ context.Context, secret string) (string, []string, bool) {
		if secret == "ttk_good" {
			return "acct-1", []string{ScopeServersRead}, true
		}
		return "", nil, false
	}
}

// sseReq creates a recorder+request pair for the SSE log stream endpoint.
func sseReq(id string) (*httptest.ResponseRecorder, *http.Request) {
	return sseReqQ(id, "")
}

func sseReqQ(id, query string) (*httptest.ResponseRecorder, *http.Request) {
	url := "/v1/servers/" + id + "/logs/stream"
	if query != "" {
		url += "?" + query
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", url, nil)
	r.SetPathValue("id", id)
	r.Header.Set("X-Api-Key", "ttk_good")
	return w, r
}

// TestSSEStreamFramesLines verifies that lines from the backlog call are written
// as SSE data frames before the handler exits on missing=true.
func TestSSEStreamFramesLines(t *testing.T) {
	fr := &sseCallbackRouter{
		logsFn: func(_ context.Context, _, cursor string, _ int) ([]string, string, bool, error) {
			if cursor == "" {
				// Backlog call: return lines + missing=true so handler exits without polling.
				return []string{"a", "b"}, "ts1", true, nil
			}
			return nil, "", true, nil
		},
	}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1"},
	}}

	svc := sseTestSvc(fc, fr)
	handler := svc.SSELogHandler(sseResolver(), nil)

	w, r := sseReq("s1")
	handler(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "data: a\n\n") {
		t.Fatalf("missing 'data: a\\n\\n' in body: %q", body)
	}
	if !strings.Contains(body, "data: b\n\n") {
		t.Fatalf("missing 'data: b\\n\\n' in body: %q", body)
	}
}

// TestSSEClampsTail verifies that ?tail=99999 is clamped to sseMaxTail (1000)
// before being passed to Router.ServerLogs.
func TestSSEClampsTail(t *testing.T) {
	var gotTail int
	var once sync.Once

	fr := &sseCallbackRouter{
		logsFn: func(_ context.Context, _, _ string, tail int) ([]string, string, bool, error) {
			once.Do(func() { gotTail = tail })
			return nil, "", true, nil // exit after first call
		},
	}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1"},
	}}

	svc := sseTestSvc(fc, fr)
	handler := svc.SSELogHandler(sseResolver(), nil)

	w, r := sseReqQ("s1", "tail=99999")
	handler(w, r)

	if gotTail != sseMaxTail {
		t.Fatalf("tail should be clamped to %d, got %d", sseMaxTail, gotTail)
	}
}

// TestSSEForeignServer404 verifies that a server owned by a different account
// returns 404 (anti-IDOR: existence is not leaked to foreign keys).
func TestSSEForeignServer404(t *testing.T) {
	fr := &sseCallbackRouter{} // ServerLogs should never be called
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "other-account"}, // key's account is "acct-1"
	}}

	svc := sseTestSvc(fc, fr)
	handler := svc.SSELogHandler(sseResolver(), nil)

	w, r := sseReq("s1")
	handler(w, r)

	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for foreign server, got %d", w.Code)
	}
}

// TestSSEConcurrencyCap verifies that opening more than maxConcurrentLogStreams
// concurrent streams for the same key returns 429 on the excess attempt.
func TestSSEConcurrencyCap(t *testing.T) {
	const maxStreams = 3

	gate := make(chan struct{})
	entered := make(chan struct{}, maxStreams+4) // buffered so goroutines don't block on signal
	var wg sync.WaitGroup

	fr := &sseBlockingRouter{gate: gate, entered: entered}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1"},
	}}

	svc := sseTestSvc(fc, fr)
	svc.SetSSEConfig(maxStreams, 30*time.Minute, time.Millisecond)
	handler := svc.SSELogHandler(sseResolver(), nil)

	// Start maxStreams goroutines; wait for each to enter ServerLogs (slot is held).
	for i := 0; i < maxStreams; i++ {
		wg.Add(1)
		w, r := sseReq("s1")
		go func() {
			defer wg.Done()
			handler(w, r)
		}()
		<-entered // wait until goroutine is inside ServerLogs, slot definitely held
	}

	// The (maxStreams+1)-th stream must be rejected with 429.
	w4, r4 := sseReq("s1")
	handler(w4, r4) // runs synchronously; should return immediately with 429

	close(gate) // release all blocked goroutines
	wg.Wait()   // wait for goroutines to finish (avoids race-detector warnings)

	if w4.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for over-cap stream, got %d", w4.Code)
	}
}

// TestSSEPerAccountCap verifies that a single account cannot bypass the per-key
// cap by holding many API keys. When more than sseDefaultMaxStreamsPerAccount
// concurrent streams are open for one account (across distinct keys), the excess
// request receives 429.
func TestSSEPerAccountCap(t *testing.T) {
	const acctCap = sseDefaultMaxStreamsPerAccount

	gate := make(chan struct{})
	entered := make(chan struct{}, acctCap+4)
	var wg sync.WaitGroup

	fr := &sseBlockingRouter{gate: gate, entered: entered}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", State: "running"},
	}}

	svc := sseTestSvc(fc, fr)
	// Per-key cap set to 25 — well above acctCap — so per-key is never the binding constraint.
	svc.SetSSEConfig(25, 30*time.Minute, time.Millisecond)

	// Resolver: any key of the form "ttk_kN" resolves to the same account.
	resolver := func(_ context.Context, secret string) (string, []string, bool) {
		if strings.HasPrefix(secret, "ttk_k") {
			return "acct-1", []string{ScopeServersRead}, true
		}
		return "", nil, false
	}
	handler := svc.SSELogHandler(resolver, nil)

	// Open acctCap streams using distinct keys; wait for each to hold its slot.
	for i := 0; i < acctCap; i++ {
		wg.Add(1)
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/v1/servers/s1/logs/stream", nil)
		r.SetPathValue("id", "s1")
		r.Header.Set("X-Api-Key", fmt.Sprintf("ttk_k%d", i))
		go func() {
			defer wg.Done()
			handler(w, r)
		}()
		<-entered // goroutine is inside ServerLogs; both per-key and per-account slots are held
	}

	// (acctCap+1)-th stream: different key, same account — must be rejected with 429.
	wOver := httptest.NewRecorder()
	rOver := httptest.NewRequest("GET", "/v1/servers/s1/logs/stream", nil)
	rOver.SetPathValue("id", "s1")
	rOver.Header.Set("X-Api-Key", fmt.Sprintf("ttk_k%d", acctCap))
	handler(wOver, rOver) // synchronous; should return immediately

	close(gate)
	wg.Wait()

	if wOver.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for over-account-cap stream, got %d", wOver.Code)
	}
}

// TestSSENotRunningClosesAfterBacklog verifies that a non-running (hibernated,
// stopped, starting, etc.) server delivers the backlog and then closes the SSE
// stream without entering the cursor-poll loop.
func TestSSENotRunningClosesAfterBacklog(t *testing.T) {
	pollCalled := false
	fr := &sseCallbackRouter{
		logsFn: func(_ context.Context, _, cursor string, _ int) ([]string, string, bool, error) {
			if cursor == "" {
				// Backlog call: container exists (missing=false) but server is hibernated.
				return []string{"startup log", "world loaded"}, "ts1", false, nil
			}
			// Any poll call is a bug — the handler must not reach the poll loop.
			pollCalled = true
			return nil, "", true, nil
		},
	}
	fc := &fakeCache{m: map[string]store.Server{
		"s1": {ID: "s1", AccountID: "acct-1", State: "hibernated"},
	}}

	svc := sseTestSvc(fc, fr)
	svc.SetSSEConfig(3, 30*time.Minute, time.Millisecond)
	handler := svc.SSELogHandler(sseResolver(), nil)

	w, r := sseReq("s1")
	handler(w, r) // must return promptly

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "data: startup log\n\n") {
		t.Fatalf("missing backlog line in body: %q", body)
	}
	if !strings.Contains(body, "data: world loaded\n\n") {
		t.Fatalf("missing backlog line in body: %q", body)
	}
	if pollCalled {
		t.Fatal("poll loop executed for a non-running server")
	}
}
