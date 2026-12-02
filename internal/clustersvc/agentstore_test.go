package clustersvc_test

import (
	"testing"

	"mchost/internal/clustersvc"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

func TestAgentStore_PutGet(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := store.Server{
		ID:        "s1",
		Hostname:  "s1.example.com",
		Container: "mc_s1",
		RamMB:     2048,
		Plan:      "metered",
		AccountID: "acct1",
	}
	as.Put(srv)
	rec, ok := as.Get("s1")
	if !ok {
		t.Fatal("expected Get to return true after Put")
	}
	if rec.ID != "s1" {
		t.Errorf("ID: got %q, want %q", rec.ID, "s1")
	}
	if rec.Container != "mc_s1" {
		t.Errorf("Container: got %q, want %q", rec.Container, "mc_s1")
	}
	if rec.RamMB != 2048 {
		t.Errorf("RamMB: got %d, want 2048", rec.RamMB)
	}
}

func TestAgentStore_PutNewStartsHibernated(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := store.Server{ID: "s2", Container: "mc_s2", RamMB: 4096}
	as.Put(srv)
	rec, ok := as.Get("s2")
	if !ok {
		t.Fatal("expected Get to return true")
	}
	if rec.State != lifecycle.StateHibernated {
		t.Errorf("new server state: got %v, want StateHibernated", rec.State)
	}
}

func TestAgentStore_PutPreservesExistingState(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := store.Server{ID: "s3", Container: "mc_s3", RamMB: 2048}
	as.Put(srv)
	as.SetState("s3", lifecycle.StateRunning)

	// Put again (upsert) — should preserve Running state.
	as.Put(srv)
	rec, ok := as.Get("s3")
	if !ok {
		t.Fatal("expected Get to return true")
	}
	if rec.State != lifecycle.StateRunning {
		t.Errorf("upserted server state: got %v, want StateRunning", rec.State)
	}
}

func TestAgentStore_SetState(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s4", Container: "mc_s4", RamMB: 2048})
	as.SetState("s4", lifecycle.StateStarting)
	rec, ok := as.Get("s4")
	if !ok {
		t.Fatal("expected Get to return true")
	}
	if rec.State != lifecycle.StateStarting {
		t.Errorf("state: got %v, want StateStarting", rec.State)
	}
}

func TestAgentStore_RunningAllocationForNode(t *testing.T) {
	as := clustersvc.NewAgentStore()
	// node-a: one running (2048 MB), one hibernated (1024 MB)
	as.Put(store.Server{ID: "a1", NodeID: "node-a", RamMB: 2048})
	as.Put(store.Server{ID: "a2", NodeID: "node-a", RamMB: 1024})
	as.Put(store.Server{ID: "b1", NodeID: "node-b", RamMB: 4096})

	as.SetState("a1", lifecycle.StateRunning)
	// a2 stays Hibernated
	as.SetState("b1", lifecycle.StateRunning)

	count, ramMB := as.RunningAllocationForNode("node-a")
	if count != 1 {
		t.Errorf("node-a count: got %d, want 1", count)
	}
	if ramMB != 2048 {
		t.Errorf("node-a ramMB: got %d, want 2048", ramMB)
	}

	// "" means all nodes
	count, ramMB = as.RunningAllocationForNode("")
	if count != 2 {
		t.Errorf("all-nodes count: got %d, want 2", count)
	}
	if ramMB != 2048+4096 {
		t.Errorf("all-nodes ramMB: got %d, want %d", ramMB, 2048+4096)
	}
}

func TestAgentStore_RunningAllocationExcludesInstallFailed(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "x1", NodeID: "n", RamMB: 2048})
	as.Put(store.Server{ID: "x2", NodeID: "n", RamMB: 2048})
	as.SetState("x1", lifecycle.StateInstallFailed)
	as.SetState("x2", lifecycle.StateRunning)

	count, ramMB := as.RunningAllocationForNode("n")
	if count != 1 {
		t.Errorf("count: got %d, want 1 (install_failed excluded)", count)
	}
	if ramMB != 2048 {
		t.Errorf("ramMB: got %d, want 2048", ramMB)
	}
}

