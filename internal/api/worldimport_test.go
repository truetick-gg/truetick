package api

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"mchost/internal/backup"
	"mchost/internal/cluster"
)

// importRouter is a worldsRouter preloaded with a data root: dirs is the
// top-level listing and worlds is the set of dir names that hold a level.dat.
func importRouter(dirs []string, files []string, worlds ...string) *worldsRouter {
	fr := &worldsRouter{}
	fr.listFiles = func(_ context.Context, _, _ string) ([]cluster.FileEntry, error) {
		out := make([]cluster.FileEntry, 0, len(dirs)+len(files))
		for _, d := range dirs {
			out = append(out, cluster.FileEntry{Name: d, IsDir: true})
		}
		for _, f := range files {
			out = append(out, cluster.FileEntry{Name: f, IsDir: false})
		}
		return out, nil
	}
	has := make(map[string]bool, len(worlds))
	for _, w := range worlds {
		has[w+"/level.dat"] = true
	}
	fr.readFile = func(_ context.Context, _, path string) ([]byte, bool, error) {
		if has[path] {
			return []byte("NBT"), false, nil
		}
		return nil, false, os.ErrNotExist
	}
	return fr
}

// TestActivateImportedWorldActivatesSoleWorld reproduces the 2026-08-25
// harpy-express incident: the customer imported a map archive whose root
// folder is "The Harpy Express", the server's level-name was still the
// default "world", and no world/ directory came with the archive. Before this
// change the import left level-name alone, so every start generated a fresh
// vanilla world next to the 287 MB map and the panel still said "World
// imported — start the server to load it".
func TestActivateImportedWorldActivatesSoleWorld(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := importRouter(
		[]string{"The Harpy Express", "mods", "config"},
		[]string{"server.properties"},
		"The Harpy Express",
	)

	s := worldsSvc(fc, fr)
	out, err := s.ActivateImportedWorld(context.Background(), fc.m["s1"])
	if err != nil {
		t.Fatalf("ActivateImportedWorld: %v", err)
	}

	if out.Activated != "The Harpy Express" {
		t.Errorf("Activated = %q, want %q", out.Activated, "The Harpy Express")
	}
	if out.Active != "The Harpy Express" {
		t.Errorf("Active = %q, want %q", out.Active, "The Harpy Express")
	}
	if got := fc.m["s1"].Properties["level-name"]; got != "The Harpy Express" {
		t.Errorf("stored level-name = %q, want %q", got, "The Harpy Express")
	}
}

// TestActivateImportedWorldLeavesMatchingNameAlone: the archive brought a
// world/ and the server already boots "world" → nothing to fix, so the import
// must not report an activation it did not perform.
func TestActivateImportedWorldLeavesMatchingNameAlone(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := importRouter([]string{"world", "plugins"}, []string{"server.properties"}, "world")

	s := worldsSvc(fc, fr)
	out, err := s.ActivateImportedWorld(context.Background(), fc.m["s1"])
	if err != nil {
		t.Fatalf("ActivateImportedWorld: %v", err)
	}

	if out.Activated != "" {
		t.Errorf("Activated = %q, want \"\" (nothing changed)", out.Activated)
	}
	if out.Active != "world" {
		t.Errorf("Active = %q, want world", out.Active)
	}
	if got, ok := fc.m["s1"].Properties["level-name"]; ok {
		t.Errorf("level-name was written (%q); an already-correct level-name must not be touched", got)
	}
}

// TestActivateImportedWorldFoldsDimensions: a Bukkit-style export carries the
// nether and the end as sibling folders (<base>_nether, <base>_the_end), each
// with its own level.dat. Counting them as separate worlds would make an
// ordinary one-world archive look ambiguous and leave it unactivated.
func TestActivateImportedWorldFoldsDimensions(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := importRouter(
		[]string{"survival", "survival_nether", "survival_the_end", "plugins"},
		nil,
		"survival", "survival_nether", "survival_the_end",
	)

	s := worldsSvc(fc, fr)
	out, err := s.ActivateImportedWorld(context.Background(), fc.m["s1"])
	if err != nil {
		t.Fatalf("ActivateImportedWorld: %v", err)
	}

	if out.Activated != "survival" {
		t.Errorf("Activated = %q, want survival", out.Activated)
	}
	if len(out.Found) != 1 || out.Found[0] != "survival" {
		t.Errorf("Found = %v, want [survival] — dimensions belong to their base world", out.Found)
	}
	if got := fc.m["s1"].Properties["level-name"]; got != "survival" {
		t.Errorf("stored level-name = %q, want survival", got)
	}
}

