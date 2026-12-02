// Package mcbuilds serves the latest server-jar build id per (type, Minecraft
// version), pulled from the vendor's API and cached in memory with a TTL.
//
// It exists so the control-plane — not the itzg container — decides when a
// server's jar may be updated. itzg resolves the build on every container start
// and hard-fails the boot when the vendor is down (2026-07-16: fill.papermc.io
// 502 blocked a paying customer's wake twice). Boots now run from the jar on
// disk; this probe runs OUTSIDE the boot path and only tells us whether it is
// safe to ask for an update at all.
//
// Honesty invariant: there is no such thing as an honest fallback build number,
// so — unlike internal/mcversions, whose dropdown must never be empty — this
// package has no static fallback. Unknown is reported as unknown, and the
// caller must then not claim anything about updates.
package mcbuilds

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// DefaultPaperBase is PaperMC's Fill v3 API.
const DefaultPaperBase = "https://fill.papermc.io"

// DefaultPurpurBase is Purpur's API.
const DefaultPurpurBase = "https://api.purpurmc.org"

// defaultTTL: builds ship a few times a week at most, and a stale answer only
// delays an update by one owner start — never breaks a boot.
const defaultTTL = 30 * time.Minute

type entry struct {
	build string
	at    time.Time
}

// Service probes and caches latest build ids.
type Service struct {
	paperBase  string
	purpurBase string
	http       *http.Client
	ttl        time.Duration
	now        func() time.Time

	mu    sync.Mutex
	cache map[string]entry // "TYPE/version" -> last good
}

// New builds a Service. Empty bases default to the vendors' public APIs.
func New(paperBase, purpurBase string) *Service {
	if paperBase == "" {
		paperBase = DefaultPaperBase
	}
	if purpurBase == "" {
		purpurBase = DefaultPurpurBase
	}
	return &Service{
		paperBase:  paperBase,
		purpurBase: purpurBase,
		// Short timeout: this runs inside an owner's Start request. If the vendor
		// is slow we would rather skip the update than make the owner wait.
		http:  &http.Client{Timeout: 3 * time.Second},
		ttl:   defaultTTL,
		now:   time.Now,
		cache: map[string]entry{},
	}
}

// Latest returns the newest build id for typ/version. ok=false means "unknown"
// — the vendor is unreachable and nothing good was ever cached, or typ has no
// build concept. Callers must treat unknown as "do not offer an update" and
// must not render any claim about freshness.
//
// This is a DISPLAY source: the 30-minute TTL shortcut and the last-good-of-
// any-age fallback on fetch error both mean ok=true here can be warm — it does
// NOT mean the vendor answered just now. A caller that needs to know whether
// the vendor is up AT THIS MOMENT (a liveness gate, not a display value) wants
// LatestFresh instead.
func (s *Service) Latest(ctx context.Context, typ, version string) (string, bool) {
	typ = normalizeType(typ)
	url, okType := s.buildURL(typ, version)
	if !okType {
		return "", false
	}
	key := typ + "/" + version

	s.mu.Lock()
	e, cached := s.cache[key]
	fresh := cached && s.now().Sub(e.at) < s.ttl
	s.mu.Unlock()
	if fresh {
		return e.build, true
	}

	build, err := s.fetchAndCache(ctx, typ, url, key)
	if err != nil {
		if cached {
			log.Printf("mcbuilds: %s refetch failed, serving last-good %q: %v", key, e.build, err)
			return e.build, true
		}
		log.Printf("mcbuilds: %s unknown (no cache): %v", key, err)
		return "", false
	}
	return build, true
}

