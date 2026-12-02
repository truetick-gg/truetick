package main

import (
	"testing"

	"mchost/internal/cluster"
	"mchost/internal/provision"
)

// The 2026-07-03 incident: agent.go built its own provision.Config literal and
// silently dropped the CF auth wiring that main.go had — so an agent node
// ignored a delivered CF_API_KEY. Both modes must build the config through one
// helper that reads the CF rail auth from the environment.
func TestNewProvisionConfigWiresCFAuthFromEnv(t *testing.T) {
	t.Setenv("CF_API_KEY", "test-key")
	t.Setenv("CF_API_BASE_URL", "https://cf.example")
	var c config
	c.DataPlane.Image = "itzg/minecraft-server:java21"
	c.DataPlane.DataRoot = "/srv/data"

	pc := newProvisionConfig(c)

	if pc.CFAPIKey != "test-key" {
		t.Errorf("CFAPIKey = %q, want env value", pc.CFAPIKey)
	}
	if pc.CFAPIBase != "https://cf.example" {
		t.Errorf("CFAPIBase = %q, want env value", pc.CFAPIBase)
	}
	if pc.Image != "itzg/minecraft-server:java21" || pc.DataRoot != "/srv/data" {
		t.Errorf("dataPlane fields not carried: image=%q dataRoot=%q", pc.Image, pc.DataRoot)
	}
}

// SkipFatalMods must reach provision.Config through the ONE shared builder
// (Task 7, spec 2026-08-23-plugin-install-validity) — this is load-bearing
// only on the control node's own local servers (provision.Provisioner.Spec);
// on an agent it is a documented no-op because InstallState never rides the
// cluster spec. Same class of bug as the 2026-07-03 CF-auth incident above:
// a dropped mapping here compiles clean and passes every other test.
//
// I4 (review round 2): newProvisionConfig ALSO arms cluster's package-level
// switch (cluster.SetSkipFatalMods) as a side effect — see the function's
// doc for why that lives here rather than in a standalone call in main().
// Round 1 tried the standalone call (wireModSkipEnabled): deleting a bare
// statement inline in main() failed no test, so the finding was not actually
// closed, just relocated. Deleting newProvisionConfig's call, by contrast,
// cannot happen invisibly — its result feeds provision.New, the installer,
// PreStart and api.NewService, so the build breaks. This one test now pins
// BOTH halves: the struct field AND the cluster switch.
func TestNewProvisionConfigWiresSkipFatalMods(t *testing.T) {
	t.Cleanup(func() { cluster.SetSkipFatalMods(false) })

	var c config
	c.ModSkipEnabled = true
	if pc := newProvisionConfig(c); !pc.SkipFatalMods {
		t.Error("SkipFatalMods = false, want true when ModSkipEnabled is true")
	}
	if !cluster.SkipFatalModsEnabled() {
		t.Error("cluster.SkipFatalModsEnabled() = false, want true right after newProvisionConfig with ModSkipEnabled true")
	}

	c.ModSkipEnabled = false
	if pc := newProvisionConfig(c); pc.SkipFatalMods {
		t.Error("SkipFatalMods = true, want false when ModSkipEnabled is false")
	}
	if cluster.SkipFatalModsEnabled() {
		t.Error("cluster.SkipFatalModsEnabled() = true, want false right after newProvisionConfig with ModSkipEnabled false")
	}
}

func TestNewProvisionConfigEmptyEnvDisablesCF(t *testing.T) {
	t.Setenv("CF_API_KEY", "")
	var c config
	pc := newProvisionConfig(c)
	if pc.CFAPIKey != "" {
		t.Errorf("CFAPIKey = %q, want empty (CF rail disabled)", pc.CFAPIKey)
	}
}

