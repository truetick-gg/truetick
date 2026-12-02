package api

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// windowLimiter is a process-local fixed-window counter keyed by client IP, used
// to gate the unauthenticated onboarding endpoints (signup/login). The per-minute
// token-bucket RateLimiter can't express hour/10-min windows, so this is separate.
// Single control-node only. The map is capped to bound memory under key floods.
type windowLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	max     int
	entries map[string]*windowEntry
	now     func() time.Time
}

type windowEntry struct {
	count   int
	resetAt time.Time
}

func newWindowLimiter(limit int, window time.Duration) *windowLimiter {
	return &windowLimiter{limit: limit, window: window, max: 50_000, entries: map[string]*windowEntry{}, now: time.Now}
}

// NewWindowLimiter constructs a windowLimiter for callers outside this package
// (e.g. cmd/controlplane/main.go).  The returned opaque handle is accepted by
// PublicSignupHandler and PublicLoginHandler.
func NewWindowLimiter(limit int, window time.Duration) *windowLimiter {
	return newWindowLimiter(limit, window)
}

// allow records one hit for key, returning false once limit is reached within the
// current window. The window resets lazily on the first hit after it elapses.
func (l *windowLimiter) allow(key string) bool {
	ok, _ := l.allowAt(key)
	return ok
}

// allowAt is allow, plus how long until key's own window resets — the value a
// 429 response's Retry-After header should carry. retryAfter is meaningless
// when ok is true (callers must not read it).
func (l *windowLimiter) allowAt(key string) (ok bool, retryAfter time.Duration) {
	if l.limit <= 0 {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	e := l.entries[key]
	if e == nil || !t.Before(e.resetAt) {
		if e == nil && len(l.entries) >= l.max {
			l.evictExpiredLocked(t)
		}
		l.entries[key] = &windowEntry{count: 1, resetAt: t.Add(l.window)}
		return true, 0
	}
	if e.count >= l.limit {
		return false, e.resetAt.Sub(t)
	}
	e.count++
	return true, 0
}

// retryAfterHeader formats d as a whole-second Retry-After value, rounded up
// (never under-promise how long the caller must wait) and floored at 1 (0
// would read as "retry immediately" and invite a busy-loop).
func retryAfterHeader(d time.Duration) string {
	secs := int64(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return strconv.FormatInt(secs, 10)
}

func (l *windowLimiter) evictExpiredLocked(t time.Time) {
	for k, e := range l.entries {
		if !t.Before(e.resetAt) {
			delete(l.entries, k)
		}
	}
}

// sweep evicts all expired entries; safe to call from a background ticker.
func (l *windowLimiter) sweep() { l.mu.Lock(); defer l.mu.Unlock(); l.evictExpiredLocked(l.now()) }

// Sweep is the exported equivalent of sweep for callers outside this package.
func (l *windowLimiter) Sweep() { l.sweep() }

// clientIP returns the caller's IP: the rightmost trusted hop of X-Forwarded-For
// (trustedHops counted from the right — Caddy adds one), else X-Real-Ip, else the
// RemoteAddr host. Mirrors the panel's web/lib/clientip.ts.
func clientIP(r *http.Request, trustedHops int) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if trustedHops < 1 {
			trustedHops = 1
		}
		idx := len(parts) - trustedHops
		if idx < 0 {
			idx = 0
		}
		if parts[idx] != "" {
			return parts[idx]
		}
	}
	if xr := strings.TrimSpace(r.Header.Get("X-Real-Ip")); xr != "" {
		return xr
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
