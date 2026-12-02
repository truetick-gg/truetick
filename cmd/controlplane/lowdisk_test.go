package main

import (
	"sync"
	"testing"
	"time"
)

// The disk gate refuses on every wake attempt, and a full node gets hammered:
// one incident logged 344 wake attempts in under three hours. Alerting on each
// refusal would bury the operator and get the channel muted — which is the same
// as having no alert. First refusal pages; the rest stay quiet until the
// cooldown expires.
func TestLowDiskAlertPagesOnceThenThrottles(t *testing.T) {
	var mu sync.Mutex
	var pages []string
	now := time.Unix(0, 0)

	alert := newLowDiskAlerter(time.Hour, func() time.Time { return now },
		func(subject, body string) {
			mu.Lock()
			defer mu.Unlock()
			pages = append(pages, subject)
		})

	for i := 0; i < 50; i++ {
		alert(900, 5000)
	}

	mu.Lock()
	got := len(pages)
	mu.Unlock()
	if got != 1 {
		t.Fatalf("50 refusals produced %d pages, want 1", got)
	}
}

func TestLowDiskAlertPagesAgainAfterCooldown(t *testing.T) {
	var mu sync.Mutex
	var pages []string
	now := time.Unix(0, 0)

	alert := newLowDiskAlerter(time.Hour, func() time.Time { return now },
		func(subject, body string) {
			mu.Lock()
			defer mu.Unlock()
			pages = append(pages, subject)
		})

	alert(900, 5000)
	now = now.Add(30 * time.Minute)
	alert(900, 5000) // still inside the cooldown
	now = now.Add(31 * time.Minute)
	alert(900, 5000) // cooldown expired: the node is STILL full, page again

	mu.Lock()
	got := len(pages)
	mu.Unlock()
	if got != 2 {
		t.Fatalf("got %d pages, want 2 (one per cooldown window)", got)
	}
}

// The page has to carry the numbers: "low on disk" without how low tells the
// operator nothing about whether this is minutes or days away from stopping
// every start on the node.
func TestLowDiskAlertCarriesTheNumbers(t *testing.T) {
	var subject, body string
	now := time.Unix(0, 0)
	alert := newLowDiskAlerter(time.Hour, func() time.Time { return now },
		func(s, b string) { subject, body = s, b })

	alert(900, 5000)

	if subject == "" {
		t.Fatal("no page emitted")
	}
	for _, want := range []string{"900", "5000"} {
		if !contains(body, want) {
			t.Errorf("body omits %q:\n%s", want, body)
		}
	}
	// The consequence: starts and wakes are already being refused.
	if !contains(body, "refus") {
		t.Errorf("body does not say starts are being refused:\n%s", body)
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle || indexOf(haystack, needle) >= 0)
}

func indexOf(h, n string) int {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return i
		}
	}
	return -1
}
