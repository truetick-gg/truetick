package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/apikey"
)

// SSE configuration constants. Overridable per-Service via SetSSEConfig.
const (
	sseDefaultTail                 = 100
	sseMaxTail                     = 1000
	sseDefaultMaxStreams           = 3
	sseDefaultMaxStreamsPerAccount = 10
	sseDefaultPollInterval         = time.Second
	sseDefaultHeartbeat            = 15 * time.Second
	sseDefaultMaxDuration          = 30 * time.Minute
)

// sseStreamTracker counts active SSE log streams per key hash (string). A
// separate tracker is allocated per SSELogHandler call so tests are isolated.
type sseStreamTracker struct {
	mu     sync.Mutex
	counts map[string]int
}

func newSSEStreamTracker() *sseStreamTracker {
	return &sseStreamTracker{counts: make(map[string]int)}
}

// acquire increments the counter for key if it is below max. Returns false and
// does not increment when the cap is already reached. max <= 0 is unlimited.
func (t *sseStreamTracker) acquire(key string, max int) bool {
	if max <= 0 {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.counts[key] >= max {
		return false
	}
	t.counts[key]++
	return true
}

// release decrements the counter for key and removes the entry when it reaches 0.
func (t *sseStreamTracker) release(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.counts[key]--
	if t.counts[key] <= 0 {
		delete(t.counts, key)
	}
}

// SetSSEConfig sets the per-key concurrent stream cap, maximum stream duration,
// and cursor-poll interval for SSELogHandler. Zero values keep the built-in
// defaults (3 streams, 30 minutes, 1 second poll). Call from main.go after
// construction when publicApi is enabled; also used in tests to override the
// poll interval so tests don't wait for the default 1 s tick.
func (s *Service) SetSSEConfig(maxStreams int, maxDuration, pollInterval time.Duration) {
	s.sseMaxStreams = maxStreams
	s.sseMaxDuration = maxDuration
	s.ssePollInterval = pollInterval
}

// SSELogHandler returns an http.HandlerFunc that streams a server's container
// logs as Server-Sent Events via a cursor-poll loop over Router.ServerLogs.
//
// Auth gate:  X-Api-Key header → AuthorizeKeyHTTP (servers:read scope).
// Ownership: cache.GetServer; 404 if unknown or foreign (anti-IDOR).
// Concurrency cap: per-key (by key-hash), default 3; returns 429 when exceeded.
// SSE frames: "data: <line>\n\n" per log line; ": ping\n\n" heartbeat every 15 s.
// Termination: client disconnect, maxStreamDuration (default 30 m), or container_missing.
func (s *Service) SSELogHandler(resolve KeyResolver, limiter *RateLimiter) http.HandlerFunc {
	tracker := newSSEStreamTracker()

	maxStreams := s.sseMaxStreams
	if maxStreams <= 0 {
		maxStreams = sseDefaultMaxStreams
	}
	maxDuration := s.sseMaxDuration
	if maxDuration <= 0 {
		maxDuration = sseDefaultMaxDuration
	}
	pollInterval := s.ssePollInterval
	if pollInterval <= 0 {
		pollInterval = sseDefaultPollInterval
	}

	acctTracker := newSSEStreamTracker()

	return func(w http.ResponseWriter, req *http.Request) {
		// ── 1. Auth: X-Api-Key must carry servers:read scope ─────────────────
		rawKey := req.Header.Get("X-Api-Key")
		account, err := AuthorizeKeyHTTP(req, ScopeServersRead, resolve)
		if err != nil {
			switch status.Code(err) {
			case codes.Unauthenticated:
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			case codes.PermissionDenied:
				http.Error(w, "forbidden", http.StatusForbidden)
			default:
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
			return
		}

		// ── 2. Per-key rate limit ────────────────────────────────────────────
		if limiter != nil && !limiter.Allow(string(apikey.Hash(rawKey))) {
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}

		// ── 3. Ownership check (404 masks existence for foreign keys) ─────────
		id := req.PathValue("id")
		srv, ok := s.cache.GetServer(req.Context(), id)
		if !ok || srv.AccountID != account {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}

		// ── 4. Per-key concurrency cap ───────────────────────────────────────
		keyHash := string(apikey.Hash(rawKey))
		if !tracker.acquire(keyHash, maxStreams) {
			http.Error(w, "too many concurrent log streams for this key", http.StatusTooManyRequests)
			return
		}
		defer tracker.release(keyHash)

		// ── 4b. Per-account concurrency cap ──────────────────────────────────
		// Prevents a single account from bypassing the per-key cap by holding
		// many API keys. The per-account cap is higher than per-key.
		if !acctTracker.acquire(account, sseDefaultMaxStreamsPerAccount) {
			http.Error(w, "too many concurrent log streams for this account", http.StatusTooManyRequests)
			return
		}
		defer acctTracker.release(account)

		// ── 5. Parse ?tail=[0,1000], default 100 ─────────────────────────────
		tail := sseDefaultTail
		if ts := req.URL.Query().Get("tail"); ts != "" {
			if n, err := strconv.Atoi(ts); err == nil {
				if n < 0 {
					n = 0
				}
				if n > sseMaxTail {
					n = sseMaxTail
				}
				tail = n
			}
		}

		// ── 6. Write SSE headers and initial flush ────────────────────────────
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		flush := func() {
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		flush()

		// ── 7. Scoped context with maxStreamDuration deadline ─────────────────
		ctx, cancel := context.WithTimeout(req.Context(), maxDuration)
		defer cancel()

		// ── 8. Backlog: first fetch with empty cursor ─────────────────────────
		lines, cursor, missing, err := s.router.ServerLogs(ctx, id, "", tail)
		if err != nil {
			return // post-header error: close stream silently
		}
		for _, line := range lines {
			fmt.Fprintf(w, "data: %s\n\n", line)
		}
		flush()
		if missing {
			return // container gone — nothing to poll
		}

		// ── 8b. Non-running server: deliver backlog then close ────────────────
		// Do not enter the poll loop for hibernated/stopped/starting servers.
		// This prevents indefinite docker-logs polling on a free/idle server.
		// Callers still receive recent logs via the backlog above.
		if srv.State != "running" {
			return
		}

		// ── 9. Cursor-poll loop ───────────────────────────────────────────────
		pollTicker := time.NewTicker(pollInterval)
		defer pollTicker.Stop()
		heartbeatTicker := time.NewTicker(sseDefaultHeartbeat)
		defer heartbeatTicker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-heartbeatTicker.C:
				fmt.Fprintf(w, ": ping\n\n")
				flush()
			case <-pollTicker.C:
				newLines, newCursor, missing, err := s.router.ServerLogs(ctx, id, cursor, 0)
				if err != nil {
					return
				}
				cursor = newCursor
				for _, line := range newLines {
					fmt.Fprintf(w, "data: %s\n\n", line)
				}
				if len(newLines) > 0 {
					flush()
				}
				if missing {
					return
				}
			}
		}
	}
}
