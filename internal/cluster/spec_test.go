package cluster

import (
	"bytes"
	"log"
	"slices"
	"strings"
	"time"

	"testing"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/store"
)

func TestSpecRoundTrip(t *testing.T) {
	s := store.Server{
		ID:         "s1",
		Hostname:   "h",
		Container:  "mc_s1",
		AccountID:  "a",
		RamMB:      2048,
		Type:       "PAPER",
		Version:    "1.21",
		Motd:       "hi",
		Plan:       "metered",
		WakeOnJoin: false,
	}
	got := StoreFromSpec(SpecFromStore(s))
	if got.ID != s.ID || got.RamMB != s.RamMB || got.Type != s.Type || got.Motd != s.Motd {
		t.Fatalf("round-trip mismatch: %+v vs %+v", got, s)
	}
	if got.WakeOnJoin != s.WakeOnJoin {
		t.Fatalf("WakeOnJoin: got %v want %v", got.WakeOnJoin, s.WakeOnJoin)
	}
}

// TestSpecRoundTripAddr verifies that the runtime Addr is preserved across the
// SpecFromStore → StoreFromSpec round-trip. This is the F1 regression test:
// without the fix, StoreFromSpec drops the Addr so a restarted DB-less agent
// always rehydrates with Addr="" causing wake-readiness timeouts.
func TestSpecRoundTripAddr(t *testing.T) {
	s := store.Server{
		ID:        "srv-addr",
		Hostname:  "srv.eu.truetick.gg",
		Container: "mc_srv-addr",
		AccountID: "acct-1",
		RamMB:     4096,
		Addr:      "127.0.0.1:25700",
	}
	// SpecFromStore must carry the addr.
	spec := SpecFromStore(s)
	if spec.Addr != s.Addr {
		t.Errorf("SpecFromStore: Addr = %q, want %q", spec.Addr, s.Addr)
	}
	// StoreFromSpec must restore it.
	got := StoreFromSpec(spec)
	if got.Addr != s.Addr {
		t.Errorf("StoreFromSpec round-trip: Addr = %q, want %q", got.Addr, s.Addr)
	}
}

// TestSpecRoundTripNodeID verifies the server's NodeID survives the
// SpecFromStore → StoreFromSpec round-trip. Regression test for the EU-capacity
// bug: without node_id in the spec, a DB-less agent rehydrates every server with
// NodeID="", so controller.CapacitySnapshot's RunningAllocationForNode(cfg.NodeID)
// filters them all out and the agent always reports 0 cores/RAM/active — an
// anti-oversell hole and a wrong admin capacity display.
func TestSpecRoundTripNodeID(t *testing.T) {
	s := store.Server{
		ID:        "srv-node",
		Hostname:  "srv.eu.truetick.gg",
		Container: "mc_srv-node",
		AccountID: "acct-1",
		RamMB:     16384,
		NodeID:    "eu-1",
	}
	if spec := SpecFromStore(s); spec.NodeId != s.NodeID {
		t.Errorf("SpecFromStore: NodeId = %q, want %q", spec.NodeId, s.NodeID)
	}
	if got := StoreFromSpec(SpecFromStore(s)); got.NodeID != s.NodeID {
		t.Errorf("round-trip: NodeID = %q, want %q", got.NodeID, s.NodeID)
	}
}

