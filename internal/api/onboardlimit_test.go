package api

import (
	"net/http"
	"testing"
	"time"
)

func TestWindowLimiterAllowsUpToLimitThenBlocks(t *testing.T) {
	now := time.Unix(0, 0)
	l := newWindowLimiter(2, time.Hour)
	l.now = func() time.Time { return now }
	if !l.allow("ip") {
		t.Fatal("1st should pass")
	}
	if !l.allow("ip") {
		t.Fatal("2nd should pass")
	}
	if l.allow("ip") {
		t.Fatal("3rd should be blocked within the window")
	}
	now = now.Add(time.Hour + time.Second) // window elapsed
	if !l.allow("ip") {
		t.Fatal("should pass after the window resets")
	}
}

// TestWindowLimiterAllowAtReportsRetryAfter: once blocked, allowAt must report
// the time remaining until THIS key's window resets — not the full window
// length — so handlers can send an accurate Retry-After.
func TestWindowLimiterAllowAtReportsRetryAfter(t *testing.T) {
	now := time.Unix(0, 0)
	l := newWindowLimiter(1, time.Hour)
	l.now = func() time.Time { return now }
	if ok, _ := l.allowAt("ip"); !ok {
		t.Fatal("1st should pass")
	}
	now = now.Add(10 * time.Minute)
	ok, retryAfter := l.allowAt("ip")
	if ok {
		t.Fatal("2nd should be blocked within the window")
	}
	if want := 50 * time.Minute; retryAfter != want {
		t.Fatalf("retryAfter = %v, want %v", retryAfter, want)
	}
	// allow() must keep working (used directly by existing callers/tests).
	if l.allow("ip") {
		t.Fatal("allow() should still report blocked")
	}
}

func TestRetryAfterHeaderRoundsUpAndFloorsAtOneSecond(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{90 * time.Second, "90"},
		{59500 * time.Millisecond, "60"}, // ceil, never under-promise
		{0, "1"},                         // floor at 1: 0 would mean "retry now" and busy-loop
		{-5 * time.Second, "1"},          // clock skew must not go negative
	}
	for _, c := range cases {
		if got := retryAfterHeader(c.d); got != c.want {
			t.Fatalf("retryAfterHeader(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestClientIPRightmostTrustedHop(t *testing.T) {
	r := &http.Request{Header: http.Header{}, RemoteAddr: "10.0.0.9:1234"}
	r.Header.Set("X-Forwarded-For", "1.1.1.1, 2.2.2.2, 3.3.3.3")
	if got := clientIP(r, 1); got != "3.3.3.3" {
		t.Fatalf("hops=1 got %q want 3.3.3.3", got)
	}
	if got := clientIP(r, 2); got != "2.2.2.2" {
		t.Fatalf("hops=2 got %q want 2.2.2.2", got)
	}
	r2 := &http.Request{Header: http.Header{}, RemoteAddr: "10.0.0.9:1234"}
	if got := clientIP(r2, 1); got != "10.0.0.9" {
		t.Fatalf("no XFF got %q want 10.0.0.9", got)
	}
}
