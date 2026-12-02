package mcbuilds

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Verbatim shape of the live API (checked 2026-07-16):
// GET https://fill.papermc.io/v3/projects/paper/versions/1.21.11/builds/latest
const realPaperBuildResponse = `{"id":132,"time":"2026-05-11T11:43:09Z","channel":"STABLE","downloads":{"server:default":{"name":"paper-1.21.11-132.jar"}}}`

// Verbatim shape of the live API (checked 2026-07-16):
// GET https://api.purpurmc.org/v2/purpur/1.21.11/latest
// The "commits" array contents were not captured when this response was
// verified live and are not reproduced here (left empty rather than
// fabricated) — every other field is kept as sent, including the ones we
// don't parse, per the fixture's point: it's what the vendor actually sends.
const realPurpurBuildResponse = `{"project":"purpur","version":"1.21.11","build":"2568","result":"SUCCESS","timestamp":1775341335566,"duration":370299,"commits":[],"metadata":{},"md5":"b8d5402ef8e38bf60cabc6eeddb3fa18"}`

func TestLatestPaper(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/projects/paper/versions/1.21.11/builds/latest" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(realPaperBuildResponse))
	}))
	defer srv.Close()

	s := New(srv.URL, "")
	got, ok := s.Latest(context.Background(), "PAPER", "1.21.11")
	if !ok || got != "132" {
		t.Fatalf("Latest = %q, %v; want \"132\", true", got, ok)
	}
}

// The whole reason this package exists: the vendor goes down. A cold cache must
// answer "I don't know" — never a guess. There is no honest fallback build
// number, unlike mcversions' fallback version list.
func TestLatestColdFailureIsUnknown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	s := New(srv.URL, "")
	if got, ok := s.Latest(context.Background(), "PAPER", "1.21.11"); ok {
		t.Fatalf("want unknown on cold 502, got %q", got)
	}
}

func TestLatestServesLastGoodAfterOutage(t *testing.T) {
	var down bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(realPaperBuildResponse))
	}))
	defer srv.Close()

	s := New(srv.URL, "")
	now := time.Now()
	s.now = func() time.Time { return now }
	if _, ok := s.Latest(context.Background(), "PAPER", "1.21.11"); !ok {
		t.Fatal("warm-up fetch failed")
	}
	down = true
	now = now.Add(2 * time.Hour) // force expiry
	got, ok := s.Latest(context.Background(), "PAPER", "1.21.11")
	if !ok || got != "132" {
		t.Fatalf("want last-good \"132\", got %q, %v", got, ok)
	}
}

func TestLatestUnknownType(t *testing.T) {
	s := New("http://127.0.0.1:1", "")
	if _, ok := s.Latest(context.Background(), "FORGE", "1.21.11"); ok {
		t.Fatal("FORGE has no build probe; want unknown")
	}
}

// Mirrors internal/mcversions' TestVersionsCachesWithinTTL: the whole point of
// this cache is that a second call inside the TTL never re-hits the vendor.
func TestLatestCachesWithinTTL(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(realPaperBuildResponse))
	}))
	defer srv.Close()

	s := New(srv.URL, "")
	if _, ok := s.Latest(context.Background(), "PAPER", "1.21.11"); !ok {
		t.Fatal("first Latest failed")
	}
	if _, ok := s.Latest(context.Background(), "PAPER", "1.21.11"); !ok {
		t.Fatal("second Latest failed")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (second call should be cached)", got)
	}
}

// internal/provision/env.go coerces a legacy server's stored "" type to
// "PAPER" before it ever reaches this package, and buildURL sends both
// spellings to the identical Fill v3 URL. If the cache key doesn't normalize
// the alias too, a warm "" entry can't serve a "PAPER" lookup (or vice versa)
// — exactly backwards during a vendor outage, since legacy Paper servers are
// the population most likely to hit the cold, un-warmed key. Two calls with
// the two spellings, same version, must hit upstream once.
func TestLatestNormalizesEmptyTypeAsPaperAlias(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(realPaperBuildResponse))
	}))
	defer srv.Close()

	s := New(srv.URL, "")
	if _, ok := s.Latest(context.Background(), "", "1.21.11"); !ok {
		t.Fatal("empty-type Latest failed")
	}
	if _, ok := s.Latest(context.Background(), "PAPER", "1.21.11"); !ok {
		t.Fatal("PAPER Latest failed")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf(`upstream hits = %d, want 1 ("" and "PAPER" must share one cache entry)`, got)
	}
}