func TestSpecRoundTripAllFields(t *testing.T) {
	s := store.Server{
		ID:                 "srv-123",
		Hostname:           "myserver.na.truetick.gg",
		Container:          "mc_srv-123",
		AccountID:          "acct-abc",
		RamMB:              4096,
		Type:               "FABRIC",
		Version:            "1.20.4",
		ModpackPlatform:    "MODRINTH",
		ModpackRef:         "create-fabric",
		ModpackVersion:     "0.5.1",
		Plan:               "flat",
		Motd:               "Welcome!",
		Properties:         map[string]string{"max-players": "20"},
		IdleTimeoutMinutes: 30,
		NodeID:             "na-1",
		SftpEnabled:        true,
		SftpPasswordHash:   "$argon2id$v=19$m=65536,t=2,p=1$AAAA$BBBB",
		PerfPreset:         "v1",
		WakeOnJoin:         false,
	}
	got := StoreFromSpec(SpecFromStore(s))
	if got.ID != s.ID {
		t.Errorf("ID: got %q want %q", got.ID, s.ID)
	}
	if got.Hostname != s.Hostname {
		t.Errorf("Hostname: got %q want %q", got.Hostname, s.Hostname)
	}
	if got.Container != s.Container {
		t.Errorf("Container: got %q want %q", got.Container, s.Container)
	}
	if got.AccountID != s.AccountID {
		t.Errorf("AccountID: got %q want %q", got.AccountID, s.AccountID)
	}
	if got.RamMB != s.RamMB {
		t.Errorf("RamMB: got %d want %d", got.RamMB, s.RamMB)
	}
	if got.Type != s.Type {
		t.Errorf("Type: got %q want %q", got.Type, s.Type)
	}
	if got.Version != s.Version {
		t.Errorf("Version: got %q want %q", got.Version, s.Version)
	}
	if got.ModpackPlatform != s.ModpackPlatform {
		t.Errorf("ModpackPlatform: got %q want %q", got.ModpackPlatform, s.ModpackPlatform)
	}
	if got.ModpackRef != s.ModpackRef {
		t.Errorf("ModpackRef: got %q want %q", got.ModpackRef, s.ModpackRef)
	}
	if got.ModpackVersion != s.ModpackVersion {
		t.Errorf("ModpackVersion: got %q want %q", got.ModpackVersion, s.ModpackVersion)
	}
	if got.Plan != s.Plan {
		t.Errorf("Plan: got %q want %q", got.Plan, s.Plan)
	}
	if got.Motd != s.Motd {
		t.Errorf("Motd: got %q want %q", got.Motd, s.Motd)
	}
	if got.IdleTimeoutMinutes != s.IdleTimeoutMinutes {
		t.Errorf("IdleTimeoutMinutes: got %d want %d", got.IdleTimeoutMinutes, s.IdleTimeoutMinutes)
	}
	if got.Properties["max-players"] != "20" {
		t.Errorf("Properties: got %v want max-players=20", got.Properties)
	}
	if got.NodeID != s.NodeID {
		t.Errorf("NodeID: got %q want %q", got.NodeID, s.NodeID)
	}
	if got.SftpEnabled != s.SftpEnabled || got.SftpPasswordHash != s.SftpPasswordHash {
		t.Fatalf("sftp fields lost in round-trip: %+v", got)
	}
	if got.PerfPreset != "v1" {
		t.Fatalf("PerfPreset = %q, want v1 (must ride ServerSpec so agent nodes seed + set JVM flags)", got.PerfPreset)
	}
	if got.WakeOnJoin != false {
		t.Fatalf("WakeOnJoin = %v, want false", got.WakeOnJoin)
	}
}

func TestSpecRoundTripPortsAndMods(t *testing.T) {
	in := store.Server{
		ID: "s1", Hostname: "h", Container: "mc_s1", Addr: "127.0.0.1:25601", NodeID: "eu-1",
		Ports: []store.ServerPort{{ServerID: "s1", Slot: 0, Proto: "udp", ContainerPort: 19132, Label: "Geyser"}},
		Mods:  []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "geyser", Name: "Geyser"}},
	}
	out := StoreFromSpec(SpecFromStore(in))
	if len(out.Ports) != 1 || out.Ports[0].ContainerPort != 19132 || out.Ports[0].Proto != "udp" {
		t.Fatalf("ports round-trip wrong: %+v", out.Ports)
	}
	if len(out.Mods) != 1 || out.Mods[0].ProjectID != "geyser" || out.Mods[0].Source != "modrinth" {
		t.Fatalf("mods round-trip wrong: %+v", out.Mods)
	}
}

// An older control that predates wake_on_join sends a spec without the field
// (proto3 zero = false). The agent MUST read that as wake allowed — otherwise
// a rolling deploy would silently disable wake for every EU server.
func TestStoreFromSpecDefaultsWakeOnJoinTrue(t *testing.T) {
	spec := &clusterv1.ServerSpec{Id: "s1"}
	got := StoreFromSpec(spec)
	if !got.WakeOnJoin {
		t.Fatal("empty spec must decode as WakeOnJoin=true (old-control compat)")
	}
}

