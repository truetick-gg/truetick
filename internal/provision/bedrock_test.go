package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

func TestWriteGeyserConfigSeedCreatesFloodgateAuth(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Type: "PAPER", BedrockCrossplay: true}
	if err := writeGeyserConfigSeed(srv, Config{}, dir); err != nil {
		t.Fatalf("writeGeyserConfigSeed: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(geyserConfigRelPath)))
	if err != nil {
		t.Fatalf("read seeded config: %v", err)
	}
	// No proxy-protocol backend (Config{}), so the seed is the base floodgate-auth.
	if string(b) != geyserConfigSeed {
		t.Fatalf("seed = %q, want the verified bytes %q", string(b), geyserConfigSeed)
	}
}

// A server behind our edge (cfg.ProxyProtocolToBackend) has a Paper backend that
// REQUIRES a PROXY v2 header on every connection. Geyser bridges to that backend
// locally without one, so the backend drops it ("End of stream") and no Bedrock
// player can join (emberbay, 2026-07-21). The seed must turn on Geyser's
// advanced.java.use-haproxy-protocol so Geyser prepends the header.
func TestWriteGeyserConfigSeedSetsHAProxyWhenBackendRequiresIt(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Type: "PAPER", BedrockCrossplay: true}
	if err := writeGeyserConfigSeed(srv, Config{ProxyProtocolToBackend: true}, dir); err != nil {
		t.Fatalf("writeGeyserConfigSeed: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(geyserConfigRelPath)))
	if err != nil {
		t.Fatalf("read seeded config: %v", err)
	}
	got := string(b)
	if !strings.Contains(got, "auth-type: floodgate") {
		t.Fatalf("seed must keep floodgate auth, got %q", got)
	}
	// Path is advanced.java.use-haproxy-protocol (Geyser config-version 7); the
	// exact indentation was spike-verified against the real image (2026-07-21).
	if !strings.Contains(got, "advanced:\n  java:\n    use-haproxy-protocol: true\n") {
		t.Fatalf("seed must enable advanced.java.use-haproxy-protocol behind a proxy-protocol backend, got %q", got)
	}
}

// Without a proxy-protocol backend the haproxy block must NOT appear — sending a
// PROXY header to a backend that doesn't expect one would break the bridge.
func TestWriteGeyserConfigSeedNoHAProxyWithoutProxyBackend(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Type: "PAPER", BedrockCrossplay: true}
	if err := writeGeyserConfigSeed(srv, Config{}, dir); err != nil {
		t.Fatalf("writeGeyserConfigSeed: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(geyserConfigRelPath)))
	if strings.Contains(string(b), "use-haproxy-protocol") {
		t.Fatalf("seed must not set haproxy without a proxy-protocol backend, got %q", string(b))
	}
}

// The agent/control-plane runs as root, so the config it writes is root-owned,
// but Geyser runs as the game uid (1000) and must WRITE its config (it expands
// our seed on first load). A root-owned config bricks Geyser startup — the same
// class as the 2026-07-20 server.properties incident. The seed hands the file
// AND the Geyser-Spigot dir it created to the data dir's owner (itzg owns the
// data dir as the game uid).
func TestWriteGeyserConfigSeedChownsToGameUid(t *testing.T) {
	dir := t.TempDir()
	calls := fakeOwnership(t, map[string][2]int{dir: {1000, 1000}}, nil)
	srv := store.Server{ID: "s1", Type: "PAPER", BedrockCrossplay: true}
	if err := writeGeyserConfigSeed(srv, Config{}, dir); err != nil {
		t.Fatalf("writeGeyserConfigSeed: %v", err)
	}
	path := filepath.Join(dir, filepath.FromSlash(geyserConfigRelPath))
	geyserDir := filepath.Dir(path)
	chowned := map[string][2]int{}
	for _, c := range *calls {
		chowned[c.path] = [2]int{c.uid, c.gid}
	}
	if chowned[path] != [2]int{1000, 1000} {
		t.Fatalf("config file not chowned to game uid, calls=%+v", *calls)
	}
	if chowned[geyserDir] != [2]int{1000, 1000} {
		t.Fatalf("Geyser-Spigot dir not chowned to game uid, calls=%+v", *calls)
	}
}

// A failed chown must abort — publishing a root-owned config is exactly the
// silent breakage this fix removes, so it must never be left behind.
func TestWriteGeyserConfigSeedAbortsWhenChownFails(t *testing.T) {
	dir := t.TempDir()
	boom := os.ErrPermission
	fakeOwnership(t, map[string][2]int{dir: {1000, 1000}}, boom)
	srv := store.Server{ID: "s1", Type: "PAPER", BedrockCrossplay: true}
	if err := writeGeyserConfigSeed(srv, Config{}, dir); err == nil {
		t.Fatalf("expected chown failure to abort, got nil")
	}
}

// The config belongs to the owner after first boot — Geyser rewrites it into
// its full form, and re-seeding would throw away every setting they changed.
func TestWriteGeyserConfigSeedNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, filepath.FromSlash(geyserConfigRelPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("java:\n  auth-type: online\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "s1", Type: "PAPER", BedrockCrossplay: true}
	if err := writeGeyserConfigSeed(srv, Config{}, dir); err != nil {
		t.Fatalf("writeGeyserConfigSeed: %v", err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "java:\n  auth-type: online\n" {
		t.Fatalf("owner's config was overwritten: %q", string(b))
	}
}

func TestWriteGeyserConfigSeedNoopWhenOff(t *testing.T) {
	dir := t.TempDir()
	if err := writeGeyserConfigSeed(store.Server{ID: "s1", Type: "PAPER"}, Config{}, dir); err != nil {
		t.Fatalf("writeGeyserConfigSeed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(geyserConfigRelPath))); !os.IsNotExist(err) {
		t.Fatalf("seed written with crossplay off")
	}
}

// The crossplay bundle installs Geyser and Floodgate from GeyserMC's own
// downloads, so a catalog row for either is a duplicate jar — and on Modrinth
// a fatal one, since every Geyser build there is version_type=beta and itzg
// resolves release (slatesmp, 2026-08-23). The panel writes Modrinth PROJECT
// IDS, not slugs, which is why migration 0055's slug-only cleanup never saw
// them; both forms have to be recognised here.
func TestIsCrossplayBundleProject(t *testing.T) {
	for _, ref := range []string{"geyser", "floodgate", "Geyser", "FLOODGATE", "wKkoqHrH", "bWrNNfkb"} {
		if !IsCrossplayBundleProject(ref) {
			t.Errorf("IsCrossplayBundleProject(%q) = false, want true", ref)
		}
	}
	// Not everything with a Bedrock-ish name is the bundle. ViaVersion and
	// friends stay installable.
	for _, ref := range []string{"viaversion", "geysermc-extras", "", "chunky"} {
		if IsCrossplayBundleProject(ref) {
			t.Errorf("IsCrossplayBundleProject(%q) = true, want false", ref)
		}
	}
}
