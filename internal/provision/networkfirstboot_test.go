package provision

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

// The first live QA on DEV (2026-08-18) killed a proxy outright with the
// ordering the panel itself suggests first: create the proxy, make a network on
// it, attach a backend, THEN start. The render ran before the container had
// ever booted, wrote a minimal velocity.toml of its own, and from that moment:
//
//	[mc-image-helper] : The file /server/velocity.toml already exists
//	[ERROR]: Server 'lobby' for forced host 'lobby.example.com' does not exist
//	[ERROR]: Your configuration is invalid. Velocity will not start up ...
//
// The mechanism has two halves and both are somebody else's behaviour, which
// is why no unit test caught it: the itzg image skips downloading the stock
// config when the file is ALREADY there, and Velocity fills every section our
// minimal file omits from its own built-in defaults — including [forced-hosts],
// which points at lobby/factions/minigames, the three stock [servers] entries
// our minimal file does not have. Exit 1, three restarts, unrecoverable by any
// means the product offers.
//
// So: a file we have not seen is not a file we may create. The image writes it
// on first boot, and the wiring lands on the next start — the same "applies on
// restart" contract the panel already states for every other network change.
func TestProxyRenderWritesNothingBeforeTheImageHasWrittenVelocityToml(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	srv := store.Server{
		ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: true,
	}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render on a data dir with no velocity.toml: %v", err)
	}

	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		got, _ := os.ReadFile(path)
		t.Fatalf("the render created velocity.toml before the image could write the stock one — the image then skips its download and Velocity refuses to start on the missing sections:\n%s", got)
	}

	// Second start: the image has written the stock file, and now the wiring is
	// ours to splice in. This half is what makes the no-op above a deferral
	// rather than a feature that never applies.
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render over the stock file: %v", err)
	}
	got := mustReadFile(t, path)
	if !strings.Contains(got, `survival = "172.17.0.1:30001"`) {
		t.Fatalf("the deferred wiring never landed on the start that had a stock file to splice into:\n%s", got)
	}
	if !strings.Contains(got, "[forced-hosts]") {
		t.Fatalf("the stock sections Velocity validates against must survive the splice:\n%s", got)
	}
}

// A file that exists but is empty is the same state by a different route: the
// image's "already exists" check is about the path, not the size, so it will
// not download over it either. Splicing into it produces exactly the minimal
// config that could not boot. We cannot repair that state by writing — only by
// not making it worse.
func TestProxyRenderWritesNothingIntoAnEmptyVelocityToml(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{
		ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "premium",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: true,
	}

	if err := writeProxyNetworkConfig(srv, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	if got := mustReadFile(t, path); got != "" {
		t.Fatalf("an empty velocity.toml is a file the image has not written yet, not a file to splice into:\n%s", got)
	}
}

// The backend's own first-boot file is NOT the same class, and this test is the
// instrument for that claim rather than a comment asserting it.
//
// config/paper-global.yml is written by Paper, not by mc-image-helper, and
// Paper has no "the file already exists, skip it" step: it loads whatever is
// there, fills every key it does not find from its own defaults, and saves the
// merged result back. That is the behaviour the same DEV QA measured from the
// other side — Paper rewrote the file we had created and our comments were
// gone, while the keys we wrote stayed. A partial file is therefore completed,
// not rejected.
//
// So the backend render keeps creating the file when it is absent, and the
// property that has to hold is that what we create is a file Paper can complete:
// a single root proxies: key with our branch under it, parsing cleanly, and no
// other section invented.
func TestBackendRenderCreatesOnlyAParsableProxiesBranchOnFirstBoot(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("precondition: the fixture must start without a paper-global.yml: %v", err)
	}
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu", NetworkAuthMode: "premium"}

	if err := writeBackendNetworkConfig(srv, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	got := mustReadFile(t, path)
	// A duplicate root key shows up as a "\nproxies:" occurrence; the one at
	// the very top has no newline before it. (M10: this line used to add a
	// strings.Count(...)*0 term — a summand that could never contribute,
	// reading as a second check where there was none.)
	if dup := strings.Count(got, "\nproxies:"); !strings.HasPrefix(got, "proxies:\n") || dup != 0 {
		t.Fatalf("a created paper-global.yml must carry exactly one root proxies: key, at the top:\n%s", got)
	}
	for _, want := range []string{"  velocity:\n", "enabled: true", `secret: "s3cret"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in the created file:\n%s", want, got)
		}
	}
	// Nothing else invented: the file is exactly the block plus its root key.
	if lines := strings.Count(strings.TrimSuffix(got, "\n"), "\n") + 1; lines != 7 {
		t.Fatalf("the created file must be the root key plus the six block lines, got %d lines:\n%s", lines, got)
	}
}