func TestWakeOnJoinInvertedOnWire(t *testing.T) {
	spec := SpecFromStore(store.Server{ID: "s1", WakeOnJoin: false})
	if !spec.WakeOnJoinDisabled {
		t.Fatal("WakeOnJoin=false must encode as WakeOnJoinDisabled=true")
	}
	if got := StoreFromSpec(spec); got.WakeOnJoin {
		t.Fatal("roundtrip must preserve WakeOnJoin=false")
	}
}

// TestSpecRoundTripBakedAt verifies baked_at survives the round-trip.
// Regression test for the 2026-07-12 EU bake-churn incident: the spec did not
// carry baked_at, so every WatchServers PUT reset the agent's Baked flag to
// false and BakeNext re-baked every hibernated server after each agent restart
// and after every spec delta (user-visible running/hibernated flapping, meter
// ticks landing on system bakes).
func TestSpecRoundTripBakedAt(t *testing.T) {
	baked := time.Unix(1783891728, 0).UTC()
	s := store.Server{
		ID:        "srv-baked",
		Hostname:  "srv.eu.truetick.gg",
		Container: "mc_srv-baked",
		AccountID: "acct-1",
		RamMB:     4096,
		BakedAt:   &baked,
	}
	spec := SpecFromStore(s)
	if spec.BakedAtUnix != baked.Unix() {
		t.Errorf("SpecFromStore: BakedAtUnix = %d, want %d", spec.BakedAtUnix, baked.Unix())
	}
	got := StoreFromSpec(spec)
	if got.BakedAt == nil || !got.BakedAt.Equal(baked) {
		t.Errorf("StoreFromSpec round-trip: BakedAt = %v, want %v", got.BakedAt, baked)
	}
}

// A server that was never baked (nil BakedAt) must stay unbaked across the
// round-trip, and a spec from an older control (baked_at_unix absent = 0)
// must map to nil — today's behavior.
func TestSpecRoundTripBakedAtNil(t *testing.T) {
	s := store.Server{ID: "fresh", Container: "mc_fresh"}
	spec := SpecFromStore(s)
	if spec.BakedAtUnix != 0 {
		t.Errorf("SpecFromStore: BakedAtUnix = %d for nil BakedAt, want 0", spec.BakedAtUnix)
	}
	if got := StoreFromSpec(spec); got.BakedAt != nil {
		t.Errorf("StoreFromSpec: BakedAt = %v for zero wire field, want nil", got.BakedAt)
	}
}

// TestSpecRoundTripHostnameAliases: the agent is DB-less, so aliases only reach
// it through the spec wire (2026-07-16 incident: they did not, and every legacy
// address broke on agent nodes).
func TestSpecRoundTripHostnameAliases(t *testing.T) {
	s := store.Server{
		ID:              "s1",
		Hostname:        "s1.truetick.gg",
		HostnameAliases: []string{"s1.eu.truetick.gg"},
		Container:       "mc_s1",
		AccountID:       "a",
		RamMB:           2048,
	}
	got := StoreFromSpec(SpecFromStore(s))
	if len(got.HostnameAliases) != 1 || got.HostnameAliases[0] != "s1.eu.truetick.gg" {
		t.Fatalf("HostnameAliases round-trip: got %+v, want [s1.eu.truetick.gg]", got.HostnameAliases)
	}
}

// The wire carries verified custom domains inside hostname_aliases, which is
// how they reach agent nodes without a proto change.
func TestSpecFromStoreCarriesCustomDomains(t *testing.T) {
	spec := SpecFromStore(store.Server{
		ID:              "oaksmp",
		Hostname:        "oaksmp.truetick.gg",
		HostnameAliases: []string{"oaksmp.eu4.truetick.gg"},
		CustomDomains:   []string{"oaksmp.example"},
	})
	got := spec.GetHostnameAliases()
	if !slices.Contains(got, "oaksmp.example") {
		t.Fatalf("hostname_aliases = %v, want it to contain oaksmp.example", got)
	}
	if !slices.Contains(got, "oaksmp.eu4.truetick.gg") {
		t.Fatalf("hostname_aliases = %v, lost the legacy alias", got)
	}
}