// TestNewProvisionConfigWiresHeapMetrics guards the same class of bug as the
// 2026-07-03 CF-auth incident above: newProvisionConfig is the ONE builder
// shared by control mode (main.go) and agent mode (agent.go), so a dropped or
// mis-mapped field here silently reaches both processes. Without this test, a
// future edit that drops or swaps a HeapMetrics field would compile clean and
// pass every other test (task-3 review finding 2).
func TestNewProvisionConfigWiresHeapMetrics(t *testing.T) {
	var c config
	c.DataPlane.HeapMetrics = heapMetricsConfig{
		Enabled:    true,
		AgentJar:   "/srv/agent/jmx.jar",
		ConfigFile: "/srv/agent/heap-exporter.yaml",
		PortOffset: 1200,
	}

	pc := newProvisionConfig(c)

	want := provision.HeapMetricsConfig{
		Enabled:    true,
		AgentJar:   "/srv/agent/jmx.jar",
		ConfigFile: "/srv/agent/heap-exporter.yaml",
		PortOffset: 1200,
	}
	if pc.HeapMetrics != want {
		t.Errorf("HeapMetrics = %+v, want %+v", pc.HeapMetrics, want)
	}
}

// TestHeapURLForSkipsProfiledTypes: a profiled type (VELOCITY, …) never gets
// the -javaagent flag, the mount or the published port (provision.Spec skips
// heapAgent for it), so nothing listens on <base+offset> for a proxy — ever.
// Handing serverstats a HeapURL for one buys a doomed HTTP attempt on every
// tick, forever. Same gate the provisioner uses: cfg.profileFor.
func TestHeapURLForSkipsProfiledTypes(t *testing.T) {
	var c config
	c.DataPlane.PortFrom, c.DataPlane.PortTo = 25600, 25699
	c.DataPlane.HeapMetrics = heapMetricsConfig{
		Enabled: true, AgentJar: "/srv/agent/jmx.jar", ConfigFile: "/srv/agent/heap-exporter.yaml", PortOffset: 1200,
	}
	c.DataPlane.ImageProfiles = map[string]imageProfileConfig{
		"VELOCITY": {Image: "itzg/mc-proxy", GamePort: 25577, DataMount: "/server", NoRcon: true},
	}

	if got := heapURLFor(c, "VELOCITY", "127.0.0.1:25601"); got != "" {
		t.Errorf("profiled type got HeapURL %q, want none", got)
	}
	if got := heapURLFor(c, "PAPER", "127.0.0.1:25601"); got != "http://127.0.0.1:26801/metrics" {
		t.Errorf("PAPER HeapURL = %q, want http://127.0.0.1:26801/metrics", got)
	}
}

// TestHeapURLForDisabledOrUnparsable: the feature off, no offset, or an addr
// we can't parse must all yield "" (heap collection skipped), never a
// half-formed URL.
func TestHeapURLForDisabledOrUnparsable(t *testing.T) {
	var c config
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: false, PortOffset: 1200}
	if got := heapURLFor(c, "PAPER", "127.0.0.1:25601"); got != "" {
		t.Errorf("disabled heapMetrics produced %q", got)
	}
	c.DataPlane.HeapMetrics.Enabled = true
	c.DataPlane.HeapMetrics.PortOffset = 0
	if got := heapURLFor(c, "PAPER", "127.0.0.1:25601"); got != "" {
		t.Errorf("zero portOffset produced %q", got)
	}
	c.DataPlane.HeapMetrics.PortOffset = 1200
	if got := heapURLFor(c, "PAPER", "not-an-addr"); got != "" {
		t.Errorf("unparsable addr produced %q", got)
	}
}

func TestBedrockAdvertiseIP(t *testing.T) {
	cases := []struct{ name, override, public, want string }{
		{"override wins", "198.51.100.7", "203.0.113.5", "198.51.100.7"},
		{"falls back to publicIp", "", "203.0.113.5", "203.0.113.5"},
		{"neither set", "", "", ""},
		{"not an IP", "eu2.truetick.gg", "203.0.113.5", ""},
		{"IPv6 refused", "", "2001:db8::1", ""},
	}
	for _, c := range cases {
		var cfg config
		cfg.DataPlane.BedrockAdvertiseIP, cfg.PublicIP = c.override, c.public
		if got := cfg.bedrockAdvertiseIP(); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}
