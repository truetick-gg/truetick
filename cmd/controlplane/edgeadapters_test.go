package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/edgesvc"
	"mchost/internal/lifecycle"
	"mchost/internal/servericon"
	"mchost/internal/store"
)

// TestProxyHeaderWanted pins the single gate that decides whether BOTH the
// readiness probe and the edge emit a PROXY v2 header to a backend. It must be
// driven only by the node's toBackend flag (so the edge config can't diverge)
// AND the backend being a Paper-family core (Paper/Purpur/vanilla, not modpack).
func TestProxyHeaderWanted(t *testing.T) {
	paper := store.Server{Type: "PAPER"}
	purpur := store.Server{Type: "PURPUR"}
	vanilla := store.Server{Type: ""} // empty = Paper default
	fabric := store.Server{Type: "FABRIC"}
	forge := store.Server{Type: "FORGE"}
	modpackPaper := store.Server{Type: "PAPER", ModpackPlatform: "MODRINTH"}

	// toBackend OFF (dormant): never, regardless of type.
	for _, s := range []store.Server{paper, purpur, vanilla, fabric, forge, modpackPaper} {
		if proxyHeaderWanted(false, s, "1.21.11") {
			t.Fatalf("toBackend=false must never want a header (type=%q modpack=%q)", s.Type, s.ModpackPlatform)
		}
	}

	// toBackend ON: only non-modpack Paper-family.
	wantTrue := []store.Server{paper, purpur, vanilla}
	for _, s := range wantTrue {
		if !proxyHeaderWanted(true, s, "1.21.11") {
			t.Fatalf("toBackend=true + Paper-family must want a header (type=%q)", s.Type)
		}
	}
	wantFalse := []store.Server{fabric, forge, modpackPaper}
	for _, s := range wantFalse {
		if proxyHeaderWanted(true, s, "1.21.11") {
			t.Fatalf("toBackend=true but non-Paper/modpack must NOT want a header (type=%q modpack=%q)", s.Type, s.ModpackPlatform)
		}
	}
}

// TestWakeJoinBlocked pins the single decision point shared by BOTH the
// control (main.go) and agent (agent.go) edge adapters: whether a player join
// must NOT wake this server. Blocked only when wake_on_join is off AND the
// server isn't already up or coming up.
func TestWakeJoinBlocked(t *testing.T) {
	cases := []struct {
		name string
		on   bool
		st   lifecycle.State
		want bool
	}{
		{"wake on, hibernated → allowed", true, lifecycle.StateHibernated, false},
		{"wake off, hibernated → blocked", false, lifecycle.StateHibernated, true},
		{"wake off, start_failed → blocked", false, lifecycle.StateStartFailed, true},
		{"wake off, stopping → blocked (reviving a stopping server IS a wake)", false, lifecycle.StateStopping, true},
		{"wake off, running → allowed (join to a manually started server)", false, lifecycle.StateRunning, false},
		{"wake off, starting → allowed (owner pressed Start; players join during boot)", false, lifecycle.StateStarting, false},
	}
	for _, c := range cases {
		if got := wakeJoinBlocked(c.on, c.st); got != c.want {
			t.Errorf("%s: wakeJoinBlocked(%v, %v) = %v, want %v", c.name, c.on, c.st, got, c.want)
		}
	}
}

// TestLimboCapable pins the node-side computation of whether a backend can
// host a limbo wait: paper-family/vanilla core AND MC >= 1.20.5 (the version
// floor where the server accepts the post-wake Transfer packet). Fail-closed
// on unknown types/versions.
func TestLimboCapable(t *testing.T) {
	cases := []struct {
		typ, ver string
		want     bool
	}{
		{"PAPER", "1.21.4", true}, {"PURPUR", "1.20.6", true},
		{"VANILLA", "LATEST", true}, {"paper", "1.20.5", true},
		{"PAPER", "1.20.4", false}, {"FORGE", "1.21.4", false},
		{"FABRIC", "1.21.4", false}, {"NEOFORGE", "LATEST", false},
		{"", "1.21.4", false}, {"PAPER", "weird", false},
	}
	for _, c := range cases {
		if got := limboCapable(c.typ, c.ver); got != c.want {
			t.Errorf("limboCapable(%q,%q)=%v want %v", c.typ, c.ver, got, c.want)
		}
	}
}