// TestSpecFromStoreDoesNotMutateInputAliases checks that srv.HostnameAliases
// still reads back as [oaksmp.eu4.truetick.gg] after the call - a
// shape/regression guard (e.g. against an implementation that sorts, reverses,
// or otherwise edits the caller's visible elements in place), NOT a proof that
// SpecFromStore avoids the aliasing bug the merge must guard against.
// SpecFromStore takes store.Server BY VALUE, so srv here is the caller's own
// copy: its slice header (len) lives in this test's stack frame and cannot be
// changed by anything the callee does to ITS copy of that header, and a naive
// append(s.HostnameAliases, s.CustomDomains...) only ever writes at index
// len(s.HostnameAliases) and beyond - never at index 0..len-1, which is all
// this test inspects. So this assertion passes unconditionally, for every
// implementation, correct or not: it was verified to still pass against a
// naive append(s.HostnameAliases, s.CustomDomains...) swapped in by hand. It
// is kept, named, and left exactly as originally specified, rather than
// deleted, so the next reader who reaches for this pattern sees why it does
// not work. The load-bearing check for "does not mutate the caller's slice" -
// the actual promise HostnameAliases is written back to the database by
// ReconcileDNS, and an append that reuses the backing array would persist a
// customer domain into the hostname_aliases column - is
// TestSpecFromStoreDoesNotWriteIntoSpareCapacity below, which reads through
// the shared backing array instead of through a length-gated slice header.
func TestSpecFromStoreDoesNotMutateInputAliases(t *testing.T) {
	srv := store.Server{
		ID:              "oaksmp",
		Hostname:        "oaksmp.truetick.gg",
		HostnameAliases: []string{"oaksmp.eu4.truetick.gg"},
		CustomDomains:   []string{"oaksmp.example"},
	}
	_ = SpecFromStore(srv)
	if len(srv.HostnameAliases) != 1 || srv.HostnameAliases[0] != "oaksmp.eu4.truetick.gg" {
		t.Fatalf("input mutated: %v", srv.HostnameAliases)
	}
}

// TestSpecFromStoreDoesNotWriteIntoSpareCapacity is the load-bearing check for
// "does not mutate the caller's slice" that TestSpecFromStoreDoesNotMutateInputAliases
// above cannot actually perform. It builds aliases with make([]string, 1, 4) -
// spare capacity beyond its one visible element - which is the ONLY fixture
// shape in which a naive append(s.HostnameAliases, s.CustomDomains...) can
// write in place at all (append with insufficient capacity always reallocates,
// silently making even the naive version safe). The test then reads back
// through the ORIGINAL backing array past the visible length
// (aliases[:cap(aliases)]), which is the only way to observe that write: a
// length-gated read of the caller's own slice (len()/[0], as the test above
// does) can never see it, since the callee's copy of the slice header - and
// any append performed on that copy - never reaches back to change the
// caller's own len. This is exactly the slot ReconcileDNS's own later append
// (internal/api/dnsreconcile.go) would read if it ever re-sliced past len, and
// the reason the helper's doc comment promises "always allocates".
func TestSpecFromStoreDoesNotWriteIntoSpareCapacity(t *testing.T) {
	aliases := make([]string, 1, 4) // len=1, cap=4: room for in-place growth
	aliases[0] = "oaksmp.eu4.truetick.gg"
	srv := store.Server{
		ID:              "oaksmp",
		Hostname:        "oaksmp.truetick.gg",
		HostnameAliases: aliases,
		CustomDomains:   []string{"oaksmp.example"},
	}
	_ = SpecFromStore(srv)
	// Peek past the visible length into the spare capacity via the ORIGINAL
	// backing array: a naive append(s.HostnameAliases, s.CustomDomains...)
	// inside SpecFromStore would have written "oaksmp.example" here without
	// changing len, so len()/index-0 checks alone would never catch it.
	full := aliases[:cap(aliases)]
	for i := 1; i < len(full); i++ {
		if full[i] != "" {
			t.Fatalf("spare capacity at index %d = %q, want empty (helper wrote into the caller's backing array)", i, full[i])
		}
	}
}

func TestSpecRoundTripsBuildUpdateRequestedAt(t *testing.T) {
	at := time.Unix(1_752_700_000, 0).UTC()
	spec := SpecFromStore(store.Server{ID: "s1", BuildUpdateRequestedAt: &at})
	if spec.BuildUpdateRequestedAtUnix != at.Unix() {
		t.Fatalf("wire = %d, want %d", spec.BuildUpdateRequestedAtUnix, at.Unix())
	}
	back := StoreFromSpec(spec)
	if back.BuildUpdateRequestedAt == nil || !back.BuildUpdateRequestedAt.Equal(at) {
		t.Fatalf("round trip = %v, want %v", back.BuildUpdateRequestedAt, at)
	}
}

