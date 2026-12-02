// Package mcversions serves the live list of released Minecraft versions, pulled
// from Mojang's version manifest and cached in memory with a TTL. It backs the
// panel's version dropdown so the list stays fresh without hand-edits (replacing
// the formerly hardcoded web/lib/minecraft.ts VERSIONS list).
//
// Honesty invariant: the dropdown must never be empty or misleading. When the
// upstream is unreachable, Versions returns the last good fetch if one exists,
// otherwise a built-in static fallback — it never fails hard.
//
// The design mirrors internal/catalog: a small TTL cache over an upstream HTTP
// API. Only release versions are surfaced (snapshots are unstable; bleeding-edge
// is reachable via the "LATEST" sentinel itzg understands).
package mcversions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"
)

// DefaultURL is Mojang's v2 version manifest.
const DefaultURL = "https://launchermeta.mojang.com/mc/game/version_manifest_v2.json"

// DefaultFallback is the static list served only when the upstream is
// unreachable AND the cache is cold. Newest-first; element 0 doubles as the
// fallback "latest". Kept deliberately short — it is a safety net, not the
// source of truth. Mirror of web/lib/minecraft.ts FALLBACK_VERSIONS.
var DefaultFallback = []string{"1.21.4", "1.21.1", "1.20.6", "1.20.4", "1.19.4", "1.18.2", "1.16.5"}

// defaultTTL: Minecraft releases roughly monthly, so a long TTL is cheap and
// rarely stale. Refresh is lazy (on the first request after expiry).
const defaultTTL = 6 * time.Hour

// Service fetches and caches the Minecraft release list.
type Service struct {
	url      string
	http     *http.Client
	ttl      time.Duration
	now      func() time.Time
	fallback []string

	mu       sync.Mutex
	versions []string          // last good release list, newest-first
	latest   string            // last good latest.release
	types    map[string]string // id -> manifest type, every id of the last good manifest
	at       time.Time         // when the cache was filled
	retryAt  time.Time         // no fetch before this after a failed one
}

// retryAfter spaces fetches after a failed one: the version check sits on the
// create and version-change paths, which must not each wait out a timeout
// while Mojang is down.
const retryAfter = time.Minute

// minRefetch is how old the cache must be before a miss in Lookup refetches —
// so a release Mojang published since the last fetch is not refused, and junk
// versions cost Mojang at most one request a minute.
const minRefetch = time.Minute

// New builds a Service. An empty url defaults to DefaultURL.
func New(url string) *Service {
	if url == "" {
		url = DefaultURL
	}
	return &Service{
		url:      url,
		http:     &http.Client{Timeout: 10 * time.Second},
		ttl:      defaultTTL,
		now:      time.Now,
		fallback: DefaultFallback,
	}
}

// manifest is the subset of version_manifest_v2.json we read.
type manifest struct {
	Latest struct {
		Release string `json:"release"`
	} `json:"latest"`
	Versions []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	} `json:"versions"`
}

// Versions returns the release list (newest-first) and the latest release id.
// A fresh cache is returned immediately. On expiry it refetches; if the refetch
// fails it degrades to the last good cache, then to the static fallback — the
// returned error is always nil so callers can render unconditionally.
func (s *Service) Versions(ctx context.Context) (versions []string, latest string, err error) {
	return s.load(ctx, s.ttl)
}

// load returns the cache, refetching it when it is older than maxAge. A failed
// fetch is not retried for retryAfter: meanwhile the last good cache serves,
// else the static fallback.
func (s *Service) load(ctx context.Context, maxAge time.Duration) ([]string, string, error) {
	s.mu.Lock()
	now := s.now()
	if (s.versions != nil && now.Sub(s.at) < maxAge) || now.Before(s.retryAt) {
		v, l := s.versions, s.latest
		s.mu.Unlock()
		if v == nil {
			return s.fallback, s.fallback[0], nil
		}
		return v, l, nil
	}
	// Snapshot last-good while still holding the lock so we can fall back to it.
	lastVersions, lastLatest := s.versions, s.latest
	s.mu.Unlock()

	v, l, types, ferr := s.fetch(ctx)
	if ferr != nil {
		s.mu.Lock()
		s.retryAt = s.now().Add(retryAfter)
		s.mu.Unlock()
		if lastVersions != nil {
			log.Printf("mcversions: refetch failed, serving last-good (%d versions): %v", len(lastVersions), ferr)
			return lastVersions, lastLatest, nil
		}
		log.Printf("mcversions: fetch failed, serving static fallback: %v", ferr)
		return s.fallback, s.fallback[0], nil
	}

	s.mu.Lock()
	s.versions, s.latest, s.types, s.at = v, l, types, s.now()
	s.mu.Unlock()
	return v, l, nil
}

// Lookup reports v's type in Mojang's manifest ("release", "snapshot", …; ""
// when the manifest has no such id) and the latest release. A miss refetches
// once when the cache is older than minRefetch, so a version published since
// the last fetch is found. sure is false while no manifest has ever been
// fetched (the static fallback is serving): the caller must not refuse a
// version on a list it does not have. A last-good manifest counts as sure.
func (s *Service) Lookup(ctx context.Context, v string) (typ, latest string, sure bool) {
	_, _, _ = s.load(ctx, s.ttl)
	typ, latest, sure = s.lookup(v)
	if sure && typ == "" {
		_, _, _ = s.load(ctx, minRefetch)
		typ, latest, sure = s.lookup(v)
	}
	return typ, latest, sure
}

func (s *Service) lookup(v string) (typ, latest string, sure bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.types == nil {
		return "", "", false
	}
	return s.types[v], s.latest, true
}

// fetch pulls and parses the manifest, returning release ids newest-first and
// the type of every id in it.
func (s *Service) fetch(ctx context.Context) ([]string, string, map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, "", nil, err
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", nil, fmt.Errorf("manifest: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20)) // 4 MiB cap
	if err != nil {
		return nil, "", nil, err
	}
	var m manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, "", nil, err
	}
	releases := make([]string, 0, len(m.Versions))
	types := make(map[string]string, len(m.Versions))
	for _, v := range m.Versions {
		types[v.ID] = v.Type
		if v.Type == "release" {
			releases = append(releases, v.ID)
		}
	}
	if len(releases) == 0 {
		return nil, "", nil, errors.New("manifest: no release versions")
	}
	latest := m.Latest.Release
	if latest == "" {
		latest = releases[0] // manifest is newest-first
	}
	return releases, latest, types, nil
}