// TestLatestFreshSucceeds is the happy path: a fetch that succeeds inside the
// call reports ok=true, same as Latest.
func TestLatestFreshSucceeds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(realPaperBuildResponse))
	}))
	defer srv.Close()

	s := New(srv.URL, "")
	got, ok := s.LatestFresh(context.Background(), "PAPER", "1.21.11")
	if !ok || got != "132" {
		t.Fatalf("LatestFresh = %q, %v; want \"132\", true", got, ok)
	}
}

// TestLatestFreshUnknownType mirrors TestLatestUnknownType.
func TestLatestFreshUnknownType(t *testing.T) {
	s := New("http://127.0.0.1:1", "")
	if _, ok := s.LatestFresh(context.Background(), "FORGE", "1.21.11"); ok {
		t.Fatal("FORGE has no build probe; want unknown")
	}
}

// TestLatestFreshIgnoresWarmCache is the whole reason LatestFresh exists.
// GetServerBuild calls Latest on every server-detail page load, so the cache
// is warm for any actively-viewed server essentially always — a liveness gate
// built on Latest would report the vendor "up" straight through an outage as
// long as SOMEONE had the page open in the last 30 minutes. LatestFresh must
// answer "unknown" here even though a perfectly serviceable cached value
// exists, because THIS call's own fetch never happened.
func TestLatestFreshIgnoresWarmCache(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(realPaperBuildResponse))
	}))
	defer srv.Close()

	s := New(srv.URL, "")
	now := time.Now()
	s.now = func() time.Time { return now }
	if _, ok := s.Latest(context.Background(), "PAPER", "1.21.11"); !ok {
		t.Fatal("warm-up Latest failed")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("warm-up hits = %d, want 1", got)
	}

	// Cache is warm (fresh < ttl) and the vendor is still reachable — but
	// LatestFresh must not take the cache shortcut: it should hit upstream
	// again and, since the endpoint is unchanged, still succeed.
	if _, ok := s.LatestFresh(context.Background(), "PAPER", "1.21.11"); !ok {
		t.Fatal("LatestFresh failed")
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("LatestFresh must bypass the warm-cache shortcut and hit upstream itself, got %d hits", got)
	}
}

// TestLatestFreshIgnoresLastGoodOnError is the outage scenario itself: after a
// successful warm-up, the vendor goes down. Latest's last-good fallback would
// happily report the OLD build as ok=true (that is correct for a display
// value) — LatestFresh, used as a liveness gate, must report unknown, because
// reporting anything else here is exactly what would reopen the
// networked-install path during a real vendor outage (2026-07-16 incident).
func TestLatestFreshIgnoresLastGoodOnError(t *testing.T) {
	var down bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(realPaperBuildResponse))
	}))
	defer srv.Close()

	s := New(srv.URL, "")
	if _, ok := s.Latest(context.Background(), "PAPER", "1.21.11"); !ok {
		t.Fatal("warm-up Latest failed")
	}

	down = true
	if got, ok := s.LatestFresh(context.Background(), "PAPER", "1.21.11"); ok {
		t.Fatalf("want unknown while the vendor is down, even with a good last-good cached, got %q", got)
	}
	// Latest (the display path) must be unaffected: it still serves last-good.
	if got, ok := s.Latest(context.Background(), "PAPER", "1.21.11"); !ok || got != "132" {
		t.Fatalf("Latest must still serve last-good after LatestFresh's own failed fetch, got %q, %v", got, ok)
	}
}

// TestLatestFreshRefreshesSharedCache: a successful LatestFresh call is a real
// fetch, so it must feed the same cache Latest reads — not a second,
// disconnected code path.
func TestLatestFreshRefreshesSharedCache(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(realPaperBuildResponse))
	}))
	defer srv.Close()

	s := New(srv.URL, "")
	if _, ok := s.LatestFresh(context.Background(), "PAPER", "1.21.11"); !ok {
		t.Fatal("LatestFresh failed")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("hits after LatestFresh = %d, want 1", got)
	}
	if _, ok := s.Latest(context.Background(), "PAPER", "1.21.11"); !ok {
		t.Fatal("Latest failed")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("Latest right after LatestFresh must be served from the cache LatestFresh just wrote, got %d hits (want still 1)", got)
	}
}

func TestLatestPurpur(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/purpur/1.21.11/latest" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(realPurpurBuildResponse))
	}))
	defer srv.Close()

	s := New("", srv.URL)
	got, ok := s.Latest(context.Background(), "PURPUR", "1.21.11")
	if !ok || got != "2568" {
		t.Fatalf("Latest = %q, %v; want \"2568\", true", got, ok)
	}
}