// An older control-plane that predates the field sends 0. That must read as
// "no update requested" — i.e. the safe, network-free boot — not as epoch.
func TestSpecZeroBuildUpdateMeansNoRequest(t *testing.T) {
	if got := StoreFromSpec(&clusterv1.ServerSpec{Id: "s1"}); got.BuildUpdateRequestedAt != nil {
		t.Fatalf("want nil, got %v", got.BuildUpdateRequestedAt)
	}
}

// TestSpecRoundTripNetworkFields verifies NetworkID/PublicJoinDisabled
// (ADR-0050, task 6) survive the SpecFromStore → StoreFromSpec round-trip.
// The agent is DB-less and rehydrates purely from WatchServers PUT events
// (cmd/controlplane/agent.go: a.Put(cluster.StoreFromSpec(ev.Spec))), so
// without these two fields on the wire, every agent-node restart would
// silently drop network membership and re-expose a private backend's public
// hostname — the region-less-hostnames incident class (2026-07-16), applied
// to a different pair of fields.
func TestSpecRoundTripNetworkFields(t *testing.T) {
	s := store.Server{
		ID:                 "srv-net",
		Hostname:           "srv.eu.truetick.gg",
		Container:          "mc_srv-net",
		AccountID:          "acct-1",
		RamMB:              4096,
		NetworkID:          "net-abc123",
		PublicJoinDisabled: true,
	}
	spec := SpecFromStore(s)
	if spec.NetworkId != s.NetworkID {
		t.Errorf("SpecFromStore: NetworkId = %q, want %q", spec.NetworkId, s.NetworkID)
	}
	if !spec.PublicJoinDisabled {
		t.Error("SpecFromStore: PublicJoinDisabled = false, want true")
	}
	got := StoreFromSpec(spec)
	if got.NetworkID != s.NetworkID {
		t.Errorf("StoreFromSpec round-trip: NetworkID = %q, want %q", got.NetworkID, s.NetworkID)
	}
	if !got.PublicJoinDisabled {
		t.Error("StoreFromSpec round-trip: PublicJoinDisabled = false, want true")
	}
}

// A server that has never been attached to a network must round-trip as
// unnetworked — the zero value on both sides, including an older control that
// predates the fields (sends nothing on the wire).
func TestSpecRoundTripNetworkFieldsZeroValue(t *testing.T) {
	got := StoreFromSpec(&clusterv1.ServerSpec{Id: "s1"})
	if got.NetworkID != "" {
		t.Errorf("NetworkID = %q, want \"\"", got.NetworkID)
	}
	if got.PublicJoinDisabled {
		t.Error("PublicJoinDisabled = true, want false")
	}
}

// TestSpecRoundTripNetworkPort verifies NetworkPort (task-3, ADR-0050 phase
// 1b) survives the SpecFromStore → StoreFromSpec round-trip, for the same
// DB-less-agent-restart reason TestSpecRoundTripNetworkFields documents for
// NetworkID/PublicJoinDisabled: without it, an agent-node restart would
// silently drop the allocated Velocity edge port from its rehydrated view.
func TestSpecRoundTripNetworkPort(t *testing.T) {
	s := store.Server{
		ID:          "srv-net",
		Hostname:    "srv.eu.truetick.gg",
		Container:   "mc_srv-net",
		AccountID:   "acct-1",
		RamMB:       4096,
		NetworkID:   "net-abc123",
		NetworkPort: 33005,
	}
	spec := SpecFromStore(s)
	if spec.NetworkPort != int32(s.NetworkPort) {
		t.Errorf("SpecFromStore: NetworkPort = %d, want %d", spec.NetworkPort, s.NetworkPort)
	}
	got := StoreFromSpec(spec)
	if got.NetworkPort != s.NetworkPort {
		t.Errorf("StoreFromSpec round-trip: NetworkPort = %d, want %d", got.NetworkPort, s.NetworkPort)
	}
}