// TestNetworkPortBindingsForNode pins the control-node EdgeService adapter's
// filter for NetworkPortBindings: only THIS node's own servers (matching
// nodeID) with an allocated network_port (>0) — mirrors the node-scoping
// used by the "running" RCON-scrape closure and serversOnNode in main.go for
// the same reason (a remote-node server's edge port is bound on its own
// node's edge process, not this one).
func TestNetworkPortBindingsForNode(t *testing.T) {
	servers := []store.Server{
		{ID: "a", NodeID: "na-1", NetworkPort: 31000},
		{ID: "b", NodeID: "na-1", NetworkPort: 0},     // not attached: must be skipped
		{ID: "c", NodeID: "eu-1", NetworkPort: 31000}, // other node: must be skipped
		{ID: "d", NodeID: "na-1", NetworkPort: 31002},
	}
	got := networkPortBindingsForNode(servers, "na-1")
	want := map[int]string{31000: "a", 31002: "d"}
	if len(got) != len(want) {
		t.Fatalf("networkPortBindingsForNode = %+v, want %d entries matching %+v", got, len(want), want)
	}
	for _, b := range got {
		if want[b.Port] != b.ServerID {
			t.Errorf("port %d -> %q, want %q", b.Port, b.ServerID, want[b.Port])
		}
	}
}

// TestNetworkPortBindingsForNodeEmitsExternalPublic proves the control-node
// EdgeService adapter also emits a binding for a server's allocated
// external_backend_port (external-backend-port work, phase 2), marked
// Public:true — this is the control-node half of the two-path invariant: an
// agent-node's own AgentStore.NetworkPortBindings already does this (Task 2);
// this is the mirror for servers whose home node IS the control node.
func TestNetworkPortBindingsForNodeEmitsExternalPublic(t *testing.T) {
	servers := []store.Server{
		{ID: "eb", NodeID: "eu-1", ExternalBackendPort: 33000},
		{ID: "net", NodeID: "eu-1", NetworkPort: 32300},
	}
	got := networkPortBindingsForNode(servers, "eu-1")
	var ext *edgesvc.PortBinding
	for i := range got {
		if got[i].ServerID == "eb" {
			ext = &got[i]
		}
	}
	if ext == nil {
		t.Fatal("external backend port not emitted")
	}
	if ext.Port != 33000 || !ext.Public {
		t.Fatalf("want {33000, Public:true}, got %+v", *ext)
	}
}

// TestNetworkPortBindingsForNodeEmptyNodeID proves nodeID=="" (single-node/dev
// config with no NodeID set) does NOT filter — matches the same "" == no
// filter convention used by serversOnNode/running elsewhere in main.go.
func TestNetworkPortBindingsForNodeEmptyNodeID(t *testing.T) {
	servers := []store.Server{
		{ID: "a", NodeID: "na-1", NetworkPort: 31000},
		{ID: "b", NodeID: "eu-1", NetworkPort: 31001},
	}
	got := networkPortBindingsForNode(servers, "")
	if len(got) != 2 {
		t.Fatalf("networkPortBindingsForNode(_, \"\") = %+v, want both entries (no node filter)", got)
	}
}

// TestNetworkPortBindingsForNodeReturnType pins the return element type as
// edgesvc.PortBinding — the shape the EdgeService adapter's
// networkPortBindings closure must hand back unchanged.
func TestNetworkPortBindingsForNodeReturnType(t *testing.T) {
	var _ []edgesvc.PortBinding = networkPortBindingsForNode(nil, "na-1")
}

