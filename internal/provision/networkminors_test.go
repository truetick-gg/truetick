package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

// M1. filepath.Join(dataRoot, "") silently yields dataRoot, so an empty proxy
// id turned "which proxy's secret?" into "<dataRoot>/forwarding.secret".
// Reachable in normal operation: a member on a node whose network has no proxy
// yet gets an empty NetworkProxyId alongside a perfectly non-empty auth mode
// (EnrichNetworkSpec leaves the id empty on the honest "no proxy on this node"
// answer, by design).
//
// Usually that path does not exist and the render fails with an error naming a
// file that is not a proxy directory. The dangerous case is when it DOES exist
// — the render would then wire a backend to a secret belonging to nothing, and
// the failure surfaces as a login that dies with clean logs on both sides.
func TestBackendRenderRefusesEmptyProxyID(t *testing.T) {
	root := t.TempDir()
	// The trap: a readable file at exactly the path the empty join produces.
	if err := os.WriteFile(filepath.Join(root, "forwarding.secret"), []byte("not-a-proxys-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "b1")
	if err := os.MkdirAll(filepath.Join(dataDir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", NetworkAuthMode: "premium"} // no ProxyServerID

	err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir)
	if err == nil {
		t.Fatal("an empty proxy id must be refused outright, not joined away into the data root")
	}
	if !strings.Contains(err.Error(), "net-1") {
		t.Fatalf("the refusal must name the network so the owner knows which one has no proxy here: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "config", "paper-global.yml")); statErr == nil {
		t.Fatal("nothing may be written on this path")
	}
}

// M4. Marker scanning was asymmetric: the YAML side sweeps the whole file for
// stray markers, the TOML side only looked inside [servers]. A marker that
// ends up outside the table — exactly what night-config's comment
// reattachment produces when it rewrites the file (design §3.3b: a comment is
// bound to the entry it preceded at parse time, and our end marker precedes
// the NEXT table's header) — was never removed and accumulated with every
// render.
func TestProxyRenderStripsMarkersOutsideServersTable(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	orig := "online-mode = true\n" +
		"player-info-forwarding-mode = \"modern\"\n" +
		networkConfigEndMarker + "\n" + // drifted above the table
		"[servers]\n" +
		"\tlobby = \"127.0.0.1:30066\"\n" +
		"\n[advanced]\n" +
		networkConfigBeginMarker + "\n" + // drifted into a later table
		"compression-level = -1\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{
		ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembersComplete: true,
		NetworkMembers:         []store.NetworkMember{{Name: "b1", Port: 30001}},
	}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := mustReadFile(t, path)
	if n := strings.Count(got, networkConfigBeginMarker); n != 1 {
		t.Fatalf("begin marker appears %d times, want exactly 1 (the drifted one must be swept):\n%s", n, got)
	}
	if n := strings.Count(got, networkConfigEndMarker); n != 1 {
		t.Fatalf("end marker appears %d times, want exactly 1:\n%s", n, got)
	}
	// The stray markers must be gone from where they drifted to, not merely
	// outnumbered: the sole surviving pair belongs to the managed block.
	if !strings.Contains(got, "\tb1 = \"172.17.0.1:30001\"") {
		t.Fatalf("managed entry missing:\n%s", got)
	}
	if strings.Contains(got, networkConfigBeginMarker+"\ncompression-level") {
		t.Fatalf("the marker that drifted into [advanced] is still there:\n%s", got)
	}

	// And it must converge: a second render over the swept file changes nothing.
	before := mustReadFile(t, path)
	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("second render: %v", err)
	}
	if after := mustReadFile(t, path); after != before {
		t.Fatalf("second render changed the file:\n--- before ---\n%s\n--- after ---\n%s", before, after)
	}
}

// Foreign content outside [servers] is still not ours: the sweep removes our
// own marker comments only, never anything else that happens to live there.
func TestProxyRenderMarkerSweepLeavesForeignLinesOutsideServers(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	orig := "online-mode = true\n" +
		"player-info-forwarding-mode = \"modern\"\n" +
		"# an owner's own note\n" +
		"[servers]\n" +
		"\tlobby = \"127.0.0.1:30066\"\n" +
		"\n[advanced]\n" +
		"# another note\n" +
		"compression-level = -1\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{
		ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembersComplete: true,
		NetworkMembers:         []store.NetworkMember{{Name: "b1", Port: 30001}},
	}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := mustReadFile(t, path)
	for _, keep := range []string{"# an owner's own note", "# another note", "compression-level = -1", "lobby = \"127.0.0.1:30066\""} {
		if !strings.Contains(got, keep) {
			t.Fatalf("the sweep removed a line that is not ours (%q):\n%s", keep, got)
		}
	}
}
