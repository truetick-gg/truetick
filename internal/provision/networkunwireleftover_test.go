package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

// M7. A backend attached before it had ever booted has no config/paper-global.yml,
// so the render creates one: a root proxies: key and our velocity: branch under
// it, and nothing else (TestBackendRenderCreatesOnlyAParsableProxiesBranchOnFirstBoot
// pins that shape). Detach then cuts the branch and leaves
//
//	proxies:
//
// on its own. It parses, so nothing complains — but no Paper server on earth
// has a paper-global.yml that is one childless key, and the owner who opens the
// file manager to check whether the detach worked finds a file that looks like
// wreckage.
//
// The end state to aim for is the one the server was in before we ever wrote
// anything: no file. Paper writes a complete one, with its own defaults and
// header, on the next load — that is where this file comes from in the first
// place, and it is the very behaviour the arc relies on elsewhere (design
// §3.3b: a partial file is COMPLETED by Paper, not rejected).
func TestDetachLeavesNoChildlessProxiesKeyBehindOnAFileWeCreated(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("precondition: the fixture must start with no paper-global.yml: %v", err)
	}
	member := store.Server{
		ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu",
		NetworkAuthMode: "premium", Properties: map[string]string{"online-mode": "true"},
	}
	if err := writeBackendNetworkConfig(member, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	paperRewrite(t, path)

	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}

	b, err := os.ReadFile(path)
	if err == nil {
		if strings.TrimSpace(string(b)) == "" || strings.TrimSpace(string(b)) == "proxies:" {
			t.Fatalf("the detach left a file that is nothing but our leftover root key:\n%q", string(b))
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// online-mode is still restored — the leftover cleanup is not allowed to
	// skip the half of the unwire that matters for security (design §3.3a).
	if got := mustReadFile(t, filepath.Join(dataDir, "server.properties")); !strings.Contains(got, "online-mode=true") {
		t.Fatalf("the owner's pre-attach online-mode must still come back:\n%s", got)
	}
	// And it is idempotent: a second start finds no receipt and does nothing.
	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("second detach render: %v", err)
	}
}

// The opposite side, and the one that must not regress: a file with real
// content under proxies: keeps both the key and every sibling. proxies.
// proxy-protocol in particular is set by our own itzg patch (ADR-0023), so
// taking the key out from under it would break DDoS protection on every
// backend that ever left a network.
func TestDetachKeepsAProxiesSectionThatStillHasOtherChildren(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	if err := os.WriteFile(path, liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	member := store.Server{
		ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu",
		NetworkAuthMode: "premium", Properties: map[string]string{"online-mode": "true"},
	}
	if err := writeBackendNetworkConfig(member, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	paperRewrite(t, path)
	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}

	got := mustReadFile(t, path)
	if !strings.Contains(got, "proxies:") {
		t.Fatalf("a proxies: section with other children is not ours to remove:\n%s", got)
	}
	if !strings.Contains(got, "proxy-protocol") {
		t.Fatalf("proxies.proxy-protocol is set by our own itzg patch and must survive:\n%s", got)
	}
	if strings.Contains(got, "velocity:") {
		t.Fatalf("our branch should be gone:\n%s", got)
	}
}

// M9 sentinel, provision side. This predicate gates a WRITE: with no auth mode
// sourced the render leaves the managed block exactly as it is, so writing
// online-mode next to an untouched block would desync the two halves PaperMC
// requires to match. internal/api's networkProjectsOnlineMode gates a
// projection on READ and deliberately holds in the same state. They shared one
// name until fix wave 2, M9.
func TestRenderOwnershipStopsShortOfAnUnsourcedAuthMode(t *testing.T) {
	srv := store.Server{ID: "b1", Type: "PAPER", NetworkID: "net-1", NetworkAuthMode: ""}
	if networkOwnsOnlineMode(srv) {
		t.Fatal("with no auth mode sourced the render writes nothing, so it must not claim the online-mode key either")
	}
	srv.NetworkAuthMode = "premium"
	if !networkOwnsOnlineMode(srv) {
		t.Fatal("with a mode sourced the render does write, and the key is the network's")
	}
}
