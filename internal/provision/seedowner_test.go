package provision

import (
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/store"
)

// The remaining seed writers create directories the game container must be able
// to write into (config/) or at least own consistently (.mchost-patches). We run
// as root, the game runs as uid 1000, and itzg only chowns /data recursively
// when its top level is not already the game uid — so on any server that has
// booted before, a directory we create stays root-owned forever. That is the
// 2026-07-29 titanevents class (root-owned /data/mods blocked every later mod
// install by the game container). writeGeyserConfigSeed already hands its
// output over; these two did not.

func TestWriteProxyProtocolPatchHandsDirAndFileToGameUID(t *testing.T) {
	dir := t.TempDir()
	calls := fakeOwnership(t, map[string][2]int{dir: {1000, 1000}}, nil)

	if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "PAPER"}, dir); err != nil {
		t.Fatalf("writeProxyProtocolPatch: %v", err)
	}
	wantDir := filepath.Join(dir, ".mchost-patches")
	wantFile := filepath.Join(wantDir, "proxy-protocol.json")
	for _, want := range []string{wantDir, wantFile} {
		found := false
		for _, c := range *calls {
			if c.path == want && c.uid == 1000 && c.gid == 1000 {
				found = true
			}
		}
		if !found {
			t.Fatalf("%q not chowned to the game uid; calls = %v", want, *calls)
		}
	}
}

func TestWriteProxyProtocolPatchAbortsWhenChownFails(t *testing.T) {
	dir := t.TempDir()
	fakeOwnership(t, map[string][2]int{dir: {1000, 1000}}, os.ErrPermission)

	if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "PAPER"}, dir); err == nil {
		t.Fatal("expected chown failure to abort, got nil")
	}
}

func TestWritePresetSeedHandsCreatedPathsToGameUID(t *testing.T) {
	dir := t.TempDir()
	calls := fakeOwnership(t, map[string][2]int{dir: {1000, 1000}}, nil)

	srv := store.Server{ID: "s1", Type: "PAPER", PerfPreset: "v1"}
	if err := writePresetSeed(srv, dir); err != nil {
		t.Fatalf("writePresetSeed: %v", err)
	}
	// Every seeded file, plus the config/ directory the seed has to create.
	want := []string{
		filepath.Join(dir, "spigot.yml"),
		filepath.Join(dir, "bukkit.yml"),
		filepath.Join(dir, "config"),
		filepath.Join(dir, "config", "paper-world-defaults.yml"),
	}
	for _, w := range want {
		found := false
		for _, c := range *calls {
			if c.path == w && c.uid == 1000 && c.gid == 1000 {
				found = true
			}
		}
		if !found {
			t.Fatalf("%q not chowned to the game uid; calls = %v", w, *calls)
		}
	}
}

func TestWritePresetSeedAbortsWhenChownFails(t *testing.T) {
	dir := t.TempDir()
	fakeOwnership(t, map[string][2]int{dir: {1000, 1000}}, os.ErrPermission)

	srv := store.Server{ID: "s1", Type: "PAPER", PerfPreset: "v1"}
	if err := writePresetSeed(srv, dir); err == nil {
		t.Fatal("expected chown failure to abort, got nil")
	}
}

// With ownership unavailable (non-Unix dev box: the ownership lookup reports
// ok=false) both writers must behave exactly as before — files written, no chown
// attempted.
func TestSeedWritersSkipChownWhenOwnerUnknown(t *testing.T) {
	dir := t.TempDir()
	calls := fakeOwnership(t, map[string][2]int{}, nil) // no entry for dir → ok=false

	if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "PAPER"}, dir); err != nil {
		t.Fatalf("writeProxyProtocolPatch: %v", err)
	}
	if err := writePresetSeed(store.Server{ID: "s1", Type: "PAPER", PerfPreset: "v1"}, dir); err != nil {
		t.Fatalf("writePresetSeed: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("chowns with unknown owner = %v, want none", *calls)
	}
	for _, p := range []string{
		filepath.Join(dir, ".mchost-patches", "proxy-protocol.json"),
		filepath.Join(dir, "spigot.yml"),
		filepath.Join(dir, "config", "paper-world-defaults.yml"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%q not written: %v", p, err)
		}
	}
}