// TestNetworkMemberForwardingSecret pins the SINGLE decision point shared by
// both the control (main.go) and agent (agent.go) EdgeService adapters for
// reading a network-member backend's forwarding secret (server-networks
// phase 1c) — do not fork this logic (region-less-hostnames class of bug).
func TestNetworkMemberForwardingSecret(t *testing.T) {
	dataRoot := t.TempDir()
	proxyID := "proxy-1"
	if err := os.MkdirAll(filepath.Join(dataRoot, proxyID), 0o755); err != nil {
		t.Fatal(err)
	}
	secret := "aBcDeFgHiJkLmNoPqRsTuVwXyZ012345"
	if err := os.WriteFile(filepath.Join(dataRoot, proxyID, "forwarding.secret"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("wireSecret true + valid proxyID reads the file", func(t *testing.T) {
		got := networkMemberForwardingSecret(true, dataRoot, proxyID)
		if string(got) != secret {
			t.Fatalf("got %q, want %q", got, secret)
		}
	})
	t.Run("wireSecret false never reads, even with a valid proxyID", func(t *testing.T) {
		if got := networkMemberForwardingSecret(false, dataRoot, proxyID); got != nil {
			t.Fatalf("got %q, want nil (hostname path must never carry a secret)", got)
		}
	})
	t.Run("empty proxyID (not a network member / unresolved) is nil", func(t *testing.T) {
		if got := networkMemberForwardingSecret(true, dataRoot, ""); got != nil {
			t.Fatalf("got %q, want nil", got)
		}
	})
	t.Run("proxyID with no secret file on disk is nil, not an error", func(t *testing.T) {
		if got := networkMemberForwardingSecret(true, dataRoot, "no-such-proxy"); got != nil {
			t.Fatalf("got %q, want nil (fail-open on read error)", got)
		}
	})
}

// A Paper build older than 1.19 has no config/paper-global.yml, so the ADR-0023
// patch is a silent no-op and the backend never speaks proxy-protocol. Telling
// the edge and the readiness probe otherwise is not a degradation, it is a total
// failure: the server answers a plain status ping in full and drops every
// PROXY-prefixed connection, so the 4m readiness gate can never pass. Measured
// on tealsmp (PAPER 1.8.8, flat plan) 2026-08-26 — ~3h of failed boots.
func TestProxyHeaderWantedVersionGate(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"1.8.8", false},
		{"1.12.2", false},
		{"1.16.5", false},
		{"1.18.2", false},
		{"1.19", true},
		{"1.19.4", true},
		{"1.20.6", true},
		{"1.21.11", true},
		{"26.2", true}, // CalVer builds are newer, not older
		{"LATEST", true},
	}
	for _, c := range cases {
		s := store.Server{Type: "PAPER", Version: c.version}
		if got := proxyHeaderWanted(true, s, "1.21.11"); got != c.want {
			t.Errorf("proxyHeaderWanted(true, PAPER %s) = %v, want %v", c.version, got, c.want)
		}
	}
}

func TestSleepFavicon(t *testing.T) {
	icon, err := os.ReadFile(filepath.Join("..", "..", "internal", "servericon", "testdata", "ok-64.png"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "s1", servericon.FileName), icon, 0o644); err != nil {
		t.Fatal(err)
	}
	icons := servericon.NewLoader()

	if got := sleepFavicon(icons, root, "eu-4", "eu-4", "s1", false); !bytes.Equal(got, icon) {
		t.Fatalf("asleep on this node: want the on-disk icon, got %d bytes", len(got))
	}
	if got := sleepFavicon(icons, root, "eu-4", "eu-4", "s1", true); got != nil {
		t.Fatal("running: the ping goes to Paper, no icon from the node")
	}
	if got := sleepFavicon(icons, root, "eu-4", "eu-3", "s1", false); got != nil {
		t.Fatal("data on another node: a leftover directory must not speak for it")
	}
	if got := sleepFavicon(nil, root, "eu-4", "eu-4", "s1", false); got != nil {
		t.Fatal("nil loader must be a no-op")
	}
	if got := sleepFavicon(icons, root, "eu-4", "eu-4", "no-such", false); got != nil {
		t.Fatal("no file: no icon")
	}
}

// An empty srv.Version means "boot the node's defaultVersion" (provision's
// serverVersion). The emit/probe gate must resolve it the same way or it
// disagrees with the patch-writing gate on exactly the servers this gate exists
// for — and a disagreement here is a dead backend, not a lost client IP.
func TestProxyHeaderWantedResolvesNodeDefaultVersion(t *testing.T) {
	s := store.Server{Type: "PAPER"} // no explicit version
	if proxyHeaderWanted(true, s, "1.8.8") {
		t.Error("empty version must resolve to node default 1.8.8 and refuse the header")
	}
	if !proxyHeaderWanted(true, s, "1.21.11") {
		t.Error("empty version must resolve to node default 1.21.11 and allow the header")
	}
	// An explicit version always wins over the node default, both directions.
	if proxyHeaderWanted(true, store.Server{Type: "PAPER", Version: "1.8.8"}, "1.21.11") {
		t.Error("explicit 1.8.8 must refuse the header even under a modern node default")
	}
	if !proxyHeaderWanted(true, store.Server{Type: "PAPER", Version: "1.21.11"}, "1.8.8") {
		t.Error("explicit 1.21.11 must allow the header even under an old node default")
	}
}
