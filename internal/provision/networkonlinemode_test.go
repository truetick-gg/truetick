package provision

import (
	"testing"

	"mchost/internal/store"
)

// The env is the layer that WINS. writeBackendNetworkConfig writes
// online-mode=false into server.properties before the container starts;
// itzg's own server.properties pass then runs INSIDE the container, after us,
// and mc-image-helper's set-properties overwrites any property whose env var
// is set (SetPropertiesCommand.java: `final String envValue =
// environmentVariablesProvider.get(definition.getEnv()); if (envValue != null)
// { ... properties.setProperty(name, targetValue) }`, opened 2026-08-17 —
// online-mode maps to ONLINE_MODE in files/property-definitions.json).
//
// So for a network member whose owner ever set the online-mode property, our
// pre-start write loses: the backend boots in online-mode behind modern
// forwarding, Velocity kicks every player on login, and the backend's log is
// clean. That is the §1 failure this whole arc exists to remove, produced by
// us.
func TestNetworkMemberForcesOnlineModeOffInEnv(t *testing.T) {
	srv := store.Server{
		ID: "b1", Type: "PAPER", Version: "1.20.6", RamMB: 2048,
		NetworkID: "net-1", NetworkAuthMode: "premium", ProxyServerID: "px-eu",
		Properties: map[string]string{"online-mode": "true"},
	}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", DefaultVersion: "1.20.6"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["ONLINE_MODE"] != "false" {
		t.Fatalf("ONLINE_MODE = %q, want false — the network owns online-mode, and itzg's env pass runs after our server.properties write", env["ONLINE_MODE"])
	}
}

// Offline networks take the same line: server.properties online-mode is false
// in BOTH modes (design §5) — it is the condition for the proxy to do the
// authenticating, not part of the premium/offline toggle.
func TestNetworkMemberForcesOnlineModeOffInOfflineNetworkToo(t *testing.T) {
	srv := store.Server{
		ID: "b1", Type: "PAPER", Version: "1.20.6", RamMB: 2048,
		NetworkID: "net-1", NetworkAuthMode: "offline", ProxyServerID: "px-eu",
		Properties: map[string]string{"online-mode": "true"},
	}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", DefaultVersion: "1.20.6"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["ONLINE_MODE"] != "false" {
		t.Fatalf("ONLINE_MODE = %q, want false in offline networks too", env["ONLINE_MODE"])
	}
}

// The force is scoped to members the backend render actually writes for. A
// server that is in no network keeps its own online-mode: that toggle is the
// owner's own single-server setting and we must not touch it (the backend
// renderer's disambiguation rule 3).
func TestUnnetworkedServerKeepsItsOwnOnlineMode(t *testing.T) {
	srv := store.Server{
		ID: "solo", Type: "PAPER", Version: "1.20.6", RamMB: 2048,
		Properties: map[string]string{"online-mode": "true"},
	}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", DefaultVersion: "1.20.6"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["ONLINE_MODE"] != "true" {
		t.Fatalf("ONLINE_MODE = %q, want the owner's own true — this server is in no network", env["ONLINE_MODE"])
	}
}

// A member whose auth mode hasn't been sourced yet is the render's own no-op
// case: the managed block is left exactly as it is, so the FILE must be left
// exactly as it is too. "Leave it as it is" and "hand itzg the owner's stored
// value" are not the same instruction — itzg rewrites server.properties from
// any env var that is SET (SetPropertiesCommand: `if (envValue != null)`), so
// emitting ONLINE_MODE at all is an active write, not a pass.
//
// The state this closes: a member whose owner stored online-mode=true (before
// joining, or through the public API/CLI/MCP, neither of which the panel's
// toggle block covers) wakes while the mode is unsourced — reachable through
// EnrichNetworkSpec's fail-open on a NetworkAuthMode read error
// (internal/registry/networkspec.go) and through a new-agent/old-control
// deploy skew. The render is a no-op, so the file keeps online-mode=false and
// the ENABLED proxies.velocity block from the last good render — and the env
// then flips online-mode back to true underneath that block. Velocity kicks
// every login and the backend's log is clean: §1's failure, produced by us.
//
// Only deleting the key leaves the file alone. Nothing else in BuildEnv can:
// there is no env value that means "don't touch this property".
func TestNetworkMemberWithUnsourcedAuthModeGetsNoOnlineModeEnvAtAll(t *testing.T) {
	srv := store.Server{
		ID: "b1", Type: "PAPER", Version: "1.20.6", RamMB: 2048,
		NetworkID:  "net-1", // NetworkAuthMode not sourced yet
		Properties: map[string]string{"online-mode": "true"},
	}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", DefaultVersion: "1.20.6"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := env["ONLINE_MODE"]; ok {
		t.Fatalf("ONLINE_MODE = %q, want the key ABSENT — the render is a no-op in this state, and itzg rewrites the property from any env var that is set, so handing it the owner's stored value flips online-mode back on underneath a still-enabled forwarding block", v)
	}
}

// The deletion above is only safe because ONLINE_MODE is a MANAGED key: a live
// container still carrying it while the desired env no longer does is drift,
// so the container is recreated instead of keeping the stale value forever.
// ONLINE_MODE reaches managedEnvKeys through serverprops.EnvKeys(), i.e. by
// being an editable property — this pins that the two facts agree, since the
// delete silently becomes a no-op the day they don't.
func TestDeletedOnlineModeCountsAsEnvDrift(t *testing.T) {
	member := store.Server{
		ID: "b1", Type: "PAPER", Version: "1.20.6", RamMB: 2048,
		NetworkID:  "net-1", // NetworkAuthMode not sourced yet
		Properties: map[string]string{"online-mode": "true"},
	}
	desired, err := BuildEnv(member, nil, Config{RconPassword: "x", DefaultVersion: "1.20.6"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The live container from before the server joined the network, when the
	// owner's own true was still legitimately emitted.
	actual := map[string]string{"ONLINE_MODE": "true"}
	for k, v := range desired {
		actual[k] = v
	}
	if !envDrift(desired, actual) {
		t.Fatal("dropping ONLINE_MODE from the desired env is not seen as drift — the container keeps running with the stale true and the delete achieves nothing")
	}
}

// A member of a type the backend render refuses (VANILLA, FABRIC, …) never
// gets a forwarding section, and its start is refused outright. Forcing
// ONLINE_MODE=false for it would be the same "trusts anyone" state, so the
// env must not do on its own what the render deliberately refuses to do.
func TestIneligibleNetworkMemberTypeKeepsItsOwnOnlineMode(t *testing.T) {
	srv := store.Server{
		ID: "b1", Type: "FABRIC", Version: "1.20.6", RamMB: 2048,
		NetworkID: "net-1", NetworkAuthMode: "premium", ProxyServerID: "px-eu",
		Properties: map[string]string{"online-mode": "true"},
	}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", DefaultVersion: "1.20.6"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["ONLINE_MODE"] != "true" {
		t.Fatalf("ONLINE_MODE = %q, want the stored true — this type's render is a refusal, not a write", env["ONLINE_MODE"])
	}
}
