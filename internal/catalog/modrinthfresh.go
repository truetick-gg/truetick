package catalog

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"
)

// freshDeadline bounds the whole ModrinthFresh probe. It runs inside an owner's
// Start/Restart request, before the start is issued, so it must stay short: a
// healthy Modrinth answered a version-list request in 0.02–0.06 s from na-1,
// na-3 and eu-3 on 2026-09-26, and a probe that runs out of time reads "down" —
// the start then boots from disk, which is the safe side.
const freshDeadline = 5 * time.Second

// freshParallel caps concurrent probe requests. Modrinth rate-limits per IP
// (300/min), and one owner start of a large list must not eat into it.
const freshParallel = 6

// ModrinthFresh reports whether Modrinth answered, inside this call, what
// mc-image-helper's modrinth run asks before it can install anything: the bulk
// project lookup (GET /v2/projects?ids=…), then every project's version list
// for the server's loader and game version. It is a LIVENESS gate, like
// mcbuilds.LatestFresh: no cache is consulted or written.
//
// "Answered" means answered usefully. A project the API does not return is a
// boot certain to fail — itzg aborts the whole run on it — so it reads as
// down too, and the owner's start boots from disk instead.
//
// refs are MODRINTH_PROJECTS entries: a project id or slug, optionally with
// ":<version>" appended. serverType and mcVersion are the server's; an empty
// mcVersion (a server on the configured default) leaves the game-version
// filter out, which itzg does not do — the probe then asks a wider question
// than the boot will, a liveness check rather than the identical request.
func (s *Service) ModrinthFresh(ctx context.Context, refs []string, serverType, mcVersion string) bool {
	m, ok := s.modrinth.(*modrinth)
	if !ok {
		log.Printf("catalog: ModrinthFresh: modrinth provider is %T, not the API client; reporting down", s.modrinth)
		return false
	}
	var projects []string
	for _, ref := range refs {
		if p, _, _ := strings.Cut(strings.TrimSpace(ref), ":"); p != "" {
			projects = append(projects, p)
		}
	}
	if len(projects) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, freshDeadline)
	defer cancel()
	if err := m.allLocated(ctx, projects); err != nil {
		log.Printf("catalog: ModrinthFresh: bulk project lookup: %v", err)
		return false
	}
	if err := m.versionsAnswer(ctx, projects, serverType, mcVersion); err != nil {
		log.Printf("catalog: ModrinthFresh: %v", err)
		return false
	}
	return true
}

// allLocated makes itzg's first request — one bulk lookup for the whole list —
// and fails unless every project came back, by id or by slug.
func (m *modrinth) allLocated(ctx context.Context, projects []string) error {
	ids, err := json.Marshal(projects)
	if err != nil {
		return err
	}
	var got []mrProject
	if err := m.get(ctx, "/v2/projects?"+url.Values{"ids": {string(ids)}}.Encode(), &got); err != nil {
		return err
	}
	found := map[string]bool{}
	for _, p := range got {
		found[p.ID] = true
		found[strings.ToLower(p.Slug)] = true
	}
	for _, p := range projects {
		if !found[p] && !found[strings.ToLower(p)] {
			return errMissingProject(p)
		}
	}
	return nil
}

type errMissingProject string

func (e errMissingProject) Error() string { return "project " + string(e) + " not returned" }

// versionsAnswer fetches every project's version list, freshParallel at a
// time; the first failure cancels the rest and is returned.
func (m *modrinth) versionsAnswer(ctx context.Context, projects []string, serverType, mcVersion string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	q := url.Values{}
	loaders, err := json.Marshal([]string{itzgLoader(serverType)})
	if err != nil {
		return err
	}
	q.Set("loaders", string(loaders))
	if mcVersion != "" {
		games, err := json.Marshal([]string{mcVersion})
		if err != nil {
			return err
		}
		q.Set("game_versions", string(games))
	}
	var (
		wg    sync.WaitGroup
		sem   = make(chan struct{}, freshParallel)
		once  sync.Once
		first error
	)
	fail := func(err error) {
		once.Do(func() { first = err; cancel() })
	}
	for _, project := range projects {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				fail(ctx.Err())
				return
			}
			var vers []json.RawMessage
			if err := m.get(ctx, "/v2/project/"+url.PathEscape(project)+"/version?"+q.Encode(), &vers); err != nil {
				fail(err) // ErrNotFound included: itzg cannot install a project it cannot find
			}
		}()
	}
	wg.Wait()
	return first
}

// itzgLoader is the loader itzg passes to `mc-image-helper modrinth` for a
// server type (start-setupModpack handleModrinthProjects: the VANILLA family
// installs datapacks, everything else its type lowercased).
func itzgLoader(serverType string) string {
	switch serverType {
	case "", "PAPER":
		return "paper"
	case "VANILLA":
		return "datapack"
	}
	return strings.ToLower(serverType)
}