// TestSpecRoundTripNetworkProxyID verifies ProxyServerID (server-networks
// phase 1c) survives the SpecFromStore -> StoreFromSpec round-trip via
// ServerSpec.NetworkProxyId, for the same DB-less-agent reason
// TestSpecRoundTripNetworkFields documents for NetworkID/PublicJoinDisabled:
// the agent cannot look up server_networks itself, so control resolves the
// network's proxy id once and stamps it onto the pushed spec — without this
// field the agent would have no way to locate the proxy's local
// forwarding.secret file for a network-member backend.
func TestSpecRoundTripNetworkProxyID(t *testing.T) {
	s := store.Server{
		ID:            "srv-net",
		Hostname:      "srv.eu.truetick.gg",
		Container:     "mc_srv-net",
		AccountID:     "acct-1",
		RamMB:         4096,
		NetworkID:     "net-abc123",
		ProxyServerID: "proxy-xyz",
	}
	spec := SpecFromStore(s)
	if spec.NetworkProxyId != s.ProxyServerID {
		t.Errorf("SpecFromStore: NetworkProxyId = %q, want %q", spec.NetworkProxyId, s.ProxyServerID)
	}
	got := StoreFromSpec(spec)
	if got.ProxyServerID != s.ProxyServerID {
		t.Errorf("StoreFromSpec round-trip: ProxyServerID = %q, want %q", got.ProxyServerID, s.ProxyServerID)
	}
}

// A server that has never had its network's proxy resolved must round-trip
// as empty — the zero value on both sides, including an older control that
// predates the field (sends nothing on the wire).
func TestSpecRoundTripNetworkProxyIDZeroValue(t *testing.T) {
	got := StoreFromSpec(&clusterv1.ServerSpec{Id: "s1"})
	if got.ProxyServerID != "" {
		t.Errorf("ProxyServerID = %q, want \"\"", got.ProxyServerID)
	}
}

// A server with no allocated network port must round-trip as 0, including an
// older control that predates the field (sends nothing on the wire).
func TestSpecRoundTripNetworkPortZeroValue(t *testing.T) {
	got := StoreFromSpec(&clusterv1.ServerSpec{Id: "s1"})
	if got.NetworkPort != 0 {
		t.Errorf("NetworkPort = %d, want 0", got.NetworkPort)
	}
}

func TestSpecRoundTripCarriesBedrockCrossplay(t *testing.T) {
	// An agent node is DB-less: anything BuildEnv needs must ride the spec, or
	// the bundle silently never installs off the control node.
	in := store.Server{ID: "s1", BedrockCrossplay: true}
	out := StoreFromSpec(SpecFromStore(in))
	if !out.BedrockCrossplay {
		t.Fatalf("bedrock_crossplay lost on the spec round-trip")
	}
}

// TestSpecCarriesExternalBackendPort verifies ExternalBackendPort (external
// backend port design, 2026-07-21) survives the SpecFromStore mapping, for
// the same DB-less-agent reason TestSpecRoundTripNetworkPort documents for
// NetworkPort: without it, an agent-node restart would silently drop the
// allocated external-backend port from its rehydrated view.
func TestSpecCarriesExternalBackendPort(t *testing.T) {
	srv := store.Server{ID: "eb", NodeID: "eu-1", ExternalBackendPort: 33000}
	spec := SpecFromStore(srv)
	if spec.ExternalBackendPort != 33000 {
		t.Fatalf("want 33000, got %d", spec.ExternalBackendPort)
	}
}

// TestSpecRoundTripExternalBackendPort verifies the StoreFromSpec inverse:
// this is the leg the real DB-less agent actually exercises
// (cmd/controlplane/agent.go: a.Put(cluster.StoreFromSpec(ev.Spec))), so
// without it the field would map on the control side but never actually
// reach an agent node — the same "half the feature shipped" gap as every
// other spec-borne field's round-trip test in this file guards against.
func TestSpecRoundTripExternalBackendPort(t *testing.T) {
	s := store.Server{ID: "eb", NodeID: "eu-1", ExternalBackendPort: 33000}
	got := StoreFromSpec(SpecFromStore(s))
	if got.ExternalBackendPort != s.ExternalBackendPort {
		t.Errorf("StoreFromSpec round-trip: ExternalBackendPort = %d, want %d", got.ExternalBackendPort, s.ExternalBackendPort)
	}
}

// A server with no allocated external-backend port must round-trip as 0,
// including an older control that predates the field (sends nothing on the
// wire) — same convention as TestSpecRoundTripNetworkPortZeroValue.
func TestSpecRoundTripExternalBackendPortZeroValue(t *testing.T) {
	got := StoreFromSpec(&clusterv1.ServerSpec{Id: "s1"})
	if got.ExternalBackendPort != 0 {
		t.Errorf("ExternalBackendPort = %d, want 0", got.ExternalBackendPort)
	}
}

