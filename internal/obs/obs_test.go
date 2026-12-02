package obs

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestPingerEmptyURLNoOp(t *testing.T) {
	// Empty URL → inert: calling the returned func must not panic and must make
	// no request. (Nothing to assert beyond "doesn't blow up".)
	Pinger("")()
}

func TestPingerHitsURL(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		atomic.AddInt32(&hits, 1)
	}))
	defer srv.Close()

	Pinger(srv.URL)()

	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("expected exactly 1 ping, got %d", got)
	}
}

func TestPingerSwallowsErrors(t *testing.T) {
	// A dead-man-switch ping is best-effort: an unreachable URL must never panic
	// or block the caller (the billing/quota loop must keep running).
	Pinger("http://127.0.0.1:0/")()
}

func TestInitInertWithoutDSN(t *testing.T) {
	t.Setenv("SENTRY_DSN", "")
	flush := Init("test", "")
	if flush == nil {
		t.Fatal("Init must return a non-nil flush func even when disabled")
	}
	flush() // must not panic
	if Enabled() {
		t.Fatal("Enabled() must be false without SENTRY_DSN")
	}
}

func TestRecoverRepanics(t *testing.T) {
	// Recover reports the panic then RE-PANICS so the existing "unrecovered panic
	// crashes the process → docker restart" semantics are preserved.
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("Recover must re-panic")
		}
		if r != "boom" {
			t.Fatalf("expected re-panic value %q, got %v", "boom", r)
		}
	}()
	func() {
		defer Recover("test")
		panic("boom")
	}()
}

func TestRecoverNoPanicIsNoOp(t *testing.T) {
	func() {
		defer Recover("test")
	}()
	// Reaching this line means a no-panic defer did not spuriously panic.
}

func TestCaptureNilIsSafe(t *testing.T) {
	Capture(nil) // disabled + nil err → no-op, no panic
}

func TestHTTPMiddlewareDisabledStillServes(t *testing.T) {
	// With Sentry disabled the middleware is a pass-through: the inner handler
	// must still run (no swallowed requests when error tracking is off).
	called := false
	inner := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
	wrapped := HTTPMiddleware(inner)
	if wrapped == nil {
		t.Fatal("HTTPMiddleware returned nil")
	}
	srv := httptest.NewServer(wrapped)
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_ = resp.Body.Close()
	if !called {
		t.Fatal("inner handler was not invoked through the disabled middleware")
	}
}