func TestAgentStore_RunningCPUsForNode(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "c1", NodeID: "node-c", RamMB: 2048})
	as.Put(store.Server{ID: "c2", NodeID: "node-c", RamMB: 4096})
	as.SetState("c1", lifecycle.StateRunning)
	as.SetState("c2", lifecycle.StateRunning)

	cpuFn := func(ram int) float64 {
		if ram >= 4096 {
			return 1.0
		}
		return 0.5
	}

	cpus := as.RunningCPUsForNode("node-c", cpuFn)
	if cpus != 1.5 {
		t.Errorf("CPUs: got %f, want 1.5", cpus)
	}
}

// TestAgentStore_RunningCPUsForNodePlan verifies the agent-side store also
// separates free-plan and paid-plan CPU usage (spec §5a, the free-tier moat) —
// the same guarantee registry.Cache provides on the control node. Without this
// method AgentStore would fail the cpuSummer type assertion entirely and the
// controller would silently fall back to the legacy flat count×CpusPerServer
// path for every server, not just free ones.
func TestAgentStore_RunningCPUsForNodePlan(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "free1", NodeID: "node-c", RamMB: 2048, Plan: "free"})
	as.Put(store.Server{ID: "paid1", NodeID: "node-c", RamMB: 4096, Plan: "metered"})
	as.Put(store.Server{ID: "freehib", NodeID: "node-c", RamMB: 2048, Plan: "free"}) // left hibernated
	as.SetState("free1", lifecycle.StateRunning)
	as.SetState("paid1", lifecycle.StateRunning)

	cpuFn := func(ram int) float64 {
		if ram >= 4096 {
			return 1.0
		}
		return 0.5
	}

	if got := as.RunningCPUsForNodePlan("node-c", true, cpuFn); got != 0.5 {
		t.Errorf("free sum = %v, want 0.5 (free1 only; hibernated freehib excluded)", got)
	}
	if got := as.RunningCPUsForNodePlan("node-c", false, cpuFn); got != 1.0 {
		t.Errorf("paid sum = %v, want 1.0 (paid1 only; free1 must be excluded)", got)
	}
}

func TestAgentStore_RunningAllocation_DelegatesForNode(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "d1", NodeID: "n1", RamMB: 2048})
	as.Put(store.Server{ID: "d2", NodeID: "n2", RamMB: 4096})
	as.SetState("d1", lifecycle.StateRunning)
	as.SetState("d2", lifecycle.StateRunning)

	count, ramMB := as.RunningAllocation()
	if count != 2 {
		t.Errorf("count: got %d, want 2", count)
	}
	if ramMB != 6144 {
		t.Errorf("ramMB: got %d, want 6144", ramMB)
	}
}

func TestAgentStore_RunningCPUs_DelegatesForNode(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "e1", NodeID: "n1", RamMB: 4096})
	as.SetState("e1", lifecycle.StateRunning)

	cpuFn := func(ram int) float64 { return 1.0 }
	cpus := as.RunningCPUs(cpuFn)
	if cpus != 1.0 {
		t.Errorf("cpus: got %f, want 1.0", cpus)
	}
}

func TestAgentStore_Remove(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "r1", Container: "mc_r1", RamMB: 2048})
	as.Remove("r1")
	_, ok := as.Get("r1")
	if ok {
		t.Error("expected Get to return false after Remove")
	}
}

func TestAgentStore_GetMissing(t *testing.T) {
	as := clustersvc.NewAgentStore()
	_, ok := as.Get("nonexistent")
	if ok {
		t.Error("expected Get to return false for missing key")
	}
}

func TestAgentStore_Spec(t *testing.T) {
	as := clustersvc.NewAgentStore()
	srv := store.Server{ID: "sp1", Container: "mc_sp1", RamMB: 2048, Plan: "flat"}
	as.Put(srv)
	spec, ok := as.Spec("sp1")
	if !ok {
		t.Fatal("expected Spec to return true after Put")
	}
	if spec.Plan != "flat" {
		t.Errorf("Plan: got %q, want %q", spec.Plan, "flat")
	}
}