// TestSpecRoundTripPreservesPerfPresetValue verifies that the performance
// preset stamp survives the SpecFromStore → StoreFromSpec round-trip with
// EXACT value preservation. This is critical because 24 servers out of 30
// live on agent nodes where the decision is made at control and execution
// happens at agent: without PerfPreset on the wire, agent nodes would receive
// a zero value and never apply JVM flags. v2 and v2-jvm differ in their
// effects on writePresetSeed: a lost value breaks the feature for 80% of fleet.
// Regression test for ADR-0056 (tick_count wire round-trip): that field did
// not reach agent nodes, and all tests passed.
func TestSpecRoundTripPreservesPerfPresetValue(t *testing.T) {
	for _, want := range []string{"", "v1", "v2", "v2-jvm"} {
		got := StoreFromSpec(SpecFromStore(store.Server{ID: "s1", PerfPreset: want}))
		if got.PerfPreset != want {
			t.Errorf("PerfPreset round-trip: %q -> %q", want, got.PerfPreset)
		}
	}
}

// A proxy's spec must carry its network's members: the agent renders
// velocity.toml's [servers] from this and nothing else. Round-trip matters
// because a DB-less agent rebuilds store.Server from the spec alone.
func TestSpecRoundTripsNetworkMembers(t *testing.T) {
	srv := store.Server{
		ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1",
		NetworkAuthMode:        "offline",
		NetworkMembers:         []store.NetworkMember{{Name: "survival", Port: 30001}},
		NetworkMembersComplete: true,
	}
	got := StoreFromSpec(SpecFromStore(srv))
	if got.NetworkAuthMode != "offline" {
		t.Fatalf("auth mode = %q, want offline", got.NetworkAuthMode)
	}
	if len(got.NetworkMembers) != 1 || got.NetworkMembers[0].Port != 30001 {
		t.Fatalf("members = %+v, want one member on port 30001", got.NetworkMembers)
	}
	if !got.NetworkMembersComplete {
		t.Fatalf("NetworkMembersComplete = false, want true")
	}
}

// TestSpecRoundTripNetworkMembersZeroValue: an unnetworked server (or a spec
// from an older control that predates these fields) must round-trip as empty
// members + "" auth mode + NOT complete, never a fabricated entry — same
// zero-value convention as TestSpecRoundTripExternalBackendPortZeroValue.
// false (not true) is the correct zero value here: an unset spec never
// proved its (empty) member list was actually built.
func TestSpecRoundTripNetworkMembersZeroValue(t *testing.T) {
	got := StoreFromSpec(&clusterv1.ServerSpec{Id: "s1"})
	if len(got.NetworkMembers) != 0 {
		t.Errorf("NetworkMembers = %+v, want empty", got.NetworkMembers)
	}
	if got.NetworkAuthMode != "" {
		t.Errorf("NetworkAuthMode = %q, want \"\"", got.NetworkAuthMode)
	}
	if got.NetworkMembersComplete {
		t.Errorf("NetworkMembersComplete = true, want false")
	}
}

// TestSpecRoundTripNetworkMembersCompleteFalse: an INCOMPLETE composition
// (control's BackendsOnNode/GetServer lookup failed) must round-trip false —
// review round 1 finding: without this flag "empty" and "couldn't build the
// list" were indistinguishable on the wire, and the agent's velocity.toml
// renderer (a later task) would read an empty [servers] block as "no
// backends", stranding a live proxy's players.
func TestSpecRoundTripNetworkMembersCompleteFalse(t *testing.T) {
	srv := store.Server{ID: "px-eu", Type: "VELOCITY", NetworkID: "net-1", NetworkMembersComplete: false}
	got := StoreFromSpec(SpecFromStore(srv))
	if got.NetworkMembersComplete {
		t.Fatalf("NetworkMembersComplete = true, want false")
	}
}

