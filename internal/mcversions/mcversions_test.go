package mcversions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// fakeManifest mirrors the shape of Mojang's version_manifest_v2.json: a
// latest{release,snapshot} block and a versions[] list in newest-first order
// mixing release/snapshot/old_alpha types.
const fakeManifest = `{
  "latest": {"release": "1.21.4", "snapshot": "24w99a"},
  "versions": [
    {"id": "24w99a", "type": "snapshot"},
    {"id": "1.21.4", "type": "release"},
    {"id": "1.21.1", "type": "release"},
    {"id": "1.0", "type": "release"},
    {"id": "rd-132211", "type": "old_alpha"}
  ]
}`

// manifestServer serves fakeManifest, counting hits. When fail is set it returns
// 500 instead — lets tests exercise the last-good / fallback paths.
func manifestServer() (*httptest.Server, *int32, *int32) {
	var hits, fail int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if atomic.LoadInt32(&fail) == 1 {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fakeManifest))
	}))
	return srv, &hits, &fail
}

func TestVersionsParsesReleasesNewestFirst(t *testing.T) {
	srv, _, _ := manifestServer()
	defer srv.Close()
	s := New(srv.URL)

	versions, latest, err := s.Versions(context.Background())
	if err != nil {
		t.Fatalf("Versions: %v", err)
	}
	want := []string{"1.21.4", "1.21.1", "1.0"}
	if len(versions) != len(want) {
		t.Fatalf("versions = %v, want %v", versions, want)
	}
	for i := range want {
		if versions[i] != want[i] {
			t.Fatalf("versions = %v, want %v", versions, want)
		}
	}
	if latest != "1.21.4" {
		t.Fatalf("latest = %q, want 1.21.4", latest)
	}
}

func TestVersionsCachesWithinTTL(t *testing.T) {
	srv, hits, _ := manifestServer()
	defer srv.Close()
	s := New(srv.URL)

	if _, _, err := s.Versions(context.Background()); err != nil {
		t.Fatalf("first Versions: %v", err)
	}
	if _, _, err := s.Versions(context.Background()); err != nil {
		t.Fatalf("second Versions: %v", err)
	}
	if got := atomic.LoadInt32(hits); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (second call should be cached)", got)
	}
}

func TestVersionsRefetchesAfterTTL(t *testing.T) {
	srv, hits, _ := manifestServer()
	defer srv.Close()
	s := New(srv.URL)
	base := time.Now()
	clock := base
	s.now = func() time.Time { return clock }

	if _, _, err := s.Versions(context.Background()); err != nil {
		t.Fatalf("first Versions: %v", err)
	}
	clock = base.Add(s.ttl + time.Second) // expire the cache
	if _, _, err := s.Versions(context.Background()); err != nil {
		t.Fatalf("second Versions: %v", err)
	}
	if got := atomic.LoadInt32(hits); got != 2 {
		t.Fatalf("upstream hits = %d, want 2 (cache expired)", got)
	}
}

func TestVersionsErrorReturnsLastGood(t *testing.T) {
	srv, _, fail := manifestServer()
	defer srv.Close()
	s := New(srv.URL)
	base := time.Now()
	clock := base
	s.now = func() time.Time { return clock }

	// Prime the cache with a good fetch.
	good, _, err := s.Versions(context.Background())
	if err != nil {
		t.Fatalf("prime Versions: %v", err)
	}
	// Break upstream and expire the cache so the next call attempts a refetch.
	atomic.StoreInt32(fail, 1)
	clock = base.Add(s.ttl + time.Second)

	versions, latest, err := s.Versions(context.Background())
	if err != nil {
		t.Fatalf("Versions after upstream failure should degrade, got err: %v", err)
	}
	if len(versions) != len(good) || latest != "1.21.4" {
		t.Fatalf("expected last-good (%v / 1.21.4), got %v / %q", good, versions, latest)
	}
}

func TestVersionsColdErrorReturnsFallback(t *testing.T) {
	srv, _, fail := manifestServer()
	atomic.StoreInt32(fail, 1) // broken from the start, cache never primed
	defer srv.Close()
	s := New(srv.URL)

	versions, latest, err := s.Versions(context.Background())
	if err != nil {
		t.Fatalf("cold failure should fall back, got err: %v", err)
	}
	if len(versions) == 0 {
		t.Fatal("expected static fallback, got empty list")
	}
	// Fallback must equal the package default and carry a sensible latest.
	if len(versions) != len(DefaultFallback) || versions[0] != DefaultFallback[0] {
		t.Fatalf("expected DefaultFallback, got %v", versions)
	}
	if latest != DefaultFallback[0] {
		t.Fatalf("fallback latest = %q, want %q", latest, DefaultFallback[0])
	}
}