func TestAgentStore_SetAddr(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "addr1", Container: "mc_addr1", RamMB: 2048})
	as.SetAddr("addr1", "127.0.0.1:25565")
	rec, ok := as.Get("addr1")
	if !ok {
		t.Fatal("expected Get to return true")
	}
	if rec.Addr != "127.0.0.1:25565" {
		t.Errorf("Addr: got %q, want %q", rec.Addr, "127.0.0.1:25565")
	}
}

// A re-sent spec from the control node carries the DB addr, which lags the port
// this agent actually bound after a re-provision. The agent is the only party that
// picks ports for its servers, so the bound addr must win in BOTH views: Spec feeds
// EnsureCurrent (the container's published port) and Get feeds the readiness probe.
// Split, the container listens on one port while the probe dials another and a
// healthy server fails "not ready within 10m" (endlesshorror, na-3, 2026-09-21).
func TestAgentStore_PutKeepsBoundAddrInSpec(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "drift", Container: "mc_drift", Addr: "127.0.0.1:25710"})
	as.SetAddr("drift", "127.0.0.1:25712")
	as.Put(store.Server{ID: "drift", Container: "mc_drift", Addr: "127.0.0.1:25710"})

	spec, _ := as.Spec("drift")
	rec, _ := as.Get("drift")
	if spec.Addr != "127.0.0.1:25712" || rec.Addr != "127.0.0.1:25712" {
		t.Fatalf("Spec().Addr=%q Get().Addr=%q, want both 127.0.0.1:25712", spec.Addr, rec.Addr)
	}
}

func TestAgentStoreList(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s1", NodeID: "eu-1", RamMB: 2048})
	a.SetState("s1", lifecycle.StateRunning)
	got := a.List()
	if len(got) != 1 || got[0].ID != "s1" || got[0].State != lifecycle.StateRunning {
		t.Fatalf("List = %+v", got)
	}
}

func TestAgentStoreResolveByHost(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s1", Hostname: "s1.eu.truetick.gg", Motd: "hi", Properties: map[string]string{"max-players": "8"}})
	id, motd, maxp, ok := a.ResolveByHost("s1.eu.truetick.gg")
	if !ok || id != "s1" || motd != "hi" || maxp != 8 {
		t.Fatalf("ResolveByHost = (%q,%q,%d,%v), want (s1,hi,8,true)", id, motd, maxp, ok)
	}
	if _, _, _, ok := a.ResolveByHost("nope"); ok {
		t.Fatal("ResolveByHost(nope) should be !ok")
	}
}

func TestAgentStoreResolveByHostDefaultMaxPlayers(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s2", Hostname: "s2.eu.truetick.gg"})
	if _, _, maxp, _ := a.ResolveByHost("s2.eu.truetick.gg"); maxp != 20 {
		t.Fatalf("default max-players = %d, want 20", maxp)
	}
}

func TestAgentStoreRemoveEvictsHost(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s3", Hostname: "s3.eu.truetick.gg"})
	a.Remove("s3")
	if _, _, _, ok := a.ResolveByHost("s3.eu.truetick.gg"); ok {
		t.Fatal("Remove must evict the host index")
	}
}

// SetState to running must flip Baked in the local cache (mirrors the SQL
// COALESCE(baked_at, now()) on the control node and the registry cache's
// behavior): without the local flip the agent's bake loop could re-pick an
// already-baked server until the next WatchServers sync refreshes BakedAt.
func TestAgentStoreSetStateRunningMarksBaked(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s1", NodeID: "eu-1", Container: "mc_s1"})
	if rec, _ := a.Get("s1"); rec.Baked {
		t.Fatal("new server must be unbaked")
	}
	a.SetState("s1", lifecycle.StateStarting)
	if rec, _ := a.Get("s1"); rec.Baked {
		t.Fatal("starting must not bake")
	}
	a.SetState("s1", lifecycle.StateRunning)
	if rec, _ := a.Get("s1"); !rec.Baked {
		t.Fatal("Baked must flip on transition to running")
	}
}