// The regression this whole branch exists for: a server whose list carries a
// pre-release-only entry must still produce a spec that starts. Before this,
// the entry rode into MODRINTH_PROJECTS and itzg aborted init with exit 2,
// before Java — five times on slatesmp on 2026-08-23.
func TestSpecFromStoreDropsFatalMods(t *testing.T) {
	SetSkipFatalMods(true)
	t.Cleanup(func() { SetSkipFatalMods(false) })

	spec := SpecFromStore(store.Server{
		ID: "s1", Type: "PAPER", Version: "1.21.11",
		Mods: []store.ServerMod{
			{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK},
			{Source: "modrinth", ProjectID: "emotecraft", InstallState: store.ModStatePrereleaseOnly},
			{Source: "upload", ProjectID: "plugins/mine.jar", InstallState: store.ModStateNoBuild},
		},
	})
	var got []string
	for _, m := range spec.Mods {
		got = append(got, m.ProjectId)
	}
	if len(got) != 2 || got[0] != "chunky" || got[1] != "plugins/mine.jar" {
		t.Fatalf("spec mods = %v, want chunky + the upload", got)
	}
}

// The kill switch has to actually switch. This changes what runs on paying
// customers' servers, so turning it off must not need a code change.
func TestSpecFromStoreKeepsFatalModsWhenSkipDisabled(t *testing.T) {
	SetSkipFatalMods(false)
	spec := SpecFromStore(store.Server{
		ID: "s1", Type: "PAPER", Version: "1.21.11",
		Mods: []store.ServerMod{
			{Source: "modrinth", ProjectID: "emotecraft", InstallState: store.ModStatePrereleaseOnly},
		},
	})
	if len(spec.Mods) != 1 {
		t.Fatalf("with the switch off nothing is filtered, got %d", len(spec.Mods))
	}
}

// I1 (review round 1): the drop must leave a trace, or nobody can answer "did
// we drop anything from that boot, and what?" — the only other record is a
// Discord alert fired when the verdict was EARNED, possibly weeks earlier,
// possibly suppressed as a fatal->fatal repeat, possibly never sent because a
// blast-radius gate abandoned that batch. One line: server id, count, project
// ids — no account/customer PII.
func TestSpecFromStoreLogsWhatItDropped(t *testing.T) {
	SetSkipFatalMods(true)
	t.Cleanup(func() { SetSkipFatalMods(false) })

	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })

	SpecFromStore(store.Server{
		ID: "s1", Type: "PAPER", Version: "1.21.11",
		Mods: []store.ServerMod{
			{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK},
			{Source: "modrinth", ProjectID: "emotecraft", InstallState: store.ModStatePrereleaseOnly},
		},
	})

	line := logs.String()
	if !strings.Contains(line, "s1") {
		t.Errorf("log must name the server, got %q", line)
	}
	if !strings.Contains(line, "1") {
		t.Errorf("log must state the count dropped, got %q", line)
	}
	if !strings.Contains(line, "emotecraft") {
		t.Errorf("log must name the dropped project id, got %q", line)
	}
	if strings.Contains(line, "chunky") {
		t.Errorf("log must not name a mod that was KEPT, got %q", line)
	}
}

// Nothing dropped must not log a line at all — a per-server log line on every
// boot for the overwhelming common case (nothing fatal) would drown the
// signal the line above exists to provide.
func TestSpecFromStoreLogsNothingWhenNothingDropped(t *testing.T) {
	SetSkipFatalMods(true)
	t.Cleanup(func() { SetSkipFatalMods(false) })

	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })

	SpecFromStore(store.Server{
		ID: "s1", Type: "PAPER", Version: "1.21.11",
		Mods: []store.ServerMod{{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK}},
	})

	if logs.Len() != 0 {
		t.Errorf("expected no log line when nothing was dropped, got %q", logs.String())
	}
}

// SkipFatalModsEnabled is the read side SetSkipFatalMods writes. cmd/controlplane's
// mod-verdict alert copy reads it through this getter (rather than keeping a
// second, independent flag) so the alert's wording and the container filter
// can never disagree about whether the switch is on.
func TestSkipFatalModsEnabledReflectsSetSkipFatalMods(t *testing.T) {
	SetSkipFatalMods(true)
	t.Cleanup(func() { SetSkipFatalMods(false) })
	if !SkipFatalModsEnabled() {
		t.Fatal("SkipFatalModsEnabled() = false, want true right after SetSkipFatalMods(true)")
	}
	SetSkipFatalMods(false)
	if SkipFatalModsEnabled() {
		t.Fatal("SkipFatalModsEnabled() = true, want false right after SetSkipFatalMods(false)")
	}
}