func TestLookupKnowsEveryManifestID(t *testing.T) {
	srv, _, _ := manifestServer()
	defer srv.Close()
	s := New(srv.URL)
	ctx := context.Background()

	for v, want := range map[string]string{"1.21.4": "release", "24w99a": "snapshot", "rd-132211": "old_alpha"} {
		if typ, latest, sure := s.Lookup(ctx, v); typ != want || latest != "1.21.4" || !sure {
			t.Fatalf("Lookup(%q) = %q, %q, %v; want %q, 1.21.4, true", v, typ, latest, sure, want)
		}
	}
	// A Bedrock-style number (two customers — 2026-10-16) is not a Java id.
	if typ, _, sure := s.Lookup(ctx, "1.26.44"); typ != "" || !sure {
		t.Fatalf(`Lookup(1.26.44) = %q, %v; want "", true`, typ, sure)
	}
}

// A release Mojang published after the last fetch must not be refused for the
// rest of the TTL: a miss refetches once the cache is a minute old — and no
// more often, so junk versions cannot hammer Mojang.
func TestLookupMissRefetchesAStaleCache(t *testing.T) {
	var hits int32
	var published atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if published.Load() {
			_, _ = w.Write([]byte(`{"latest":{"release":"1.21.5"},"versions":[{"id":"1.21.5","type":"release"},{"id":"1.21.4","type":"release"}]}`))
			return
		}
		_, _ = w.Write([]byte(fakeManifest))
	}))
	defer srv.Close()
	s := New(srv.URL)
	base := time.Now()
	clock := base
	s.now = func() time.Time { return clock }
	ctx := context.Background()

	if _, _, err := s.Versions(ctx); err != nil {
		t.Fatal(err)
	}
	published.Store(true)
	// Within a minute of the fetch a miss does not refetch.
	if typ, _, _ := s.Lookup(ctx, "1.21.5"); typ != "" || atomic.LoadInt32(&hits) != 1 {
		t.Fatalf(`young cache: typ %q, hits %d; want "", 1`, typ, atomic.LoadInt32(&hits))
	}
	clock = base.Add(minRefetch + time.Second)
	if typ, latest, _ := s.Lookup(ctx, "1.21.5"); typ != "release" || latest != "1.21.5" {
		t.Fatalf("after refetch: %q, %q; want release, 1.21.5", typ, latest)
	}
	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Fatalf("hits = %d, want 2", n)
	}
	// Junk right after: the fresh cache answers, Mojang is not asked again.
	_, _, _ = s.Lookup(ctx, "1.26.44")
	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Fatalf("junk lookup refetched: hits = %d, want 2", n)
	}
}

func TestLookupLastGoodIsSure(t *testing.T) {
	srv, _, fail := manifestServer()
	defer srv.Close()
	s := New(srv.URL)
	base := time.Now()
	clock := base
	s.now = func() time.Time { return clock }
	if _, _, err := s.Versions(context.Background()); err != nil {
		t.Fatal(err)
	}
	atomic.StoreInt32(fail, 1)
	clock = base.Add(s.ttl + time.Second)

	if typ, _, sure := s.Lookup(context.Background(), "1.26.44"); typ != "" || !sure {
		t.Fatalf(`Lookup on last-good = %q, %v; want "", true`, typ, sure)
	}
}

func TestLookupColdErrorIsNotSure(t *testing.T) {
	srv, _, fail := manifestServer()
	atomic.StoreInt32(fail, 1)
	defer srv.Close()
	s := New(srv.URL)

	// The static fallback is serving: no manifest to judge by.
	if _, _, sure := s.Lookup(context.Background(), "1.21.4"); sure {
		t.Fatal("Lookup without a fetched manifest must not be sure")
	}
}

// While Mojang is down, a failed fetch is not retried for retryAfter: the
// create and version-change paths must not each wait out a timeout.
func TestFailedFetchBacksOff(t *testing.T) {
	srv, hits, fail := manifestServer()
	atomic.StoreInt32(fail, 1)
	defer srv.Close()
	s := New(srv.URL)
	base := time.Now()
	clock := base
	s.now = func() time.Time { return clock }
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		_, _, _ = s.Lookup(ctx, "1.21.4")
	}
	if n := atomic.LoadInt32(hits); n != 1 {
		t.Fatalf("hits = %d while backing off, want 1", n)
	}
	atomic.StoreInt32(fail, 0)
	clock = base.Add(retryAfter + time.Second)
	if typ, _, sure := s.Lookup(ctx, "1.21.4"); typ != "release" || !sure {
		t.Fatalf("after back-off: %q, %v; want release, true", typ, sure)
	}
}
