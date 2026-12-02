package main

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestParseUploadSize(t *testing.T) {
	mk := func(v string) http.Header {
		h := http.Header{}
		if v != "" {
			h.Set("x-upload-size", v)
		}
		return h
	}
	cases := []struct {
		in   string
		want int64
	}{
		{"14529653", 14529653},
		{"", 0},    // absent → unknown
		{"0", 0},   // explicit zero → unknown
		{"-5", 0},  // negative → unknown
		{"abc", 0}, // garbage → unknown
	}
	for _, c := range cases {
		if got := parseUploadSize(mk(c.in)); got != c.want {
			t.Fatalf("parseUploadSize(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

// TestCrashAlertDedup mirrors ControlServer.notifyCrash's cooldown semantics
// (internal/clustersvc/controlserver_test.go's TestReportStateCrashNotifies):
// an identical (id, reason) repeat inside cooldown is suppressed, a different
// reason or a different server id is not, and the window reopens once the
// cooldown, measured from the last ALLOWED alert, has elapsed. Regression
// coverage for fix round 1 (Important I-3): the local reconciler's
// OnCrashDetected hook had no suppression at all. A single crash is only
// ever detected once — the reconciler repairs the state (running ->
// hibernated) in the SAME reconcile pass that detects it, so the next pass
// takes the consistent branch and never re-fires for that crash. What
// lacked suppression was a genuinely NEW crash detection (e.g. a fresh
// wake→crash episode after the server was restarted) landing a
// byte-identical reason — same exit code, same stable-or-empty log tail —
// within cooldown of a prior one. Being keyed on (id, reason), this dedup
// does NOT collapse alerts across different servers — see the "different
// server must be allowed independently" case below, which is the intended
// behaviour, not a gap: a host reboot flipping many servers at once is
// still one distinct incident per server.
func TestCrashAlertDedup(t *testing.T) {
	now := time.Unix(1700000000, 0)
	nowFn := func() time.Time { return now }
	d := newCrashAlertDedup(10*time.Minute, nowFn)

	if !d.allow("s1", "crash: exit 255") {
		t.Fatal("first alert for s1 must be allowed")
	}
	if d.allow("s1", "crash: exit 255") {
		t.Fatal("identical repeat inside cooldown must be suppressed")
	}
	// A different reason for the same server is a new event, not a repeat.
	if !d.allow("s1", "crash: exit 1") {
		t.Fatal("different reason for s1 must be allowed")
	}
	// An independent server must not be suppressed by s1's mark.
	if !d.allow("s2", "crash: exit 255") {
		t.Fatal("different server must be allowed independently")
	}
	// Still within cooldown of the "exit 1" mark just set on s1.
	if d.allow("s1", "crash: exit 1") {
		t.Fatal("repeat still inside cooldown must be suppressed")
	}

	// Past the cooldown (measured from the last ALLOWED s1/"exit 1" alert) —
	// allowed again.
	now = now.Add(11 * time.Minute)
	if !d.allow("s1", "crash: exit 1") {
		t.Fatal("repeat after cooldown must be allowed")
	}
}

// TestCrashAlertDedupConcurrent exercises allow() from many goroutines at
// once — OnCrashDetected can, in principle, be invoked for several servers
// without external synchronization, so the dedup map must not race. Run with
// `-race` to make this test meaningful.
func TestCrashAlertDedupConcurrent(t *testing.T) {
	d := newCrashAlertDedup(10*time.Minute, time.Now)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d.allow(fmt.Sprintf("s%d", i%5), "crash: exit 1")
		}(i)
	}
	wg.Wait()
}
