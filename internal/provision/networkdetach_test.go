package provision

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/store"
)

// detachedFrom returns srv as the store row looks AFTER a successful detach:
// DetachServer clears network_id, and the spec enrichment then has nothing to
// stamp an auth mode or a proxy id from (EnrichNetworkSpec returns early on an
// empty NetworkID).
func detachedFrom(srv store.Server) store.Server {
	srv.NetworkID = ""
	srv.NetworkAuthMode = ""
	srv.ProxyServerID = ""
	srv.NetworkMembers = nil
	srv.NetworkMembersComplete = false
	return srv
}

// A backend the owner detaches must come back out of the wiring it was put
// into. Before this arc a detach changed no files at all; the arc is the first
// thing that writes them automatically, so it is the arc that owes the reverse
// operation. Without it the sequence is: "Detach" succeeds, the panel shows
// the server out of the network and running, and a player joining directly is
// met with "This server requires you to connect with Velocity" — a state
// nothing in the panel can undo.
//
// The whole-file byte comparison is the point, not decoration: the reverse
// operation is only trustworthy if it puts the file back exactly as it was.
func TestDetachRestoresTheBackendFileByteForByte(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	before := "settings:\n  save-empty-scoreboard-teams: false\n" +
		"proxies:\n" +
		"  bungee-cord:\n" +
		"    online-mode: true\n" +
		"  proxy-protocol: true\n" +
		"config-version: 33\n"
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	propsPath := filepath.Join(dataDir, "server.properties")
	propsBefore := "motd=hello\nonline-mode=true\nmax-players=20\n"
	if err := os.WriteFile(propsPath, []byte(propsBefore), 0o644); err != nil {
		t.Fatal(err)
	}

	member := store.Server{
		ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu",
		NetworkAuthMode: "premium", Properties: map[string]string{"online-mode": "true"},
	}
	if err := writeBackendNetworkConfig(member, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	if wired := mustReadFile(t, path); !strings.Contains(wired, networkConfigBeginMarker) {
		t.Fatalf("precondition: the attach render did not write the managed block:\n%s", wired)
	}

	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}

	if got := mustReadFile(t, path); got != before {
		t.Fatalf("config/paper-global.yml was not restored.\n--- want ---\n%s\n--- got ---\n%s", before, got)
	}
	if got := mustReadFile(t, propsPath); got != propsBefore {
		t.Fatalf("server.properties was not restored — a detached backend still hands authentication to a proxy that no longer routes to it.\n--- want ---\n%s\n--- got ---\n%s", propsBefore, got)
	}
}

