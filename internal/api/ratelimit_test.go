package api

import (
	"fmt"
	"testing"
	"time"
)

func TestRateLimiterBurstAndRefill(t *testing.T) {
	rl := NewRateLimiter(60) // 1/sec, burst 60
	clock := time.Unix(1000, 0)
	rl.now = func() time.Time { return clock }

	// Burst: first 60 allowed, 61st denied.
	for i := 0; i < 60; i++ {
		if !rl.Allow("k1") {
			t.Fatalf("burst token %d denied", i)
		}
	}
	if rl.Allow("k1") {
		t.Fatal("61st request should be denied (bucket empty)")
	}
	// Refill: advance 2s → 2 tokens back.
	clock = clock.Add(2 * time.Second)
	if !rl.Allow("k1") || !rl.Allow("k1") {
		t.Fatal("expected 2 refilled tokens")
	}
	if rl.Allow("k1") {
		t.Fatal("3rd after 2s refill should be denied")
	}
}

func TestRateLimiterPerKeyIsolation(t *testing.T) {
	rl := NewRateLimiter(1)
	clock := time.Unix(1000, 0)
	rl.now = func() time.Time { return clock }
	if !rl.Allow("a") || !rl.Allow("b") {
		t.Fatal("distinct keys share a bucket")
	}
	if rl.Allow("a") {
		t.Fatal("key a should be limited independently")
	}
}

func TestRateLimiterDisabled(t *testing.T) {
	rl := NewRateLimiter(0)
	for i := 0; i < 1000; i++ {
		if !rl.Allow("k") {
			t.Fatal("perMin<=0 must always allow")
		}
	}
}

func TestRateLimiterEvict(t *testing.T) {
	rl := NewRateLimiter(10)
	clock := time.Unix(1000, 0)
	rl.now = func() time.Time { return clock }
	rl.Allow("old")
	clock = clock.Add(10 * time.Minute)
	rl.Allow("fresh")
	rl.Evict(5 * time.Minute) // drops "old" (idle 10m), keeps "fresh"
	if _, ok := rl.buckets["old"]; ok {
		t.Fatal("old bucket not evicted")
	}
	if _, ok := rl.buckets["fresh"]; !ok {
		t.Fatal("fresh bucket wrongly evicted")
	}
}

// TestRateLimiterCapNeverExceeded verifies that adding many distinct keys never
// causes the bucket map to grow past maxEntries.
func TestRateLimiterCapNeverExceeded(t *testing.T) {
	rl := NewRateLimiter(60)
	clock := time.Unix(1000, 0)
	rl.now = func() time.Time { return clock }
	rl.maxEntries = 5

	for i := 0; i < 50; i++ {
		rl.Allow(fmt.Sprintf("k%d", i))
		if got := len(rl.buckets); got > 5 {
			t.Fatalf("bucket count %d exceeded maxEntries=5 after inserting key k%d", got, i)
		}
	}
	if got := len(rl.buckets); got != 5 {
		t.Fatalf("want exactly 5 buckets at end, got %d", got)
	}
}

// TestRateLimiterCapPreservesActiveKey verifies that a recently-active key is
// not evicted when the map fills: the oldest-by-last-seen entry is evicted first.
func TestRateLimiterCapPreservesActiveKey(t *testing.T) {
	rl := NewRateLimiter(60)
	clock := time.Unix(1000, 0)
	rl.now = func() time.Time { return clock }
	rl.maxEntries = 2

	// Seed two old buckets at t=1000.
	rl.Allow("old1")
	rl.Allow("old2")
	if got := len(rl.buckets); got != 2 {
		t.Fatalf("expected 2 seed buckets, got %d", got)
	}

	// Advance clock; "active" arrives and evicts one of the old entries.
	clock = clock.Add(time.Minute) // t=1060
	rl.Allow("active")
	if got := len(rl.buckets); got > 2 {
		t.Fatalf("cap exceeded after first eviction: %d buckets", got)
	}
	if _, ok := rl.buckets["active"]; !ok {
		t.Fatal("active key missing immediately after insertion")
	}

	// Advance clock again and refresh "active". The surviving old key (last=1000)
	// is now much older than "active" (last=1120).
	clock = clock.Add(time.Minute) // t=1120
	rl.Allow("active")             // updates active.last → 1120

	// A new key arrives: the map is full; the surviving old key (last=1000) must
	// be evicted, not "active" (last=1120).
	rl.Allow("newcomer")
	if got := len(rl.buckets); got > 2 {
		t.Fatalf("cap exceeded after second eviction: %d buckets", got)
	}
	if _, ok := rl.buckets["active"]; !ok {
		t.Fatal("active key was wrongly evicted — oldest-by-last-seen should have been chosen")
	}
}