// TestAgentStore_RehydrateAddr verifies that a server rehydrated from a WatchServers
// spec (via StoreFromSpec → Put) has its Addr visible through Get and UsedPorts.
// This is the F1 regression test: before the fix, StoreFromSpec dropped Addr, so
// a restarted agent always had Addr="" after rehydration → wake-readiness timeout.
func TestAgentStore_RehydrateAddr(t *testing.T) {
	const wantAddr = "127.0.0.1:25700"
	srv := store.Server{
		ID:        "rh1",
		Hostname:  "rh1.eu.truetick.gg",
		Container: "mc_rh1",
		RamMB:     4096,
		Addr:      wantAddr,
	}
	a := clustersvc.NewAgentStore()
	a.Put(srv)

	// Get must surface the addr.
	rec, ok := a.Get("rh1")
	if !ok {
		t.Fatal("Get returned false after Put")
	}
	if rec.Addr != wantAddr {
		t.Errorf("Get: Addr = %q, want %q", rec.Addr, wantAddr)
	}

	// UsedPorts must include the port derived from addr.
	ports := a.UsedPorts()
	found := false
	for _, p := range ports {
		if p == 25700 {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("UsedPorts = %v, expected 25700 to be present", ports)
	}
}

// TestAgentStore_ResolveByAlias covers the 2026-07-16 region-less-hostnames
// incident: the agent is DB-less and resolves players purely from the spec it
// receives, so unless HostnameAliases are indexed here, every legacy per-node
// address dies on agent nodes (EU/na-2) the moment control rewrites the primary.
func TestAgentStore_ResolveByAlias(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{
		ID:              "s1",
		Hostname:        "s1.truetick.gg",
		HostnameAliases: []string{"s1.eu.truetick.gg"},
		Container:       "mc_s1",
		RamMB:           2048,
		AccountID:       "acct1",
	})
	for _, host := range []string{"s1.truetick.gg", "s1.eu.truetick.gg"} {
		id, _, _, ok := as.ResolveByHost(host)
		if !ok || id != "s1" {
			t.Fatalf("ResolveByHost(%q) = %q, ok=%v; want s1, true", host, id, ok)
		}
	}
}

// TestAgentStore_AliasRekeyAndRemove: a stale alias must not linger after the
// spec drops it, and Remove must clean every alias key (not just the primary).
func TestAgentStore_AliasRekeyAndRemove(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "s1", Hostname: "s1.truetick.gg", HostnameAliases: []string{"old.eu.truetick.gg"}, AccountID: "a"})
	// Re-put with a different alias: the old alias must stop resolving.
	as.Put(store.Server{ID: "s1", Hostname: "s1.truetick.gg", HostnameAliases: []string{"new.eu.truetick.gg"}, AccountID: "a"})
	if _, _, _, ok := as.ResolveByHost("old.eu.truetick.gg"); ok {
		t.Fatal("stale alias still resolves after re-Put")
	}
	if _, _, _, ok := as.ResolveByHost("new.eu.truetick.gg"); !ok {
		t.Fatal("new alias does not resolve after re-Put")
	}
	as.Remove("s1")
	for _, host := range []string{"s1.truetick.gg", "new.eu.truetick.gg"} {
		if _, _, _, ok := as.ResolveByHost(host); ok {
			t.Fatalf("%q still resolves after Remove", host)
		}
	}
}

// TestResolveByHostRefusesPrivateBackend proves AgentStore.ResolveByHost
// answers a private backend's public hostname exactly like a missing server
// (spec §5: network-topology-scoped fix wave, phase 1b task 1) — mirrors
// registry.TestLookupRefusesPrivateBackend symmetrically (region-less
// hostnames class of incident: both independent resolvers must agree). A
// neighboring public server must keep resolving (regression).
func TestResolveByHostRefusesPrivateBackend(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "priv", Hostname: "priv.truetick.gg", Container: "mc_priv", NetworkID: "net-1", PublicJoinDisabled: true})
	as.Put(store.Server{ID: "pub", Hostname: "pub.truetick.gg", Container: "mc_pub"})

	// 1) private backend: answer exactly like a missing server.
	if _, _, _, ok := as.ResolveByHost("priv.truetick.gg"); ok {
		t.Fatal("ResolveByHost(priv.truetick.gg) = ok, want not-found (private backend)")
	}

	// 2) control: same server with PublicJoinDisabled=false resolves.
	as.Put(store.Server{ID: "priv", Hostname: "priv.truetick.gg", Container: "mc_priv", NetworkID: "net-1", PublicJoinDisabled: false})
	if id, _, _, ok := as.ResolveByHost("priv.truetick.gg"); !ok || id != "priv" {
		t.Fatalf("ResolveByHost(priv.truetick.gg) after PublicJoinDisabled=false = %q,%v, want ok/priv", id, ok)
	}

	// 3) regression: a neighboring public server still resolves.
	if id, _, _, ok := as.ResolveByHost("pub.truetick.gg"); !ok || id != "pub" {
		t.Fatalf("ResolveByHost(pub.truetick.gg) = %q,%v, want ok/pub", id, ok)
	}
}