// A backend whose owner never stored an online-mode of their own goes back to
// the vanilla default, not to the false we wrote. "The owner's value" for a
// property the owner never set is the default behaviour they had before they
// ever joined a network — and false there means the backend believes whoever
// shows up, with no forwarding section left to stop them (design §3.3a,
// reached from the detach side).
func TestDetachRestoresTheDefaultOnlineModeWhenTheOwnerStoredNone(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	if err := os.WriteFile(filepath.Join(dataDir, "config", "paper-global.yml"), liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	member := store.Server{
		ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu",
		NetworkAuthMode: "offline", // no Properties at all
	}
	if err := writeBackendNetworkConfig(member, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}
	props := mustReadFile(t, filepath.Join(dataDir, "server.properties"))
	if !strings.Contains(props, "online-mode=true") {
		t.Fatalf("online-mode must return to the vanilla default when the owner stored none:\n%s", props)
	}
}

// The owner's OWN stored value wins over the default — the DB and the file
// have to agree after the detach, or the panel's re-enabled toggle shows one
// thing while the server does another.
func TestDetachRestoresTheOwnersOwnStoredOnlineMode(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	if err := os.WriteFile(filepath.Join(dataDir, "config", "paper-global.yml"), liveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	member := store.Server{
		ID: "b1", Type: "PAPER", NetworkID: "net-1", ProxyServerID: "px-eu",
		NetworkAuthMode: "offline", Properties: map[string]string{"online-mode": "false"},
	}
	if err := writeBackendNetworkConfig(member, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	if err := writeBackendNetworkConfig(detachedFrom(member), Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}
	props := mustReadFile(t, filepath.Join(dataDir, "server.properties"))
	if !strings.Contains(props, "online-mode=false") {
		t.Fatalf("the owner's own stored false must be what comes back:\n%s", props)
	}
}

// The unwire is gated on OUR marker and nothing else. A server that was never
// a network member — including one whose owner hand-wired Velocity themselves,
// which is exactly what owners did before this arc — must come out of a render
// with both files untouched, down to the mtime. Otherwise the reverse
// operation becomes a second way to trample files disambiguation rule 3 says
// are not ours.
func TestDetachTouchesNothingOnAServerWeNeverWired(t *testing.T) {
	root, dataDir := setUpNetworkFixture(t)
	path := filepath.Join(dataDir, "config", "paper-global.yml")
	before := "proxies:\n  velocity:\n    enabled: true\n    online-mode: true\n    secret: owners-own-secret\n"
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	propsPath := filepath.Join(dataDir, "server.properties")
	propsBefore := "online-mode=false\n"
	if err := os.WriteFile(propsPath, []byte(propsBefore), 0o644); err != nil {
		t.Fatal(err)
	}
	yamlMod, propsMod := mustModTime(t, path), mustModTime(t, propsPath)

	solo := store.Server{ID: "b1", Type: "PAPER", Properties: map[string]string{"online-mode": "true"}}
	if err := writeBackendNetworkConfig(solo, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}

	if got := mustReadFile(t, path); got != before {
		t.Fatalf("a hand-wired file that carries none of our markers is not ours to unwire:\n%s", got)
	}
	if got := mustReadFile(t, propsPath); got != propsBefore {
		t.Fatalf("online-mode on a server that was never a member is the owner's own setting:\n%s", got)
	}
	if mustModTime(t, path) != yamlMod || mustModTime(t, propsPath) != propsMod {
		t.Fatal("no-op render must not rewrite either file")
	}
}

// The proxy half of the same reverse operation. A network delete detaches its
// proxies too (store.DeleteNetworkCascade -> DetachAllFromNetwork clears
// network_id on EVERY attached server, proxies included), so a proxy left
// carrying a managed [servers] block routing to backends it no longer serves
// is reachable through the panel's own delete-network dialog.
func TestDetachedProxyLosesItsManagedServersBlock(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	if err := os.WriteFile(path, proxyLiveFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	proxy := store.Server{
		ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1", NetworkAuthMode: "offline",
		NetworkMembers:         []store.NetworkMember{{Name: "b1", Port: 30001}},
		NetworkMembersComplete: true,
	}
	if err := writeProxyNetworkConfig(proxy, dataDir); err != nil {
		t.Fatalf("attach render: %v", err)
	}
	if wired := mustReadFile(t, path); !strings.Contains(wired, `b1 = "172.17.0.1:30001"`) {
		t.Fatalf("precondition: the attach render did not write the managed block:\n%s", wired)
	}

	if err := writeProxyNetworkConfig(detachedFrom(proxy), dataDir); err != nil {
		t.Fatalf("detach render: %v", err)
	}

	got := mustReadFile(t, path)
	decodeTOMLOrFail(t, got)
	if strings.Contains(got, networkConfigBeginMarker) || strings.Contains(got, networkConfigEndMarker) {
		t.Fatalf("managed markers survived the detach:\n%s", got)
	}
	if strings.Contains(got, `b1 = "172.17.0.1:30001"`) {
		t.Fatalf("the detached proxy still routes to a backend it no longer serves:\n%s", got)
	}
	if !strings.Contains(got, "online-mode = true") {
		t.Fatalf("a proxy out of every network must go back to Velocity's own default online-mode, not keep the network's offline setting:\n%s", got)
	}
	if !strings.Contains(got, `player-info-forwarding-mode = "none"`) {
		t.Fatalf("modern forwarding is the network's wiring, and the network is gone:\n%s", got)
	}
	// Foreign [servers] entries were never ours (design §3.3b).
	for _, stock := range []string{"lobby", "factions", "minigames"} {
		if !strings.Contains(got, stock+" =") {
			t.Fatalf("stock entry %q was not ours to remove:\n%s", stock, got)
		}
	}
}

// The same ownership gate on the proxy side: a VELOCITY server that never
// joined a network keeps its velocity.toml exactly as its owner left it,
// including a forwarding mode they set themselves.
func TestDetachTouchesNothingOnAProxyWeNeverWired(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "velocity.toml")
	before := proxyLiveFixture(t)
	if err := os.WriteFile(path, before, 0o644); err != nil {
		t.Fatal(err)
	}
	mod := mustModTime(t, path)

	solo := store.Server{ID: "px-eu", Type: "VELOCITY"}
	if err := writeProxyNetworkConfig(solo, dataDir); err != nil {
		t.Fatalf("render: %v", err)
	}
	if got := mustReadFile(t, path); got != string(before) {
		t.Fatalf("a proxy that was never in a network carries none of our markers and is not ours to rewrite:\n%s", got)
	}
	if mustModTime(t, path) != mod {
		t.Fatal("no-op render must not rewrite the file")
	}
}

// Repeated wakes of a detached server must converge, not keep rewriting: the
// unwire runs on every pre-start step for as long as the server stays out of a
// network, and a second pass has nothing left to do.
func TestDetachRenderIsIdempotent(t *testing.T) {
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
	detached := detachedFrom(member)
	if err := writeBackendNetworkConfig(detached, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("first detach render: %v", err)
	}
	first := mustReadFile(t, path)
	firstProps := mustReadFile(t, filepath.Join(dataDir, "server.properties"))
	yamlMod := mustModTime(t, path)
	propsMod := mustModTime(t, filepath.Join(dataDir, "server.properties"))

	if err := writeBackendNetworkConfig(detached, Config{DataRoot: root}, dataDir); err != nil {
		t.Fatalf("second detach render: %v", err)
	}
	if got := mustReadFile(t, path); got != first {
		t.Fatalf("second unwire changed the file:\n--- first ---\n%s\n--- second ---\n%s", first, got)
	}
	if got := mustReadFile(t, filepath.Join(dataDir, "server.properties")); got != firstProps {
		t.Fatalf("second unwire changed server.properties:\n%s", got)
	}
	if mustModTime(t, path) != yamlMod || mustModTime(t, filepath.Join(dataDir, "server.properties")) != propsMod {
		t.Fatal("a converged unwire must skip the write entirely, not rewrite identical bytes")
	}
}
