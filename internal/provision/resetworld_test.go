package provision

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/store"
)

func mkWorld(t *testing.T, root, id, name string) {
	t.Helper()
	for _, d := range []string{name, name + "_nether", name + "_the_end"} {
		p := filepath.Join(root, id, d)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "level.dat"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(t *testing.T, parts ...string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(parts...))
	return err == nil
}

// A tenant controls level-name (serverprops KindText historically checked only
// length and newlines). ResetWorld joins it onto the data dir and RemoveAll's
// it, so before this guard level-name ".." deleted the whole data root (every
// server on the node) and "../victim" deleted a sibling tenant's data dir. A
// "sub/world" where sub is a symlink out of the dir is the same escape. All must
// be refused with an error, and the sibling and data root left intact.
func TestResetWorldRefusesPathTraversalLevelName(t *testing.T) {
	for _, level := range []string{"..", "../victim", "sub/world"} {
		t.Run(level, func(t *testing.T) {
			root := t.TempDir()
			id := "attacker"
			mkWorld(t, root, id, "world") // a real world in the attacker's own dir

			victim := filepath.Join(root, "victim")
			if err := os.MkdirAll(filepath.Join(victim, "world"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(victim, "server.properties"), []byte("secret"), 0o644); err != nil {
				t.Fatal(err)
			}
			if level == "sub/world" {
				// sub -> ../victim, so an unguarded "sub/world" would resolve to
				// victim/world and RemoveAll it. Best-effort: on Windows symlinks
				// need privilege, and the name guard rejects "sub/world" (it has a
				// separator) regardless of whether the link exists.
				_ = os.Symlink(filepath.Join("..", "victim"), filepath.Join(root, id, "sub"))
			}

			p := &Provisioner{cfg: Config{DataRoot: root}}
			srv := store.Server{ID: id, Properties: map[string]string{"level-name": level}}
			if err := p.ResetWorld(context.Background(), srv); err == nil {
				t.Fatalf("ResetWorld accepted path-like level-name %q", level)
			}
			if _, err := os.Stat(filepath.Join(victim, "world")); err != nil {
				t.Fatalf("sibling tenant world was deleted via level-name %q: %v", level, err)
			}
			if _, err := os.Stat(victim); err != nil {
				t.Fatalf("sibling tenant dir was deleted via level-name %q: %v", level, err)
			}
			if _, err := os.Stat(root); err != nil {
				t.Fatalf("data root was deleted via level-name %q: %v", level, err)
			}
		})
	}
}

// THE bug (audit 2026-08-27, CRITICAL): ResetWorld hardcoded the "world"
// family, so on a server whose level-name is anything else it
//   - left the ACTIVE world untouched, meaning no regeneration happened while
//     the panel reported success, and
//   - deleted `world/`, which on an imported server is the previous world the
//     import deliberately kept.
//
// One click: a silent deletion of a world nobody asked about, plus an operation
// that did nothing it claimed.
func TestResetWorldUsesLevelNameNotTheDefault(t *testing.T) {
	root := t.TempDir()
	id := "srv1"
	mkWorld(t, root, id, "smp")   // the active world
	mkWorld(t, root, id, "world") // an unrelated leftover, e.g. from an import

	p := &Provisioner{cfg: Config{DataRoot: root}}
	srv := store.Server{ID: id, Properties: map[string]string{"level-name": "smp"}}
	if err := p.ResetWorld(context.Background(), srv); err != nil {
		t.Fatalf("ResetWorld: %v", err)
	}

	for _, d := range []string{"smp", "smp_nether", "smp_the_end"} {
		if exists(t, root, id, d) {
			t.Errorf("active world dir %q survived — the reset did nothing it claimed", d)
		}
	}
	for _, d := range []string{"world", "world_nether", "world_the_end"} {
		if !exists(t, root, id, d) {
			t.Errorf("unrelated dir %q was deleted — silent data loss", d)
		}
	}
}

// With no level-name set the server really does use "world", so the previous
// behaviour is correct there and must not regress.
func TestResetWorldDefaultsToWorld(t *testing.T) {
	root := t.TempDir()
	id := "srv2"
	mkWorld(t, root, id, "world")

	p := &Provisioner{cfg: Config{DataRoot: root}}
	if err := p.ResetWorld(context.Background(), store.Server{ID: id}); err != nil {
		t.Fatalf("ResetWorld: %v", err)
	}
	for _, d := range []string{"world", "world_nether", "world_the_end"} {
		if exists(t, root, id, d) {
			t.Errorf("dir %q survived a default-name reset", d)
		}
	}
}

// An empty level-name in properties must behave like an absent one, not like a
// world named "" (which would resolve to the data dir itself).
func TestResetWorldTreatsEmptyLevelNameAsDefault(t *testing.T) {
	root := t.TempDir()
	id := "srv3"
	mkWorld(t, root, id, "world")

	p := &Provisioner{cfg: Config{DataRoot: root}}
	srv := store.Server{ID: id, Properties: map[string]string{"level-name": ""}}
	if err := p.ResetWorld(context.Background(), srv); err != nil {
		t.Fatalf("ResetWorld: %v", err)
	}
	if exists(t, root, id, "world") {
		t.Error("empty level-name did not fall back to \"world\"")
	}
	if !exists(t, root, id) {
		t.Fatal("the server's data directory itself was deleted")
	}
}

// Mods, configs and server.properties must survive: reset regenerates the
// world, it does not reinstall the server.
func TestResetWorldLeavesEverythingElseAlone(t *testing.T) {
	root := t.TempDir()
	id := "srv4"
	mkWorld(t, root, id, "smp")
	if err := os.MkdirAll(filepath.Join(root, id, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, id, "server.properties"), []byte("level-name=smp\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := &Provisioner{cfg: Config{DataRoot: root}}
	srv := store.Server{ID: id, Properties: map[string]string{"level-name": "smp"}}
	if err := p.ResetWorld(context.Background(), srv); err != nil {
		t.Fatalf("ResetWorld: %v", err)
	}
	if !exists(t, root, id, "plugins") {
		t.Error("plugins directory was deleted")
	}
	if !exists(t, root, id, "server.properties") {
		t.Error("server.properties was deleted")
	}
}

// Restore and world-import extract into <dataRoot>/<id>.restore and
// <dataRoot>/<id>.import — SIBLINGS of the server's data dir, not children.
// deprovision removed only <dataRoot>/<id>, so a staging dir left behind by a
// crash mid-extraction (OOM, agent restart, SIGKILL) survived the server's
// deletion and became unreclaimable: nothing else in the repo references those
// suffixes, and the quota sweep measures strictly <dataRoot>/<serverID>, so
// tens of gigabytes sat unaccounted for, forever (audit 2026-08-27).
func TestServerDirsCoversStagingLeftovers(t *testing.T) {
	got := serverDirs("/srv/mchost/data", "srv1")
	want := []string{
		"/srv/mchost/data/srv1",
		"/srv/mchost/data/srv1.restore",
		"/srv/mchost/data/srv1.import",
	}
	if len(got) != len(want) {
		t.Fatalf("serverDirs = %v, want %v", got, want)
	}
	for i := range want {
		if filepath.ToSlash(got[i]) != want[i] {
			t.Errorf("serverDirs[%d] = %q, want %q", i, filepath.ToSlash(got[i]), want[i])
		}
	}
}

// The data dir must come FIRST: it is the one whose removal defines success,
// and a failure cleaning a staging leftover must not stop it.
func TestServerDirsPutsTheDataDirFirst(t *testing.T) {
	got := serverDirs("/root", "s1")
	if filepath.ToSlash(got[0]) != "/root/s1" {
		t.Fatalf("first dir = %q, want the data dir", got[0])
	}
}

// The suffixes must be exact: a server literally named "srv1.restore" is a
// different server, and deleting srv1 must never touch it.
func TestServerDirsDoesNotMatchAnotherServerByPrefix(t *testing.T) {
	for _, d := range serverDirs("/root", "srv1") {
		if filepath.ToSlash(d) == "/root/srv10" || filepath.ToSlash(d) == "/root/srv1.restore.restore" {
			t.Errorf("serverDirs reached %q", d)
		}
	}
}