// TestAgentStoreResolveByID mirrors TestAgentStoreResolveByHost: same fields,
// looked up by id instead of hostname (server-networks phase 1b port-routed
// path).
func TestAgentStoreResolveByID(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s1", Hostname: "s1.eu.truetick.gg", Motd: "hi", Properties: map[string]string{"max-players": "8"}})
	motd, maxp, ok := a.ResolveByID("s1")
	if !ok || motd != "hi" || maxp != 8 {
		t.Fatalf("ResolveByID = (%q,%d,%v), want (hi,8,true)", motd, maxp, ok)
	}
	if _, _, ok := a.ResolveByID("nope"); ok {
		t.Fatal("ResolveByID(nope) should be !ok")
	}
}

// TestAgentStoreResolveByIDDoesNotGateOnPrivacy proves AgentStore.ResolveByID
// resolves a private network member (PublicJoinDisabled=true) even though the
// SAME server's hostname refuses (TestResolveByHostRefusesPrivateBackend) —
// mirrors edgesvc.TestResolveByIDDoesNotGateOnPrivacy. A join arriving on the
// server's dedicated allocated network port has already gone through the
// network's own join surface; only the public hostname path is
// privacy-gated (ADR-0050 п.4).
func TestAgentStoreResolveByIDDoesNotGateOnPrivacy(t *testing.T) {
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "priv", Hostname: "priv.truetick.gg", Container: "mc_priv", NetworkID: "net-1", PublicJoinDisabled: true, Motd: "shh"})

	// Regression check: the hostname path indeed refuses.
	if _, _, _, ok := as.ResolveByHost("priv.truetick.gg"); ok {
		t.Fatal("test setup: ResolveByHost must refuse the private backend")
	}
	motd, _, ok := as.ResolveByID("priv")
	if !ok || motd != "shh" {
		t.Fatalf("ResolveByID(priv) = (%q,%v), want (shh,true) even though the backend is private", motd, ok)
	}
}

// TestAgentStoreNetworkPortBindings proves NetworkPortBindings scans specs
// for an allocated network_port (>0) and skips servers with none allocated
// (server-networks phase 1b, ADR-0050).
func TestAgentStoreNetworkPortBindings(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "a", Hostname: "a.eu.truetick.gg", NetworkID: "net-1", NetworkPort: 31000})
	a.Put(store.Server{ID: "b", Hostname: "b.eu.truetick.gg", NetworkID: "net-1", NetworkPort: 31001})
	a.Put(store.Server{ID: "c", Hostname: "c.eu.truetick.gg"}) // not attached: NetworkPort == 0

	got := a.NetworkPortBindings()
	if len(got) != 2 {
		t.Fatalf("NetworkPortBindings = %+v, want 2 entries", got)
	}
	byPort := map[int]string{}
	for _, b := range got {
		byPort[b.Port] = b.ServerID
	}
	if byPort[31000] != "a" || byPort[31001] != "b" {
		t.Fatalf("NetworkPortBindings = %+v, want {31000:a, 31001:b}", got)
	}
}

// TestAgentStoreNetworkPortBindingsEmpty proves an agent with no attached
// network members returns an empty (not nil-panicking) slice.
func TestAgentStoreNetworkPortBindingsEmpty(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "s1", Hostname: "s1.eu.truetick.gg"})
	if got := a.NetworkPortBindings(); len(got) != 0 {
		t.Fatalf("NetworkPortBindings = %+v, want empty", got)
	}
}

