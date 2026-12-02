package api

import (
	"context"
	"encoding/json"
	"log"
	"path"

	"mchost/internal/store"
)

// itzgModrinthManifest is the part of .modrinth-manifest.json we can trust.
// files[] and projects[] are NOT positionally aligned — see the test — so only
// projects[] is read, as a set.
type itzgModrinthManifest struct {
	Projects []string `json:"projects"`
}

const modrinthManifestPath = ".modrinth-manifest.json"

// modsMissingOnDisk reports which rows are listed but not actually installed,
// keyed "source|project_id". An empty result means "no claim": every branch
// here fails silent rather than asserting absence it cannot prove.
func (s *Service) modsMissingOnDisk(ctx context.Context, serverID string, mods []store.ServerMod) map[string]bool {
	out := map[string]bool{}

	// Only a "modrinth" row can be answered from .modrinth-manifest.json:
	// projects[] holds Modrinth ids exclusively, so testing a CurseForge row
	// against it would always miss — see the curseforge case below.
	var wantManifest bool
	for _, m := range mods {
		if m.Source == "modrinth" {
			wantManifest = true
			break
		}
	}
	installed := map[string]struct{}{}
	manifestKnown := false
	if wantManifest {
		// The second result is TRUNCATION, not "found" — a manifest large
		// enough to be truncated would parse as invalid JSON and fall through
		// to "no claim", which is the correct answer there too.
		raw, _, err := s.router.ReadFile(ctx, serverID, modrinthManifestPath)
		if err == nil {
			var mf itzgModrinthManifest
			if json.Unmarshal(raw, &mf) == nil {
				for _, p := range mf.Projects {
					installed[p] = struct{}{}
				}
				manifestKnown = true
			}
		}
	}

	// Upload rail: project_id IS the path, so one directory listing per distinct
	// parent answers every upload row exactly — no manifest, no name matching.
	// The map value is IsDir: a directory sharing the jar's name is not the
	// jar, so name-only membership would be a false "present".
	listed := map[string]map[string]bool{}
	unlistable := map[string]bool{}
	namesIn := func(dir string) (map[string]bool, bool) {
		if unlistable[dir] {
			return nil, false
		}
		if names, ok := listed[dir]; ok {
			return names, true
		}
		entries, err := s.router.ListFiles(ctx, serverID, dir)
		if err != nil {
			unlistable[dir] = true
			return nil, false
		}
		names := make(map[string]bool, len(entries))
		for _, e := range entries {
			names[e.Name] = e.IsDir
		}
		listed[dir] = names
		return names, true
	}

	for _, m := range mods {
		key := m.Source + "|" + m.ProjectID
		switch m.Source {
		case "upload":
			names, ok := namesIn(path.Dir(m.ProjectID))
			if !ok {
				continue // could not list: no claim
			}
			isDir, found := names[path.Base(m.ProjectID)]
			if !found || isDir {
				out[key] = true
			}
		case "modrinth":
			if !manifestKnown {
				continue // never started, or the file could not be read
			}
			if _, ok := installed[m.ProjectID]; !ok {
				out[key] = true
			}
		case "curseforge":
			// Deliberately unanswered, not forgotten: CurseForge's manifest
			// format has never been inspected here (prod carries zero CF rows
			// as of 2026-08-23), and .modrinth-manifest.json's projects[] can
			// never contain a CurseForge id — testing membership against it
			// would flag every working CurseForge install as absent the
			// moment CurseForge is enabled anywhere. Inventing a check for a
			// format nobody has seen is exactly what the brief ruled out, so
			// this rail contributes nothing to `out` until someone has.
		}
	}
	if len(out) > 0 {
		log.Printf("modsMissingOnDisk %q: %d listed-but-absent", serverID, len(out))
	}
	return out
}