// LatestFresh returns the newest build id for typ/version ONLY when a fetch
// against the vendor succeeded inside THIS call — it bypasses both of Latest's
// shortcuts: the warm-TTL cache read and the last-good-on-error fallback.
// ok=false here means "the vendor did not just answer", full stop — including
// the case where a perfectly good cached value exists from a minute ago.
//
// This exists because Latest's ok=true does not mean "the vendor is up right
// now" (see its doc), but internal/api's requestBuildUpdateIfVendorUp uses
// exactly that meaning as a liveness gate before opening the owner-start
// jar-update window: GetServerBuild calls Latest on every server-detail page
// load, so the cache is warm for any actively-viewed server essentially
// always, and a warm Latest would report the vendor "up" straight through a
// real outage — reopening the exact networked-install failure mode this whole
// package exists to remove (2026-07-16 fill.papermc.io 502).
//
// A successful call still refreshes the shared cache, so a subsequent Latest
// benefits from it (this is not a second, disconnected code path).
func (s *Service) LatestFresh(ctx context.Context, typ, version string) (string, bool) {
	typ = normalizeType(typ)
	url, okType := s.buildURL(typ, version)
	if !okType {
		return "", false
	}
	key := typ + "/" + version

	build, err := s.fetchAndCache(ctx, typ, url, key)
	if err != nil {
		log.Printf("mcbuilds: %s LatestFresh fetch failed: %v", key, err)
		return "", false
	}
	return build, true
}

// fetchAndCache calls fetch and, on success, stores the result under key as
// the new last-good cache entry. Shared by Latest and LatestFresh so there is
// exactly one fetch/normalize/cache-write path.
func (s *Service) fetchAndCache(ctx context.Context, typ, url, key string) (string, error) {
	build, err := s.fetch(ctx, typ, url)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.cache[key] = entry{build: build, at: s.now()}
	s.mu.Unlock()
	return build, nil
}

// normalizeType canonicalizes a server's raw jar type to the vendor it maps
// to. The DB stores "" for legacy Paper servers (internal/provision/env.go
// does the same "" -> "PAPER" coercion when building itzg's env), so both
// spellings must resolve to one identity here — buildURL sends them to the
// identical vendor URL, and the cache key must follow or a warm entry under
// one alias won't serve a lookup under the other.
func normalizeType(typ string) string {
	if typ == "" {
		return "PAPER"
	}
	return typ
}

func (s *Service) buildURL(typ, version string) (string, bool) {
	if version == "" {
		return "", false
	}
	// version is user-controlled (CreateServer/UpdateServerVersion accept any
	// non-empty string — see internal/api/service.go) and unchecked against the
	// mcversions catalog. PathEscape it so a value like "../x" can't redirect
	// this request to a different path on the vendor's (fixed) host.
	version = url.PathEscape(version)
	switch typ {
	case "PAPER":
		return fmt.Sprintf("%s/v3/projects/paper/versions/%s/builds/latest", s.paperBase, version), true
	case "PURPUR":
		return fmt.Sprintf("%s/v2/purpur/%s/latest", s.purpurBase, version), true
	}
	return "", false
}

// paperBuild is the subset of Fill v3's build response we read. Shape verified
// live 2026-07-16: {"id":132,"time":...,"downloads":{...}}.
type paperBuild struct {
	ID int `json:"id"`
}

// purpurBuild is the subset of Purpur's latest-build response we read. Shape
// verified live 2026-07-16: {"project":"purpur","version":"1.21.11",
// "build":"2568","result":"SUCCESS","timestamp":...,"duration":...,
// "commits":[...],"metadata":{},"md5":"..."} — build is a string, not a number.
type purpurBuild struct {
	Build string `json:"build"`
}

func (s *Service) fetch(ctx context.Context, typ, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if typ == "PURPUR" {
		var p purpurBuild
		if err := json.Unmarshal(body, &p); err != nil {
			return "", err
		}
		if p.Build == "" {
			return "", fmt.Errorf("no build in response")
		}
		return p.Build, nil
	}
	var p paperBuild
	if err := json.Unmarshal(body, &p); err != nil {
		return "", err
	}
	if p.ID == 0 {
		return "", fmt.Errorf("no build id in response")
	}
	return strconv.Itoa(p.ID), nil
}
