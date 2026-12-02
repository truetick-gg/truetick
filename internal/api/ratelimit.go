package api

import (
	"sync"
	"time"
)

// RateLimiter is an in-process per-key token bucket. perMin tokens/minute, burst
// cap == perMin. Single control-node only (a multi-node deployment would need a
// shared store). perMin <= 0 disables limiting.
type RateLimiter struct {
	mu         sync.Mutex
	perMin     int
	maxEntries int // hard cap on live buckets; 0 = unlimited
	buckets    map[string]*tokenBucket
	now        func() time.Time
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

// NewRateLimiter returns a limiter with a default bucket cap of 50 000 entries.
// The cap prevents memory exhaustion from a flood of distinct (bogus) keys:
// when the map is full, Allow evicts the longest-idle entry before inserting a
// new one, so the map never exceeds maxEntries regardless of key churn.
func NewRateLimiter(perMin int) *RateLimiter {
	return &RateLimiter{
		perMin:     perMin,
		maxEntries: 50_000,
		buckets:    map[string]*tokenBucket{},
		now:        time.Now,
	}
}

// Allow consumes one token for key, returning false when the bucket is empty.
func (r *RateLimiter) Allow(key string) bool {
	if r.perMin <= 0 {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.now()
	cap := float64(r.perMin)
	ratePerSec := cap / 60.0
	b := r.buckets[key]
	if b == nil {
		// Hard cap: evict the longest-idle bucket before inserting a new one so
		// the map never grows beyond maxEntries (memory-exhaustion guard against
		// a flood of distinct bogus keys). Active/known keys are preserved because
		// they update their last-seen time on every call and are therefore never
		// the oldest entry while traffic continues.
		if r.maxEntries > 0 && len(r.buckets) >= r.maxEntries {
			r.evictOldestLocked()
		}
		b = &tokenBucket{tokens: cap, last: t}
		r.buckets[key] = b
	}
	if elapsed := t.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * ratePerSec
		if b.tokens > cap {
			b.tokens = cap
		}
		b.last = t
	}
	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	return false
}

// evictOldestLocked removes the bucket with the earliest last-seen time.
// Must be called with r.mu held.
func (r *RateLimiter) evictOldestLocked() {
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, b := range r.buckets {
		if first || b.last.Before(oldestTime) {
			oldestKey = k
			oldestTime = b.last
			first = false
		}
	}
	if oldestKey != "" {
		delete(r.buckets, oldestKey)
	}
}

// Evict drops buckets not touched within idle. Call periodically to bound memory
// against floods of distinct (e.g. garbage) keys.
func (r *RateLimiter) Evict(idle time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cutoff := r.now().Add(-idle)
	for k, b := range r.buckets {
		if b.last.Before(cutoff) {
			delete(r.buckets, k)
		}
	}
}