// TestAgentStoreExternalBackendPortBindingIsPublic proves NetworkPortBindings
// also emits a server's allocated external-backend port (external-backend
// design, 2026-07-21), and marks it Public=true — the edge must bind this one
// on 0.0.0.0, not loopback+docker0, since the caller is another host's
// Velocity proxy rather than a same-node network member.
func TestAgentStoreExternalBackendPortBindingIsPublic(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "eb", Hostname: "eb.eu.truetick.gg", NodeID: "eu-1", ExternalBackendPort: 33000})

	got := a.NetworkPortBindings()
	found := false
	for _, b := range got {
		if b.ServerID == "eb" && b.Port == 33000 {
			found = true
			if !b.Public {
				t.Fatalf("external backend binding must be Public")
			}
		}
	}
	if !found {
		t.Fatalf("external backend port not in bindings: %+v", got)
	}
}

// TestAgentStoreNetworkPortBindingIsNotPublic proves the existing
// network_port path still emits Public=false — a network-member binding
// must stay node-local (loopback+docker0), never 0.0.0.0.
func TestAgentStoreNetworkPortBindingIsNotPublic(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "a", Hostname: "a.eu.truetick.gg", NetworkID: "net-1", NetworkPort: 31000})

	got := a.NetworkPortBindings()
	for _, b := range got {
		if b.ServerID == "a" && b.Public {
			t.Fatalf("network_port binding must NOT be Public: %+v", b)
		}
	}
}

// TestResolveByHostIsCaseInsensitive: the agent-node half of the same defect.
// Players on eu-2/eu-3/eu-4/na-2/na-3 never touch registry.Cache — they
// resolve here (cmd/controlplane/agent.go:573), so a control-node-only fix
// would leave the two largest measured buckets refused.
// The fixture uses mixed-case originals (Cedar-Ffa.TrueTick.gg) so that
// normalizing on INSERT matters: without indexHostsLocked's hostKey call,
// the stored key won't match the normalized queries even though ResolveByHost
// lowercases them.
func TestResolveByHostIsCaseInsensitive(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{
		ID:              "cedar-ffa",
		Hostname:        "Cedar-Ffa.TrueTick.gg",
		HostnameAliases: []string{"Cedar-Ffa.EU2.TrueTick.gg"},
	})

	for _, host := range []string{
		"cedar-ffa.truetick.gg",
		"Cedar-Ffa.TrueTick.gg",
		"CEDAR-FFA.TRUETICK.GG",
		"cedar-ffa.eu2.truetick.gg",
		"Cedar-Ffa.EU2.TrueTick.gg",
	} {
		id, _, _, ok := a.ResolveByHost(host)
		if !ok {
			t.Fatalf("ResolveByHost(%q): not found", host)
		}
		if id != "cedar-ffa" {
			t.Fatalf("ResolveByHost(%q) = %q, want cedar-ffa", host, id)
		}
	}
}

// TestResolveByHostTrimsSRVTrailingDot: the agent-node half of wake-02 — an SRV
// join's "name.truetick.gg." must route here too, whatever edge sent it.
func TestResolveByHostTrimsSRVTrailingDot(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{
		ID:              "oaksmp",
		Hostname:        "oaksmp.truetick.gg",
		HostnameAliases: []string{"oaksmp.eu2.truetick.gg"},
	})

	for _, host := range []string{"oaksmp.truetick.gg.", "Oaksmp.TrueTick.gg.", "oaksmp.eu2.truetick.gg."} {
		id, _, _, ok := a.ResolveByHost(host)
		if !ok {
			t.Fatalf("ResolveByHost(%q): not found", host)
		}
		if id != "oaksmp" {
			t.Fatalf("ResolveByHost(%q) = %q, want oaksmp", host, id)
		}
	}
}

// TestAgentUnindexDropsCaseInsensitiveKeys: removal must clear the keys
// insertion created.
func TestAgentUnindexDropsCaseInsensitiveKeys(t *testing.T) {
	a := clustersvc.NewAgentStore()
	a.Put(store.Server{ID: "gone", Hostname: "Gone.TrueTick.gg", HostnameAliases: []string{"Old.TrueTick.gg"}})
	a.Remove("gone")

	for _, host := range []string{"gone.truetick.gg", "Gone.TrueTick.gg", "old.truetick.gg"} {
		if _, _, _, ok := a.ResolveByHost(host); ok {
			t.Fatalf("ResolveByHost(%q) after Remove: still found", host)
		}
	}
}