// TestActivateImportedWorldNeverFoldsAwayActive: an owner who deliberately
// boots a dimension folder (level-name=world_nether) must keep it. Folding it
// into world/ would hide the fact that the archive DID bring what the server
// boots, and the import would silently repoint level-name at world.
func TestActivateImportedWorldNeverFoldsAwayActive(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")
	srv := fc.m["s1"]
	srv.Properties = map[string]string{"level-name": "world_nether"}
	fc.m["s1"] = srv

	fr := importRouter([]string{"world", "world_nether"}, nil, "world", "world_nether")

	s := worldsSvc(fc, fr)
	out, err := s.ActivateImportedWorld(context.Background(), srv)
	if err != nil {
		t.Fatalf("ActivateImportedWorld: %v", err)
	}

	if out.Activated != "" {
		t.Errorf("Activated = %q, want \"\" — the archive already carries the active world", out.Activated)
	}
	if out.Active != "world_nether" {
		t.Errorf("Active = %q, want world_nether", out.Active)
	}
	if got := fc.m["s1"].Properties["level-name"]; got != "world_nether" {
		t.Errorf("level-name = %q, want world_nether (unchanged)", got)
	}
}

// TestActivateImportedWorldRejectsUnusableName: level-name travels to the
// container as the LEVEL env var and from there into server.properties, so a
// name the properties file cannot carry must never be written. A zip entry
// name is attacker-controlled and Linux filenames may hold newlines, so the
// guard has to live here, not in the archive extractor.
func TestActivateImportedWorldRejectsUnusableName(t *testing.T) {
	for _, name := range []string{
		"bad\nname",
		strings.Repeat("w", 65),
	} {
		t.Run(name[:min(len(name), 12)], func(t *testing.T) {
			fc := newFakeCache()
			fc.put("s1", "acct", "hibernated")

			fr := importRouter([]string{name}, nil, name)

			s := worldsSvc(fc, fr)
			out, err := s.ActivateImportedWorld(context.Background(), fc.m["s1"])
			if err != nil {
				t.Fatalf("ActivateImportedWorld: %v", err)
			}

			if out.Activated != "" {
				t.Errorf("Activated = %q, want \"\" — the name is not usable as level-name", out.Activated)
			}
			if out.Active != "world" {
				t.Errorf("Active = %q, want world", out.Active)
			}
			if got, ok := fc.m["s1"].Properties["level-name"]; ok {
				t.Errorf("level-name was written (%q); an unusable name must not reach server.properties", got)
			}
		})
	}
}

// TestActivateImportedWorldRecordsAudit: the world import wrote no audit row
// at all before 2026-08-25, so that incident had to be reconstructed from
// inode timestamps on the box. Since R-N4 B7b the row is the import's own —
// written once the files are in, for every import, not only one that changed
// level-name — and names the account (the route's context carries no caller)
// and the world the server boots.
func TestActivateImportedWorldRecordsAudit(t *testing.T) {
	f, _ := newImportFixture(rowsOf(backup.KindAuto, 2*gib))
	if _, err := f.commitImport(t); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, e := range f.as.inserted {
		rows = append(rows, e.Action)
		if e.Action == "world.import" {
			if e.Detail != "The Harpy Express" {
				t.Errorf("Detail = %q, want the world the server boots", e.Detail)
			}
			if e.AccountID != "a" {
				t.Errorf("AccountID = %q, want a — the row must name the owning account", e.AccountID)
			}
		}
	}
	if !reflect.DeepEqual(rows, []string{"world.import"}) {
		t.Fatalf("activity log = %v, want one world.import row", rows)
	}
}

// TestActivateImportedWorldLeavesAmbiguousArchiveAlone: a multi-world archive
// (a Multiverse server, say) gives us no basis to pick one, so level-name must
// stay put and the panel must get the full list to offer. Guard on the
// contract the panel branches on, not a case that drove new code.
func TestActivateImportedWorldLeavesAmbiguousArchiveAlone(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := importRouter([]string{"lobby", "minigames"}, nil, "lobby", "minigames")

	s := worldsSvc(fc, fr)
	out, err := s.ActivateImportedWorld(context.Background(), fc.m["s1"])
	if err != nil {
		t.Fatalf("ActivateImportedWorld: %v", err)
	}

	if out.Activated != "" {
		t.Errorf("Activated = %q, want \"\" — two worlds, no basis to pick", out.Activated)
	}
	if len(out.Found) != 2 {
		t.Errorf("Found = %v, want both worlds so the panel can offer them", out.Found)
	}
	if _, ok := fc.m["s1"].Properties["level-name"]; ok {
		t.Error("level-name must not be written for an ambiguous archive")
	}
}

// TestActivateImportedWorldReportsEmptyForWorldlessArchive: a plugins-only or
// config-only archive brings no world at all. Reporting an empty list is what
// stops the panel from claiming "start the server to load it".
func TestActivateImportedWorldReportsEmptyForWorldlessArchive(t *testing.T) {
	fc := newFakeCache()
	fc.put("s1", "acct", "hibernated")

	fr := importRouter([]string{"plugins", "config"}, []string{"server.properties"})

	s := worldsSvc(fc, fr)
	out, err := s.ActivateImportedWorld(context.Background(), fc.m["s1"])
	if err != nil {
		t.Fatalf("ActivateImportedWorld: %v", err)
	}

	if out.Activated != "" || len(out.Found) != 0 {
		t.Errorf("Activated=%q Found=%v, want no activation and no worlds", out.Activated, out.Found)
	}
	if out.Active != "world" {
		t.Errorf("Active = %q, want world", out.Active)
	}
}
