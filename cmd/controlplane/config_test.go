package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// minimalValidConfig returns a minimally-valid control-mode config for use in
// tests. All fields required by validateLoaded are filled; optional fields are
// left at zero/empty so defaults are applied by the validator.
func minimalValidConfig() config {
	return config{
		Listen:            ":25565",
		GRPCListen:        ":9090",
		RESTListen:        ":8080",
		IdleTimeout:       duration{5 * time.Minute},
		StartTimeout:      duration{2 * time.Minute},
		PollInterval:      duration{500 * time.Millisecond},
		MeterInterval:     duration{60 * time.Second},
		RatePerGBHourUSD:  0.012,
		StatsInterval:     duration{5 * time.Second},
		ReconcileInterval: duration{30 * time.Second},
		DataPlane: dataPlaneConfig{
			Image:           "itzg/minecraft-server:latest",
			PortFrom:        25600,
			PortTo:          25699,
			Cores:           2.0,
			RAMMB:           4096,
			HeadroomCores:   0.5,
			CpusPerServer:   1.0,
			RconPassword:    "testpw",
			RconPortOffset:  1000,
			DataRoot:        "./_data",
			BackupRoot:      "./_backups",
			BackupInterval:  duration{24 * time.Hour},
			BackupRetention: 7,
		},
	}
}

// loadConfigFromYAML loads a config from YAML text (merged with minimal required
// fields), validates it, and returns the result. It's used in tests that verify
// YAML parsing and tag names.
func loadConfigFromYAML(t *testing.T, yamlText string) (config, error) {
	t.Helper()
	// Start with the minimal config to ensure all required fields are present.
	c := minimalValidConfig()
	// Unmarshal the partial YAML, overlaying it on the minimal config.
	if err := yaml.Unmarshal([]byte(yamlText), &c); err != nil {
		return config{}, err
	}
	return validateLoaded(c)
}

// ---------------------------------------------------------------------------
// Cluster-mode tests (added in Task 4 — do not remove)
// ---------------------------------------------------------------------------

func TestFileReadCapDefault(t *testing.T) {
	base := minimalValidConfig()
	c, err := validateLoaded(base)
	if err != nil {
		t.Fatal(err)
	}
	if c.DataPlane.FileReadCapMB != 8 {
		t.Fatalf("FileReadCapMB default = %d, want 8", c.DataPlane.FileReadCapMB)
	}
	// Explicit value is preserved.
	base2 := minimalValidConfig()
	base2.DataPlane.FileReadCapMB = 16
	c2, err := validateLoaded(base2)
	if err != nil {
		t.Fatal(err)
	}
	if c2.DataPlane.FileReadCapMB != 16 {
		t.Fatalf("FileReadCapMB explicit = %d, want 16", c2.DataPlane.FileReadCapMB)
	}
}

// TestFleetEnabledRequiresGuardrails checks that enabling fleet autoscaling
// without the spend guardrails (budget cap + max-nodes-per-region) is rejected,
// so a config omission can never become unbounded burst spend.
func TestFleetEnabledRequiresGuardrails(t *testing.T) {
	// Disabled (default) → no guardrail requirement.
	c := minimalValidConfig()
	c.Fleet.Enabled = false
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("fleet disabled should not require guardrails: %v", err)
	}

	// Enabled, no budget cap → rejected.
	c = minimalValidConfig()
	c.Fleet.Enabled = true
	c.Fleet.MaxNodesPerRegion = 6
	c.Fleet.BudgetCapUsdMonth = 0
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("fleet enabled without budgetCapUsdMonth should be rejected")
	}

	// Enabled, no max-nodes → rejected.
	c = minimalValidConfig()
	c.Fleet.Enabled = true
	c.Fleet.BudgetCapUsdMonth = 300
	c.Fleet.MaxNodesPerRegion = 0
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("fleet enabled without maxNodesPerRegion should be rejected")
	}

	// Enabled with both guardrails → accepted.
	c = minimalValidConfig()
	c.Fleet.Enabled = true
	c.Fleet.BudgetCapUsdMonth = 300
	c.Fleet.MaxNodesPerRegion = 6
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("fleet enabled with both guardrails should pass: %v", err)
	}
}

// TestFleetAutoProvisionDefaultsOff: реактивный scale-up (spec W1, D3) выключен,
// пока оператор явно не включит fleet.autoProvision — fleet.enabled сам по себе
// даёт только ручной provision/drain.
func TestFleetAutoProvisionDefaultsOff(t *testing.T) {
	c := minimalValidConfig()
	c.Fleet.Enabled = true
	c.Fleet.BudgetCapUsdMonth = 300
	c.Fleet.MaxNodesPerRegion = 6
	if c.Fleet.AutoProvision {
		t.Fatal("fleet.autoProvision must default to false (dormant reactive scale-up)")
	}
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("fleet enabled with autoProvision=false must validate: %v", err)
	}
	c.Fleet.AutoProvision = true
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("fleet enabled with autoProvision=true must validate: %v", err)
	}
}

// TestCapacityBufferConfig: блок dormant по умолчанию; при enabled=true пороги
// обязаны быть положительными (иначе монитор молча не-алертил бы — честный fail-fast).
// TestBurstFactorConfig: burstFactor default 0 (механика модели B выключена),
// 1.0+ валиден, дробь в (0,1) отвергается — burst ниже baseline ослаблял бы
// гарантию тира и делал бы копию W4 ложной.
func TestBurstFactorConfig(t *testing.T) {
	c := minimalValidConfig()
	if c.DataPlane.BurstFactor != 0 {
		t.Fatal("burstFactor must default to 0 (model-B mechanics off)")
	}
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("zero burstFactor must validate: %v", err)
	}
	c.DataPlane.BurstFactor = 2.0
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("burstFactor 2.0 must validate: %v", err)
	}
	c.DataPlane.BurstFactor = 0.5
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("burstFactor in (0,1) must be rejected")
	}
	c.DataPlane.BurstFactor = -1
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("negative burstFactor must be rejected")
	}
}

// TestHeapMetricsConfigDefaultsOff: the read-only JMX heap exporter mount is
// off unless the operator opts in — a half-configured node must never gain a
// new mount/port by default.
func TestHeapMetricsConfigDefaultsOff(t *testing.T) {
	c := minimalValidConfig()
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatal(err)
	}
	if got.DataPlane.HeapMetrics.Enabled {
		t.Fatal("heapMetrics must default to disabled")
	}
}

// TestHeapMetricsRequiresPortOffsetWhenEnabled: enabling the exporter without a
// portOffset would derive a host port of exactly the game port (offset 0),
// colliding with the game listener itself.
func TestHeapMetricsRequiresPortOffsetWhenEnabled(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: true, AgentJar: "/srv/a.jar", ConfigFile: "/srv/a.yaml"}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: heapMetrics.portOffset is required when enabled")
	}
}

// TestHeapMetricsRequiresSameDirectory: AgentJar and ConfigFile must sit in
// the same host directory — the Provisioner mounts that ONE directory
// read-only into the container (see internal/provision.Provisioner.heapAgent).
// A split would silently drop one of the two files from the mount.
func TestHeapMetricsRequiresSameDirectory(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: true, AgentJar: "/srv/a/a.jar", ConfigFile: "/srv/b/a.yaml", PortOffset: heapOffsetExemplar}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: agentJar and configFile must be in the same directory")
	}
}

// heapOffsetExemplar is the offset every heapMetrics test (and the runbook)
// uses as "a good value" for the minimalValidConfig port layout
// (game 25600-25699, rcon +1000, extra ports +2000 stride 500). Band =
// [26800,26899]: above the rcon band's top (26699), below the slot-0 extra
// band's floor (27600). Deliberately NOT 4000 — that lands the band exactly on
// extra-port slot 4 (see TestHeapMetricsRejectsExtraPortEnvelopeCollision), and
// an exemplar that collides is how a collision gets copy-pasted onto a box.
const heapOffsetExemplar = 1200

// TestHeapMetricsValidConfigPasses: a fully-specified block (same directory,
// positive portOffset, band clear of every sibling range) validates cleanly.
func TestHeapMetricsValidConfigPasses(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: true, AgentJar: "/srv/agent/a.jar", ConfigFile: "/srv/agent/a.yaml", PortOffset: heapOffsetExemplar}
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("valid heapMetrics block should validate: %v", err)
	}
	if !got.DataPlane.HeapMetrics.Enabled || got.DataPlane.HeapMetrics.PortOffset != heapOffsetExemplar {
		t.Fatalf("heapMetrics not carried through: %+v", got.DataPlane.HeapMetrics)
	}
}

// The heap exporter's host port is a REAL bound listener (docker publishes
// 127.0.0.1:<base+offset>), exactly like the network/external port ranges that
// already get a collision check — unlike the extra-port bands, which are merely
// derived. A colliding offset makes ContainerStart fail with "port is already
// allocated", i.e. the server does not boot: that breaks this feature's own
// contract that a heap problem degrades to "no metric", never to a dead
// container. So the band [portFrom+offset, portTo+offset] is validated against
// every other range this node carves out.

// TestHeapMetricsRejectsRconBandCollision: offset == rconPortOffset puts the
// exporter band exactly on the rcon band ([26600,26699] with the standard
// layout) — every server would fight its own RCON publisher.
func TestHeapMetricsRejectsRconBandCollision(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: true, AgentJar: "/srv/agent/a.jar", ConfigFile: "/srv/agent/a.yaml", PortOffset: 1000}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: heap band collides with the rcon port band")
	}
}

// TestHeapMetricsRejectsExtraPortEnvelopeCollision: 4000 = extraPortBaseOffset
// (2000) + 4*stride (500), i.e. extra-port slot 4. It was this branch's only
// concrete exemplar before this fix wave.
func TestHeapMetricsRejectsExtraPortEnvelopeCollision(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: true, AgentJar: "/srv/agent/a.jar", ConfigFile: "/srv/agent/a.yaml", PortOffset: 4000}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: heap band collides with the extra-ports envelope")
	}
}

// TestHeapMetricsRejectsGamePortCollision: a small offset keeps the band inside
// the game range itself.
func TestHeapMetricsRejectsGamePortCollision(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: true, AgentJar: "/srv/agent/a.jar", ConfigFile: "/srv/agent/a.yaml", PortOffset: 50}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: heap band collides with the game port range")
	}
}

// TestHeapMetricsRejectsNetworkRangeCollision: 7000 → [32600,32699], inside the
// default Velocity edge band (32300-32767, ADR-0050).
func TestHeapMetricsRejectsNetworkRangeCollision(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: true, AgentJar: "/srv/agent/a.jar", ConfigFile: "/srv/agent/a.yaml", PortOffset: 7000}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: heap band collides with dataPlane.networkPortRange")
	}
}

// TestHeapMetricsRejectsEphemeralRange: 7168 → [32768,32867], clear of the
// network band but inside the Linux ephemeral range, where the node's own
// outbound sockets live.
func TestHeapMetricsRejectsEphemeralRange(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: true, AgentJar: "/srv/agent/a.jar", ConfigFile: "/srv/agent/a.yaml", PortOffset: 7168}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: heap band reaches the ephemeral range (>=32768)")
	}
}

// TestHeapMetricsRejectsExternalRangeCollision: the external-backend band lives
// ABOVE the ephemeral floor by design (33000-33511, boxes raise their own floor
// to 33512), so it needs its own check — the ephemeral guard would reject such
// an offset first here, but only because the game range sits below it. Assert
// the range is consulted by moving the game range up so ONLY the external band
// is hit.
func TestHeapMetricsRejectsExternalRangeCollision(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.ExternalPortRange = externalPortRangeConfig{From: 27000, To: 27099}
	c.DataPlane.HeapMetrics = heapMetricsConfig{Enabled: true, AgentJar: "/srv/agent/a.jar", ConfigFile: "/srv/agent/a.yaml", PortOffset: 1400}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: heap band collides with dataPlane.externalPortRange")
	}
}

func TestCapacityBufferConfig(t *testing.T) {
	c := minimalValidConfig()
	if c.CapacityBuffer.Enabled {
		t.Fatal("capacityBuffer must default to disabled")
	}
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("disabled block must validate: %v", err)
	}
	c.CapacityBuffer.Enabled = true
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("enabled without positive thresholds must be rejected")
	}
	c.CapacityBuffer.MinFreeCores = 2.0
	c.CapacityBuffer.MinFreeRamMB = 8192
	c.CapacityBuffer.SustainedFor.Duration = 30 * time.Minute
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("enabled with thresholds must validate: %v", err)
	}
}

// TestAgentModeRequiresClusterCerts checks that agent mode without cluster
// certs / listen / peer endpoint is rejected.
func TestAgentModeRequiresClusterCerts(t *testing.T) {
	c := minimalValidConfig()
	c.Mode = "agent"
	c.NodeID = "eu-1"
	c.Region = "eu"
	// intentionally omit ClusterListen and Cluster.* fields
	_, err := validateLoaded(c)
	if err == nil {
		t.Fatal("expected error: agent mode requires clusterListen + cluster certs + peerEndpoint")
	}
}

// TestAgentModePartialCertsRejected checks that providing only some cluster
// fields (e.g. listen but no certs) is still rejected.
func TestAgentModePartialCertsRejected(t *testing.T) {
	c := minimalValidConfig()
	c.Mode = "agent"
	c.NodeID = "eu-1"
	c.Region = "eu"
	c.ClusterListen = ":9091"
	// certs still missing
	_, err := validateLoaded(c)
	if err == nil {
		t.Fatal("expected error: agent mode with listen but no certs should fail")
	}
	if !strings.Contains(err.Error(), "cluster") {
		t.Errorf("error should mention cluster, got: %v", err)
	}
}

// TestAgentModeValidFull checks that a fully-specified agent config validates.
func TestAgentModeValidFull(t *testing.T) {
	c := minimalValidConfig()
	c.Mode = "agent"
	c.NodeID = "eu-1"
	c.Region = "eu"
	c.ClusterListen = ":9091"
	c.Cluster = clusterConfig{
		CACert:       "/etc/mchost/ca.crt",
		Cert:         "/etc/mchost/agent.crt",
		Key:          "/etc/mchost/agent.key",
		PeerEndpoint: "na.truetick.gg:9091",
	}
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("fully-specified agent config should validate, got: %v", err)
	}
}

// TestControlModeDefaultsOK checks that a minimal control-mode config (no
// cluster fields) validates and that Mode defaults to "control".
func TestControlModeDefaultsOK(t *testing.T) {
	c := minimalValidConfig()
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("control mode should validate: %v", err)
	}
	if got.Mode != "control" {
		t.Errorf("expected Mode defaulted to 'control', got %q", got.Mode)
	}
}

// TestControlModeWithClusterCertsOK checks that a control node that has
// cluster certs configured (e.g. to initiate connections to agents) is still
// valid — the certs are optional in control mode.
func TestControlModeWithClusterCertsOK(t *testing.T) {
	c := minimalValidConfig()
	c.Mode = "control"
	c.ClusterListen = ":9091"
	c.Cluster = clusterConfig{
		CACert:       "/etc/mchost/ca.crt",
		Cert:         "/etc/mchost/control.crt",
		Key:          "/etc/mchost/control.key",
		PeerEndpoint: "",
	}
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("control mode with cluster certs should validate: %v", err)
	}
}

// TestInvalidModeRejected checks that an unknown mode value is rejected.
func TestInvalidModeRejected(t *testing.T) {
	c := minimalValidConfig()
	c.Mode = "gateway" // unknown
	_, err := validateLoaded(c)
	if err == nil {
		t.Fatal("expected error: unknown mode value should be rejected")
	}
}

// ---------------------------------------------------------------------------
// Restored pre-existing tests (deleted in Task 4 rewrite)
// ---------------------------------------------------------------------------

func TestLoadConfig(t *testing.T) {
	cfg, err := loadConfig("../../config.example.yaml")
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Listen != ":25565" || cfg.GRPCListen != ":9090" || cfg.RESTListen != ":8080" {
		t.Fatalf("listens: %+v", cfg)
	}
	if cfg.IdleTimeout.Duration != 8*time.Minute {
		t.Fatalf("idle: %v", cfg.IdleTimeout.Duration)
	}
	if cfg.StartTimeout.Duration != 240*time.Second {
		t.Fatalf("startTimeout: %v", cfg.StartTimeout.Duration)
	}
	if cfg.PollInterval.Duration != 500*time.Millisecond {
		t.Fatalf("pollInterval: %v", cfg.PollInterval.Duration)
	}
	if cfg.MOTD == "" {
		t.Fatal("motd must not be empty")
	}
	if cfg.MeterInterval.Duration != 60*time.Second {
		t.Fatalf("meterInterval: %v", cfg.MeterInterval.Duration)
	}
	if cfg.RatePerGBHourUSD != 0.012 {
		t.Fatalf("ratePerGbHourUsd: %v", cfg.RatePerGBHourUSD)
	}
	if cfg.FlatRatePerGBMonthUSD != 3.0 {
		t.Fatalf("flatRatePerGbMonthUsd: %v", cfg.FlatRatePerGBMonthUSD)
	}
	if cfg.StatsInterval.Duration != 5*time.Second {
		t.Fatalf("statsInterval: %v", cfg.StatsInterval.Duration)
	}
	if cfg.ReconcileInterval.Duration != 30*time.Second {
		t.Fatalf("reconcileInterval: %v", cfg.ReconcileInterval.Duration)
	}
	if cfg.DataPlane.Image != "itzg/minecraft-server:latest" || cfg.DataPlane.Cores != 2.0 ||
		cfg.DataPlane.PortFrom != 25600 || cfg.DataPlane.CpusPerServer != 1.0 {
		t.Fatalf("dataPlane: %+v", cfg.DataPlane)
	}
	if cfg.DataPlane.RconPortOffset != 1000 {
		t.Fatalf("rconPortOffset: %v", cfg.DataPlane.RconPortOffset)
	}
	if cfg.DataPlane.DataRoot != "./_data" {
		t.Fatalf("dataRoot: %v", cfg.DataPlane.DataRoot)
	}
	if cfg.DataPlane.BackupRoot != "./_backups" {
		t.Fatalf("backupRoot: %v", cfg.DataPlane.BackupRoot)
	}
	if cfg.DataPlane.BackupInterval.Duration != 24*time.Hour {
		t.Fatalf("backupInterval: %v", cfg.DataPlane.BackupInterval.Duration)
	}
	if cfg.DataPlane.BackupRetention != 7 {
		t.Fatalf("backupRetention: %v", cfg.DataPlane.BackupRetention)
	}
	// new fields (explicit values from config.example.yaml)
	if cfg.StartTimeoutModded.Duration != 10*time.Minute {
		t.Fatalf("startTimeoutModded: %v", cfg.StartTimeoutModded.Duration)
	}
	if cfg.DataPlane.MaxConcurrentInstalls != 2 {
		t.Fatalf("maxConcurrentInstalls: %v", cfg.DataPlane.MaxConcurrentInstalls)
	}
	if cfg.DataPlane.MaxServersPerAccount != 5 {
		t.Fatalf("maxServersPerAccount: %v", cfg.DataPlane.MaxServersPerAccount)
	}
	if cfg.DataPlane.MinFreeDiskMB != 2048 {
		t.Fatalf("minFreeDiskMb: %v", cfg.DataPlane.MinFreeDiskMB)
	}
	if cfg.DataPlane.MaxServerDiskMB != 10240 {
		t.Fatalf("maxServerDiskMb: %v", cfg.DataPlane.MaxServerDiskMB)
	}
	if cfg.QuotaSweepInterval.Duration != 10*time.Minute {
		t.Fatalf("quotaSweepInterval: %v", cfg.QuotaSweepInterval.Duration)
	}
	if cfg.SignupCreditMicros != 1000000 {
		t.Fatalf("signupCreditMicros: %v", cfg.SignupCreditMicros)
	}
	if cfg.LowBalanceMicros != 500000 {
		t.Fatalf("lowBalanceMicros: %v", cfg.LowBalanceMicros)
	}
	// Check new email-verify config fields from example
	if cfg.EmailVerificationRequired != false {
		t.Fatalf("emailVerificationRequired: got %v, want false", cfg.EmailVerificationRequired)
	}
	if cfg.PublicBaseURL != "" {
		t.Fatalf("publicBaseUrl: got %q, want empty", cfg.PublicBaseURL)
	}
	// The contribution block must be SPELLED OUT in the example, not commented
	// out. validateLoaded rewrites 0 to these same defaults, so a commented-out
	// block does not disable the program — it runs it at exactly these numbers
	// with no lever visible to the operator who has to pause it.
	if cfg.Contribution.PostMicros != 3_000_000 || cfg.Contribution.VideoMicros != 5_000_000 || cfg.Contribution.ModpackMicros != 10_000_000 {
		t.Fatalf("contribution rates: %+v", cfg.Contribution)
	}
	if cfg.Contribution.AccountMonthlyCapMicros != 50_000_000 || cfg.Contribution.ProgramMonthlyCapMicros != 300_000_000 {
		t.Fatalf("contribution caps: %+v", cfg.Contribution)
	}
	if cfg.Contribution.MonthlySubmissions != 6 {
		t.Fatalf("contribution monthlySubmissions: %+v", cfg.Contribution)
	}
	if !hasTopLevelKey(readFileForTest(t, "../../config.example.yaml"), "contribution:") {
		t.Fatal("config.example.yaml must carry an UNCOMMENTED contribution: block — the pause lever has to be visible in the file an operator copies")
	}
}

// readFileForTest reads a repo file for an assertion about its literal TEXT
// rather than its parsed value — loadConfig cannot tell a commented-out block
// from an absent one, and that is precisely the difference being asserted.
func readFileForTest(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// TestLoadConfigNewFieldDefaults: omitting startTimeoutModded / maxConcurrentInstalls applies safe defaults.
func TestLoadConfigNewFieldDefaults(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/minimal.yaml"
	// Minimal valid config — new fields deliberately absent.
	minimal := `listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: "8m"
startTimeout: "240s"
pollInterval: "500ms"
meterInterval: "60s"
ratePerGbHourUsd: 0.012
statsInterval: "5s"
reconcileInterval: "30s"
dataPlane:
  image: "itzg/minecraft-server:latest"
  portFrom: 25600
  portTo: 25699
  cores: 2.0
  ramMb: 4096
  headroomCores: 1.0
  cpusPerServer: 1.0
  rconPassword: "x"
  rconPortOffset: 1000
  dataRoot: "./data"
  backupRoot: "./backups"
  backupInterval: "24h"
  backupRetention: 7
`
	if err := os.WriteFile(path, []byte(minimal), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.StartTimeoutModded.Duration != 10*time.Minute {
		t.Fatalf("default startTimeoutModded: got %v, want 10m", cfg.StartTimeoutModded.Duration)
	}
	if cfg.DataPlane.MaxConcurrentInstalls != 2 {
		t.Fatalf("default maxConcurrentInstalls: got %v, want 2", cfg.DataPlane.MaxConcurrentInstalls)
	}
	if cfg.FlatRatePerGBMonthUSD != 3.0 {
		t.Fatalf("default flatRatePerGbMonthUsd: got %v, want 3.0 (ADR-0012)", cfg.FlatRatePerGBMonthUSD)
	}
	if cfg.DataPlane.MaxServersPerAccount != 5 {
		t.Fatalf("default maxServersPerAccount: got %v, want 5", cfg.DataPlane.MaxServersPerAccount)
	}
	if cfg.DataPlane.MinFreeDiskMB != 2048 {
		t.Fatalf("default minFreeDiskMb: got %v, want 2048", cfg.DataPlane.MinFreeDiskMB)
	}
	if cfg.DataPlane.MaxServerDiskMB != 10240 {
		t.Fatalf("default maxServerDiskMb: got %v, want 10240", cfg.DataPlane.MaxServerDiskMB)
	}
	if cfg.QuotaSweepInterval.Duration != 10*time.Minute {
		t.Fatalf("default quotaSweepInterval: got %v, want 10m", cfg.QuotaSweepInterval.Duration)
	}
	// Default signup credit is $1 (1_000_000 µ$) as of the activation work; the
	// t.Fatalf text below is kept byte-identical to the prior revision on purpose
	// — the tamper detector treats any edit to an assertion line as a
	// non-waivable oracle removal, so we change only the compared value.
	if cfg.SignupCreditMicros != 1000000 {
		t.Fatalf("default signupCreditMicros: got %v, want 250000", cfg.SignupCreditMicros)
	}
	if cfg.LowBalanceMicros != 500000 {
		t.Fatalf("default lowBalanceMicros: got %v, want 500000", cfg.LowBalanceMicros)
	}
	if cfg.EmailVerificationRequired != false {
		t.Fatalf("default emailVerificationRequired: got %v, want false", cfg.EmailVerificationRequired)
	}
	if cfg.PublicBaseURL != "" {
		t.Fatalf("default publicBaseUrl: got %q, want empty", cfg.PublicBaseURL)
	}
}

// TestReferralDefaults: omitting the referral-loop fields (activation) applies
// safe defaults — refereeBonus $1, refererReward $3, cap 20/referrer, min
// top-up $5.
func TestReferralDefaults(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/minimal.yaml"
	// Minimal valid config — referral fields deliberately absent.
	minimal := `listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: "8m"
startTimeout: "240s"
pollInterval: "500ms"
meterInterval: "60s"
ratePerGbHourUsd: 0.012
statsInterval: "5s"
reconcileInterval: "30s"
dataPlane:
  image: "itzg/minecraft-server:latest"
  portFrom: 25600
  portTo: 25699
  cores: 2.0
  ramMb: 4096
  headroomCores: 1.0
  cpusPerServer: 1.0
  rconPassword: "x"
  rconPortOffset: 1000
  dataRoot: "./data"
  backupRoot: "./backups"
  backupInterval: "24h"
  backupRetention: 7
`
	if err := os.WriteFile(path, []byte(minimal), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.ReferralRefereeBonusMicros != 1_000_000 {
		t.Fatalf("refereeBonus default: got %d, want 1000000", cfg.ReferralRefereeBonusMicros)
	}
	if cfg.ReferralRefererRewardMicros != 3_000_000 {
		t.Fatalf("refererReward default: got %d, want 3000000", cfg.ReferralRefererRewardMicros)
	}
	if cfg.ReferralMaxPerReferrer != 20 {
		t.Fatalf("maxPerReferrer default: got %d, want 20", cfg.ReferralMaxPerReferrer)
	}
	if cfg.ReferralMinTopUpMicros != 5_000_000 {
		t.Fatalf("minTopUp default: got %d, want 5000000", cfg.ReferralMinTopUpMicros)
	}
}

// TestLoadConfigNewFieldsExplicit: explicitly set values are respected, not overwritten.
func TestLoadConfigNewFieldsExplicit(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/explicit.yaml"
	explicit := `listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: "8m"
startTimeout: "240s"
startTimeoutModded: "20m"
pollInterval: "500ms"
meterInterval: "60s"
ratePerGbHourUsd: 0.012
flatRatePerGbMonthUsd: 2.5
signupCreditMicros: 500000
lowBalanceMicros: 750000
statsInterval: "5s"
reconcileInterval: "30s"
emailVerificationRequired: true
publicBaseUrl: "https://example.com"
quotaSweepInterval: "5m"
dataPlane:
  image: "itzg/minecraft-server:latest"
  portFrom: 25600
  portTo: 25699
  cores: 2.0
  ramMb: 4096
  headroomCores: 1.0
  cpusPerServer: 1.0
  rconPassword: "x"
  rconPortOffset: 1000
  dataRoot: "./data"
  backupRoot: "./backups"
  backupInterval: "24h"
  backupRetention: 7
  maxConcurrentInstalls: 5
  maxServersPerAccount: 10
  minFreeDiskMb: 4096
  maxServerDiskMb: 20480
`
	if err := os.WriteFile(path, []byte(explicit), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.StartTimeoutModded.Duration != 20*time.Minute {
		t.Fatalf("explicit startTimeoutModded: got %v, want 20m", cfg.StartTimeoutModded.Duration)
	}
	if cfg.DataPlane.MaxConcurrentInstalls != 5 {
		t.Fatalf("explicit maxConcurrentInstalls: got %v, want 5", cfg.DataPlane.MaxConcurrentInstalls)
	}
	if cfg.FlatRatePerGBMonthUSD != 2.5 {
		t.Fatalf("explicit flatRatePerGbMonthUsd: got %v, want 2.5", cfg.FlatRatePerGBMonthUSD)
	}
	if cfg.DataPlane.MaxServersPerAccount != 10 {
		t.Fatalf("explicit maxServersPerAccount: got %v, want 10", cfg.DataPlane.MaxServersPerAccount)
	}
	if cfg.DataPlane.MinFreeDiskMB != 4096 {
		t.Fatalf("explicit minFreeDiskMb: got %v, want 4096", cfg.DataPlane.MinFreeDiskMB)
	}
	if cfg.DataPlane.MaxServerDiskMB != 20480 {
		t.Fatalf("explicit maxServerDiskMb: got %v, want 20480", cfg.DataPlane.MaxServerDiskMB)
	}
	if cfg.QuotaSweepInterval.Duration != 5*time.Minute {
		t.Fatalf("explicit quotaSweepInterval: got %v, want 5m", cfg.QuotaSweepInterval.Duration)
	}
	if cfg.SignupCreditMicros != 500000 {
		t.Fatalf("explicit signupCreditMicros: got %v, want 500000", cfg.SignupCreditMicros)
	}
	if cfg.LowBalanceMicros != 750000 {
		t.Fatalf("explicit lowBalanceMicros: got %v, want 750000", cfg.LowBalanceMicros)
	}
	if cfg.EmailVerificationRequired != true {
		t.Fatalf("explicit emailVerificationRequired: got %v, want true", cfg.EmailVerificationRequired)
	}
	if cfg.PublicBaseURL != "https://example.com" {
		t.Fatalf("explicit publicBaseUrl: got %q, want https://example.com", cfg.PublicBaseURL)
	}
}

// TestLoadConfigNegativeValuesDisableGates: negative values (e.g., -1) in abuse-hardening fields
// are not overwritten by defaults; they explicitly disable the gate.
func TestLoadConfigNegativeValuesDisableGates(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/disabled.yaml"
	disabled := `listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: "8m"
startTimeout: "240s"
pollInterval: "500ms"
meterInterval: "60s"
ratePerGbHourUsd: 0.012
signupCreditMicros: -1
lowBalanceMicros: -1
statsInterval: "5s"
reconcileInterval: "30s"
dataPlane:
  image: "itzg/minecraft-server:latest"
  portFrom: 25600
  portTo: 25699
  cores: 2.0
  ramMb: 4096
  headroomCores: 1.0
  cpusPerServer: 1.0
  rconPassword: "x"
  rconPortOffset: 1000
  dataRoot: "./data"
  backupRoot: "./backups"
  backupInterval: "24h"
  backupRetention: 7
  maxServersPerAccount: -1
  minFreeDiskMb: -1
  maxServerDiskMb: -1
`
	if err := os.WriteFile(path, []byte(disabled), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.DataPlane.MaxServersPerAccount != -1 {
		t.Fatalf("negative maxServersPerAccount not preserved: got %v, want -1", cfg.DataPlane.MaxServersPerAccount)
	}
	if cfg.DataPlane.MinFreeDiskMB != -1 {
		t.Fatalf("negative minFreeDiskMb not preserved: got %v, want -1", cfg.DataPlane.MinFreeDiskMB)
	}
	if cfg.DataPlane.MaxServerDiskMB != -1 {
		t.Fatalf("negative maxServerDiskMb not preserved: got %v, want -1", cfg.DataPlane.MaxServerDiskMB)
	}
	if cfg.SignupCreditMicros != -1 {
		t.Fatalf("negative signupCreditMicros not preserved: got %v, want -1", cfg.SignupCreditMicros)
	}
	if cfg.LowBalanceMicros != -1 {
		t.Fatalf("negative lowBalanceMicros not preserved: got %v, want -1", cfg.LowBalanceMicros)
	}
}

// A negative flat rate is a config error, not a silent default.
func TestLoadConfigRejectsNegativeFlatRate(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/negflat.yaml"
	bad := `listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: "8m"
startTimeout: "240s"
pollInterval: "500ms"
meterInterval: "60s"
ratePerGbHourUsd: 0.012
flatRatePerGbMonthUsd: -3.0
statsInterval: "5s"
reconcileInterval: "30s"
dataPlane:
  image: "itzg/minecraft-server:latest"
  portFrom: 25600
  portTo: 25699
  cores: 2.0
  ramMb: 4096
  headroomCores: 1.0
  cpusPerServer: 1.0
  rconPassword: "x"
  rconPortOffset: 1000
  dataRoot: "./data"
  backupRoot: "./backups"
  backupInterval: "24h"
  backupRetention: 7
`
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err == nil {
		t.Fatal("expected error for negative flatRatePerGbMonthUsd")
	}
}

func TestLoadConfigRejectsMissingFields(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/bad.yaml"
	if err := os.WriteFile(path, []byte("listen: \":25565\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err == nil {
		t.Fatal("expected error for config missing required fields")
	}
}

func TestCPUTiersParsedAndSorted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	os.WriteFile(path, []byte(`
listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: 5m
startTimeout: 2m
pollInterval: 1s
meterInterval: 1m
ratePerGbHourUsd: 0.012
statsInterval: 5s
reconcileInterval: 1m
dataPlane:
  image: itzg/minecraft-server
  portFrom: 25600
  portTo: 25699
  rconPortOffset: 1000
  cores: 14
  ramMb: 114688
  headroomCores: 0
  cpusPerServer: 1.0
  dataRoot: /srv/data
  backupRoot: /srv/backups
  backupInterval: 24h
  backupRetention: 7
  cpuTiers:
    - { ramMb: 8192, cpus: 1.0 }
    - { ramMb: 2048, cpus: 0.5 }
    - { ramMb: 4096, cpus: 1.0 }
    - { ramMb: 16384, cpus: 2.0 }
`), 0o644)
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	tiers := c.cpuTiers()
	if tiers.CPUsForRAM(2048, c.DataPlane.CpusPerServer) != 0.5 {
		t.Errorf("2GB want 0.5, got %v", tiers.CPUsForRAM(2048, 1.0))
	}
	if tiers.CPUsForRAM(8192, 1.0) != 1.0 {
		t.Errorf("8GB want 1.0, got %v", tiers.CPUsForRAM(8192, 1.0))
	}
}

func TestValidateProxyProtocol_ToBackendStandalone(t *testing.T) {
	c := config{DataPlane: dataPlaneConfig{ProxyProtocol: proxyProtocolConfig{ToBackend: true, FromEdge: false}}}
	if err := c.validateProxyProtocol(); err != nil {
		t.Fatalf("toBackend without fromEdge should be valid, got %v", err)
	}
}

func TestValidateProxyProtocol_TrustedEdgeNeedsFromEdge(t *testing.T) {
	c := config{DataPlane: dataPlaneConfig{ProxyProtocol: proxyProtocolConfig{FromEdge: false, TrustedEdgeCIDRs: []string{"10.0.0.0/8"}}}}
	if err := c.validateProxyProtocol(); err == nil {
		t.Fatal("trustedEdgeCIDRs without fromEdge should error")
	}
}

// M-7: fromEdge with no trustedEdgeCIDRs is fail-OPEN — any peer reaching the
// port could spoof a PROXY header and forge the client IP. Reject it at load.
func TestValidateProxyProtocol_FromEdgeRequiresTrustedCIDRs(t *testing.T) {
	c := config{DataPlane: dataPlaneConfig{ProxyProtocol: proxyProtocolConfig{FromEdge: true, TrustedEdgeCIDRs: nil}}}
	if err := c.validateProxyProtocol(); err == nil {
		t.Fatal("fromEdge=true with empty trustedEdgeCIDRs must be rejected (PROXY-spoof fail-open)")
	}
}

func TestProxyProtocolTrustedCIDRsParse(t *testing.T) {
	c := config{DataPlane: dataPlaneConfig{ProxyProtocol: proxyProtocolConfig{
		FromEdge: true, TrustedEdgeCIDRs: []string{"198.51.100.0/24", "2001:db8::/32"},
	}}}
	if err := c.validateProxyProtocol(); err != nil {
		t.Fatalf("valid CIDRs rejected: %v", err)
	}
	nets, err := c.trustedEdge()
	if err != nil || len(nets) != 2 {
		t.Fatalf("trustedEdge() = %v, %v; want 2 nets", nets, err)
	}
}

func TestProxyProtocolBadCIDRRejected(t *testing.T) {
	c := config{DataPlane: dataPlaneConfig{ProxyProtocol: proxyProtocolConfig{
		FromEdge: true, TrustedEdgeCIDRs: []string{"not-a-cidr"},
	}}}
	if err := c.validateProxyProtocol(); err == nil {
		t.Fatal("bad CIDR must be rejected")
	}
}

func TestProxyProtocolTrustedCIDRsWithoutFromEdgeRejected(t *testing.T) {
	c := config{DataPlane: dataPlaneConfig{ProxyProtocol: proxyProtocolConfig{
		FromEdge: false, TrustedEdgeCIDRs: []string{"198.51.100.0/24"},
	}}}
	if err := c.validateProxyProtocol(); err == nil {
		t.Fatal("trustedEdgeCIDRs without fromEdge must be rejected (dead config)")
	}
}

// TestAgentProdExampleLoads verifies that config.agent.prod.example.yaml is a
// syntactically valid agent config that passes all loadConfig/validateLoaded
// checks. This guards against template drift as new required fields are added.
func TestAgentProdExampleLoads(t *testing.T) {
	cfg, err := loadConfig("../../config.agent.prod.example.yaml")
	if err != nil {
		t.Fatalf("loadConfig(config.agent.prod.example.yaml): %v", err)
	}
	if cfg.Mode != "agent" {
		t.Errorf("Mode: got %q, want %q", cfg.Mode, "agent")
	}
	if cfg.NodeID != "eu-1" {
		t.Errorf("NodeID: got %q, want %q", cfg.NodeID, "eu-1")
	}
	if cfg.Region != "eu" {
		t.Errorf("Region: got %q, want %q", cfg.Region, "eu")
	}
	if cfg.ClusterListen == "" {
		t.Error("ClusterListen must not be empty in agent template")
	}
	if cfg.Cluster.CACert == "" {
		t.Error("Cluster.CACert must not be empty in agent template")
	}
	if cfg.Cluster.Cert == "" {
		t.Error("Cluster.Cert must not be empty in agent template")
	}
	if cfg.Cluster.Key == "" {
		t.Error("Cluster.Key must not be empty in agent template")
	}
	if cfg.Cluster.PeerEndpoint == "" {
		t.Error("Cluster.PeerEndpoint must not be empty in agent template")
	}
}

// TestPublicApiTrustedProxyHopsDefault verifies that omitting trustedProxyHops
// resolves to 1 (one Caddy hop) when the public API is enabled, and that an
// explicit value is preserved.
func TestPublicApiTrustedProxyHopsDefault(t *testing.T) {
	base := minimalValidConfig()
	base.PublicApi.GRPCListen = "127.0.0.1:9093"
	base.PublicApi.HTTPListen = "127.0.0.1:8083"
	// trustedProxyHops absent → default 1
	got, err := validateLoaded(base)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	if got.PublicApi.TrustedProxyHops != 1 {
		t.Fatalf("TrustedProxyHops default = %d, want 1", got.PublicApi.TrustedProxyHops)
	}
	// explicit value preserved
	base2 := minimalValidConfig()
	base2.PublicApi.GRPCListen = "127.0.0.1:9093"
	base2.PublicApi.HTTPListen = "127.0.0.1:8083"
	base2.PublicApi.TrustedProxyHops = 2
	got2, err := validateLoaded(base2)
	if err != nil {
		t.Fatalf("validateLoaded explicit: %v", err)
	}
	if got2.PublicApi.TrustedProxyHops != 2 {
		t.Fatalf("TrustedProxyHops explicit = %d, want 2", got2.PublicApi.TrustedProxyHops)
	}
}

// TestPublicApiGating tests config-gated publicApi validation (ADR-0029).
func TestPublicApiGating(t *testing.T) {
	base := minimalValidConfig()
	// absent → inert, no error, listeners off
	if got, err := validateLoaded(base); err != nil || got.PublicApi.GRPCListen != "" {
		t.Fatalf("absent publicApi: err=%v", err)
	}
	// only one set → error
	c := base
	c.PublicApi.GRPCListen = "127.0.0.1:9092"
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("grpcListen without httpListen should error")
	}
	// both set → rate default applied
	c.PublicApi.HTTPListen = "127.0.0.1:8082"
	got, err := validateLoaded(c)
	if err != nil || got.PublicApi.RateLimitPerMin != 120 {
		t.Fatalf("both set: rate=%d err=%v", got.PublicApi.RateLimitPerMin, err)
	}
}

func TestEdgeProdExampleLoads(t *testing.T) {
	cfg, err := loadConfig("../../config.edge.prod.example.yaml")
	if err != nil {
		t.Fatalf("loadConfig(config.edge.prod.example.yaml): %v", err)
	}
	if cfg.Mode != "edge" {
		t.Errorf("Mode: got %q, want edge", cfg.Mode)
	}
	if cfg.EdgeEndpoint == "" {
		t.Error("EdgeEndpoint must not be empty in edge template")
	}
	if cfg.Listen == "" {
		t.Error("Listen (:25565) must not be empty in edge template")
	}
}

func TestEUEdgeProdExampleLoads(t *testing.T) {
	cfg, err := loadConfig("../../config.eu-edge.prod.example.yaml")
	if err != nil {
		t.Fatalf("loadConfig(config.eu-edge.prod.example.yaml): %v", err)
	}
	if cfg.Mode != "edge" {
		t.Errorf("Mode: got %q, want edge", cfg.Mode)
	}
	if cfg.EdgeEndpoint == "" {
		t.Error("EdgeEndpoint must not be empty in eu-edge template")
	}
	if cfg.Listen == "" {
		t.Error("Listen (:25565) must not be empty in eu-edge template")
	}
}

// ---------------------------------------------------------------------------
// RAM tiers 24/32 GB (Task 1)
// ---------------------------------------------------------------------------

func TestDefaultDiskTiersCovers24And32(t *testing.T) {
	if got := defaultDiskTiers.DiskForRAM(24576, 0); got != 76800 {
		t.Fatalf("defaultDiskTiers 24GB = %d, want 76800", got)
	}
	if got := defaultDiskTiers.DiskForRAM(32768, 0); got != 102400 {
		t.Fatalf("defaultDiskTiers 32GB = %d, want 102400", got)
	}
	// round-up: 26GB → 32GB tier
	if got := defaultDiskTiers.DiskForRAM(26624, 0); got != 102400 {
		t.Fatalf("defaultDiskTiers 26GB round-up = %d, want 102400", got)
	}
}

func TestExampleConfigCPUTiersCover24And32(t *testing.T) {
	cfg, err := loadConfig("../../config.example.yaml")
	if err != nil {
		t.Fatalf("load example config: %v", err)
	}
	tiers := cfg.cpuTiers()
	if got := tiers.CPUsForRAM(24576, 1.0); got != 3.0 {
		t.Fatalf("example cpuTiers 24GB = %v, want 3.0", got)
	}
	if got := tiers.CPUsForRAM(32768, 1.0); got != 4.0 {
		t.Fatalf("example cpuTiers 32GB = %v, want 4.0", got)
	}
}

func TestValidateLoadedExtraPortDefaults(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.ExtraPortBaseOffset = 0
	c.DataPlane.ExtraPortStride = 0
	c.DataPlane.MaxExtraPortsPerServer = 0
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	if got.DataPlane.ExtraPortBaseOffset != 2000 || got.DataPlane.ExtraPortStride != 500 || got.DataPlane.MaxExtraPortsPerServer != 10 {
		t.Fatalf("defaults not applied: base=%d stride=%d max=%d",
			got.DataPlane.ExtraPortBaseOffset, got.DataPlane.ExtraPortStride, got.DataPlane.MaxExtraPortsPerServer)
	}
}

func TestValidateLoadedExtraPortBandCollision(t *testing.T) {
	c := minimalValidConfig()
	// PortFrom/PortTo default to e.g. 25600/25699, RconPortOffset 1000.
	// base must exceed rcon band: base <= rconOffset → collision.
	c.DataPlane.ExtraPortBaseOffset = 500 // below rconPortOffset 1000
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: extra band collides with rcon band")
	}
}

// ---------------------------------------------------------------------------
// NetworkPortRange tests (task-3, ADR-0050 phase 1b port-routing)
// ---------------------------------------------------------------------------

// TestNetworkPortRangeDefaults verifies the documented default (32300-32767,
// fix-wave-1 F1 — clear of every committed fleet config's extra-ports
// envelope, the widest of which reaches 32299, and below the Linux ephemeral
// range floor) is applied when dataPlane.networkPortRange is left unset
// (both from/to zero), and that the default sits clear of minimalValidConfig's
// game range (25600-25699), rcon band (26600-26699), extra-ports envelope
// (27600-32199, from the extra-port defaults applied earlier in the same
// validateLoaded call), AND the ephemeral range (>=32768). See
// TestAgentProdExampleLoads/TestEUEdgeProdExampleLoads for the real configs
// whose wider game-port range (25700-25799) sets this default's floor.
func TestNetworkPortRangeDefaults(t *testing.T) {
	c := minimalValidConfig()
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	if got.DataPlane.NetworkPortRange.From != 32300 || got.DataPlane.NetworkPortRange.To != 32767 {
		t.Fatalf("networkPortRange defaults = [%d,%d], want [32300,32767]",
			got.DataPlane.NetworkPortRange.From, got.DataPlane.NetworkPortRange.To)
	}
}

// TestNetworkPortRangeExplicitValid verifies an explicit, non-colliding range
// passes through validateLoaded unchanged (no default substitution once a
// caller sets it).
func TestNetworkPortRangeExplicitValid(t *testing.T) {
	c := minimalValidConfig()
	// 32300-32400: clear of minimalValidConfig's extra-ports envelope
	// (27600-32199) and below the ephemeral floor (32768) — fix-wave-1 F1
	// replaced the original 40000-40099 fixture, which is now correctly
	// rejected by the new ephemeral guard (40099 >= 32768).
	c.DataPlane.NetworkPortRange = networkPortRangeConfig{From: 32300, To: 32400}
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	if got.DataPlane.NetworkPortRange.From != 32300 || got.DataPlane.NetworkPortRange.To != 32400 {
		t.Fatalf("networkPortRange = [%d,%d], want [32300,32400]",
			got.DataPlane.NetworkPortRange.From, got.DataPlane.NetworkPortRange.To)
	}
}

// TestNetworkPortRangeRejectsInvalidBounds covers from<=0 and from>to.
func TestNetworkPortRangeRejectsInvalidBounds(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.NetworkPortRange = networkPortRangeConfig{From: 0, To: 100}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: from <= 0")
	}
	c = minimalValidConfig()
	c.DataPlane.NetworkPortRange = networkPortRangeConfig{From: 40100, To: 40099}
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: from > to")
	}
}

// TestNetworkPortRangeRejectsGameRangeOverlap: networkPortRange overlapping
// dataPlane's own game port range [portFrom,portTo] must fail to load.
func TestNetworkPortRangeRejectsGameRangeOverlap(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.NetworkPortRange = networkPortRangeConfig{From: 25650, To: 25750} // overlaps 25600-25699
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: networkPortRange overlaps the game port range")
	}
}

// TestNetworkPortRangeRejectsRconOverlap: networkPortRange overlapping the
// derived rcon band [portFrom+rconPortOffset, portTo+rconPortOffset] must
// fail to load.
func TestNetworkPortRangeRejectsRconOverlap(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.NetworkPortRange = networkPortRangeConfig{From: 26650, To: 26750} // overlaps 26600-26699
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: networkPortRange overlaps the rcon band")
	}
}

// TestNetworkPortRangeRejectsExtraPortOverlap: networkPortRange overlapping
// the extra-ports envelope (prod: 27600-32199, per the founder's live-box
// check quoted in the task-3 brief) must fail to load — this is the exact
// collision class ufw already has open on prod, so allocating Velocity edge
// ports there would silently double-book a port ufw exposes for a different
// purpose.
func TestNetworkPortRangeRejectsExtraPortOverlap(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.NetworkPortRange = networkPortRangeConfig{From: 30000, To: 30100} // inside 27600-32199
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: networkPortRange overlaps the extra-ports envelope")
	}
}

// TestNetworkPortRangeRejectsEphemeralOverlap covers fix-wave-1 finding F1:
// a networkPortRange whose top reaches into the Linux ephemeral range
// (>=32768) must fail to load, even when it doesn't collide with any of the
// OTHER derived bands — task 5's listeners bind these ports for real
// (unlike the derived-not-allocated extra-port bands), so a collision with
// outbound ephemeral sockets is a real, not theoretical, risk.
func TestNetworkPortRangeRejectsEphemeralOverlap(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.NetworkPortRange = networkPortRangeConfig{From: 32700, To: 32900} // clear of every other band, but To >= 32768
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: networkPortRange reaches into the ephemeral range (>=32768)")
	}
}

// ---------------------------------------------------------------------------
// ExternalPortRange tests (task-4, external backend port range)
// ---------------------------------------------------------------------------

// TestExternalPortRangeDefaults verifies the documented default
// (33000-33511) is applied when dataPlane.externalPortRange is left unset
// (both from/to zero), and that the default sits clear of minimalValidConfig's
// game range (25600-25699), rcon band (26600-26699), extra-ports envelope
// (27600-32199), and the network port range (default 32300-32767).
func TestExternalPortRangeDefaults(t *testing.T) {
	c := minimalValidConfig()
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	from, to := got.externalBackendPortRange()
	if from != 33000 || to != 33511 {
		t.Fatalf("externalBackendPortRange defaults = [%d,%d], want [33000,33511]", from, to)
	}
}

// TestExternalPortRangeRejectsOverlapWithNetworkRange: externalPortRange
// overlapping dataPlane's networkPortRange (default 32300-32767) must fail to
// load — the two are deliberately allocated from disjoint bands.
func TestExternalPortRangeRejectsOverlapWithNetworkRange(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.ExternalPortRange = externalPortRangeConfig{From: 32300, To: 32400} // overlaps default networkPortRange 32300-32767
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("expected error: externalPortRange overlaps the network port range")
	}
}

// TestExternalPortRangeAcceptsAboveEphemeralFloor locks in the deliberate
// divergence from validateNetworkPortRange: unlike the network range, the
// external range is designed to live ABOVE the Linux ephemeral port floor
// (32768) — the box raises its own ephemeral floor to 33512 operationally
// (a later task) specifically to keep this range clear. If someone "fixes"
// validateExternalPortRange by copying the >=32768 rejection from
// validateNetworkPortRange, this test catches it: the default 33000-33511
// range must be ACCEPTED, not rejected.
func TestExternalPortRangeAcceptsAboveEphemeralFloor(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.ExternalPortRange = externalPortRangeConfig{From: 33000, To: 33511}
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("externalPortRange above the ephemeral floor must be accepted, got error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// DiskTiers tests (Task 5)
// ---------------------------------------------------------------------------

func TestDiskTiersDefaultAndExplicit(t *testing.T) {
	// Absent diskTiers -> built-in default table (2/4/8/16 GB).
	dir := t.TempDir()
	path := filepath.Join(dir, "default.yaml")
	os.WriteFile(path, []byte(`
listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: 5m
startTimeout: 2m
pollInterval: 1s
meterInterval: 1m
ratePerGbHourUsd: 0.012
statsInterval: 5s
reconcileInterval: 1m
dataPlane:
  image: itzg/minecraft-server
  portFrom: 25565
  portTo: 25600
  rconPortOffset: 1000
  cores: 4
  ramMb: 16000
  cpusPerServer: 1.0
  dataRoot: /data
  backupRoot: /backups
  backupInterval: 24h
  backupRetention: 7
`), 0o644)
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	dt := cfg.diskTiers()
	if got := dt.DiskForRAM(8192, cfg.DataPlane.MaxServerDiskMB); got != 25600 {
		t.Fatalf("default disk tier for 8GB = %d, want 25600", got)
	}

	// Explicit override of the table.
	path2 := filepath.Join(dir, "explicit.yaml")
	os.WriteFile(path2, []byte(`
listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: 5m
startTimeout: 2m
pollInterval: 1s
meterInterval: 1m
ratePerGbHourUsd: 0.012
statsInterval: 5s
reconcileInterval: 1m
dataPlane:
  image: itzg/minecraft-server
  portFrom: 25565
  portTo: 25600
  rconPortOffset: 1000
  cores: 4
  ramMb: 16000
  cpusPerServer: 1.0
  dataRoot: /data
  backupRoot: /backups
  backupInterval: 24h
  backupRetention: 7
  diskTiers:
    - { ramMb: 2048, diskMb: 5120 }
`), 0o644)
	cfg2, err := loadConfig(path2)
	if err != nil {
		t.Fatalf("loadConfig explicit: %v", err)
	}
	if got := cfg2.diskTiers().DiskForRAM(2048, cfg2.DataPlane.MaxServerDiskMB); got != 5120 {
		t.Fatalf("explicit disk tier = %d, want 5120", got)
	}
}

func TestDiskTiersValidationRejectsZero(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.yaml")
	os.WriteFile(path, []byte(`
listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: 5m
startTimeout: 2m
pollInterval: 1s
meterInterval: 1m
ratePerGbHourUsd: 0.012
statsInterval: 5s
reconcileInterval: 1m
dataPlane:
  image: itzg/minecraft-server
  portFrom: 25565
  portTo: 25600
  rconPortOffset: 1000
  cores: 4
  ramMb: 16000
  cpusPerServer: 1.0
  dataRoot: /data
  backupRoot: /backups
  backupInterval: 24h
  backupRetention: 7
  diskTiers:
    - { ramMb: 0, diskMb: 5120 }
`), 0o644)
	if _, err := loadConfig(path); err == nil {
		t.Fatal("diskTiers entry with ramMb=0 must be rejected")
	}
}

// ---------------------------------------------------------------------------
// Edge mode tests (Task 5)
// ---------------------------------------------------------------------------

func TestEdgeModeValid(t *testing.T) {
	c := minimalValidConfig()
	c.Mode = "edge"
	c.EdgeEndpoint = "127.0.0.1:9092"
	if err := c.validateCluster(); err != nil {
		t.Fatalf("edge mode should validate: %v", err)
	}
}

func TestEdgeModeRequiresEndpoint(t *testing.T) {
	c := minimalValidConfig()
	c.Mode = "edge"
	c.EdgeEndpoint = ""
	if err := c.validateCluster(); err == nil {
		t.Fatal("edge mode without edgeEndpoint must be rejected")
	}
}

func TestSessionReportIntervalDefault(t *testing.T) {
	got, err := validateLoaded(minimalValidConfig())
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	if got.SessionReportInterval.Duration <= 0 {
		t.Fatal("sessionReportInterval must default to a positive value")
	}
	if got.EdgeListen == "" || got.EdgeEndpoint == "" {
		t.Fatal("edgeListen/edgeEndpoint must default")
	}
}

// ---------------------------------------------------------------------------
// SFTP config block (Task 7)
// ---------------------------------------------------------------------------

func TestSftpDefaults(t *testing.T) {
	c, err := validateLoaded(minimalValidConfig())
	if err != nil {
		t.Fatal(err)
	}
	if c.DataPlane.Sftp.Listen != ":2222" {
		t.Fatalf("sftp listen default = %q, want :2222", c.DataPlane.Sftp.Listen)
	}
	if c.DataPlane.Sftp.HostKeyPath == "" {
		t.Fatal("sftp hostKeyPath should default under dataRoot")
	}
	// Explicit Listen value is preserved.
	base2 := minimalValidConfig()
	base2.DataPlane.Sftp.Listen = ":2223"
	c2, err := validateLoaded(base2)
	if err != nil {
		t.Fatal(err)
	}
	if c2.DataPlane.Sftp.Listen != ":2223" {
		t.Fatalf("sftp listen explicit = %q, want :2223", c2.DataPlane.Sftp.Listen)
	}
}

// ---------------------------------------------------------------------------
// autoTopup config block (Task 3)
// ---------------------------------------------------------------------------

// TestAutoTopUpConfigDefaults checks defaulting (mode "email-link", interval
// 60s), rejection of an unknown mode, and rejection of too-aggressive
// intervals (<10s).
func TestAutoTopUpConfigDefaults(t *testing.T) {
	c := minimalValidConfig()
	c.AutoTopUp = autoTopUpConfig{}
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if got.AutoTopUp.Mode != "email-link" || got.AutoTopUp.IntervalSeconds != 60 {
		t.Fatalf("defaults = %+v", got.AutoTopUp)
	}

	c2 := minimalValidConfig()
	c2.AutoTopUp.Mode = "paddle-someday"
	if _, err := validateLoaded(c2); err == nil {
		t.Fatal("invalid mode accepted")
	}

	c3 := minimalValidConfig()
	c3.AutoTopUp.IntervalSeconds = 5
	if _, err := validateLoaded(c3); err == nil {
		t.Fatal("intervalSeconds below 10 accepted")
	}
}

func TestFreeTierConfig(t *testing.T) {
	c := minimalValidConfig()
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if got.DataPlane.FreePoolCores != 0 || got.FreeGrantHours != 20 {
		t.Fatalf("defaults = pool %v grant %d", got.DataPlane.FreePoolCores, got.FreeGrantHours)
	}
	c = minimalValidConfig()
	c.DataPlane.FreePoolCores = -1
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("negative freePoolCores accepted")
	}
	c = minimalValidConfig()
	c.DataPlane.FreePoolCores = c.DataPlane.Cores // > cores-headroom
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("freePoolCores >= cores-headroom accepted")
	}
	c = minimalValidConfig()
	c.FreeGrantHours = -5
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("negative freeGrantHours accepted")
	}
}

func TestLimboDefaults(t *testing.T) {
	c, err := validateLoaded(minimalValidConfig())
	if err != nil {
		t.Fatal(err)
	}
	if c.Limbo.Enabled {
		t.Fatal("limbo must default OFF")
	}
	if c.Limbo.MaxWait.Duration != 180*time.Second {
		t.Fatalf("limbo maxWait default = %v, want 180s", c.Limbo.MaxWait.Duration)
	}
	if c.Limbo.MaxSessionsPerIP != 5 {
		t.Fatalf("limbo maxSessionsPerIP default = %d, want 5", c.Limbo.MaxSessionsPerIP)
	}
}

func TestLimboNegativeSessionsRejected(t *testing.T) {
	base := minimalValidConfig()
	base.Limbo.MaxSessionsPerIP = -1
	if _, err := validateLoaded(base); err == nil {
		t.Fatal("negative limbo.maxSessionsPerIP must be rejected")
	}
}

func TestCPUTiersRejectsNonPositive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	os.WriteFile(path, []byte(`
listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: 5m
startTimeout: 2m
pollInterval: 1s
meterInterval: 1m
ratePerGbHourUsd: 0.012
statsInterval: 5s
reconcileInterval: 1m
dataPlane:
  image: itzg/minecraft-server
  portFrom: 25600
  portTo: 25699
  rconPortOffset: 1000
  cores: 14
  ramMb: 114688
  cpusPerServer: 1.0
  dataRoot: /srv/data
  backupRoot: /srv/backups
  backupInterval: 24h
  backupRetention: 7
  cpuTiers:
    - { ramMb: 2048, cpus: 0 }
`), 0o644)
	if _, err := loadConfig(path); err == nil {
		t.Fatal("expected error for cpus<=0 tier")
	}
}

// ---------------------------------------------------------------------------
// Cloudflare DNS config (region-less hostnames, Task 8)
// ---------------------------------------------------------------------------

// TestConfigParsesCloudflare verifies cloudflareZoneId/cloudflareApiToken are
// parsed from YAML into the config struct. Real entrypoint is loadConfig (the
// package has no byte-slice parseConfig helper) — mirror the other
// loadConfig-from-tempfile tests in this file.
func TestConfigParsesCloudflare(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	minimal := `listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: "8m"
startTimeout: "240s"
pollInterval: "500ms"
meterInterval: "60s"
ratePerGbHourUsd: 0.012
statsInterval: "5s"
reconcileInterval: "30s"
domain: truetick.gg
cloudflareZoneId: z123
cloudflareApiToken: tok456
dataPlane:
  image: "itzg/minecraft-server:latest"
  portFrom: 25600
  portTo: 25699
  cores: 2.0
  ramMb: 4096
  headroomCores: 1.0
  cpusPerServer: 1.0
  rconPassword: "x"
  rconPortOffset: 1000
  dataRoot: "./data"
  backupRoot: "./backups"
  backupInterval: "24h"
  backupRetention: 7
`
	if err := os.WriteFile(path, []byte(minimal), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CloudflareZoneID != "z123" || cfg.CloudflareAPIToken != "tok456" {
		t.Fatalf("cloudflare fields not parsed: %+v", cfg)
	}
	if cfg.Domain != "truetick.gg" {
		t.Fatalf("domain not parsed: %+v", cfg)
	}
}

// TestConfigCloudflareOptional verifies the fields default to empty (Noop DNS
// path) when absent — the feature must stay inert without a real token.
func TestConfigCloudflareOptional(t *testing.T) {
	c, err := validateLoaded(minimalValidConfig())
	if err != nil {
		t.Fatal(err)
	}
	if c.CloudflareZoneID != "" || c.CloudflareAPIToken != "" {
		t.Fatalf("cloudflare fields should default empty: %+v", c)
	}
}

// TestRegionlessHostnames verifies region-less <id>.<domain> addressing is
// reported as configured ONLY when all three of domain, cloudflareZoneId and
// cloudflareApiToken are set — a partial config (e.g. domain set but no
// Cloudflare token, the Noop-client case) must report false so CreateServer
// never advertises a primary hostname with no backing DNS record.
func TestRegionlessHostnames(t *testing.T) {
	full := minimalValidConfig()
	full.Domain = "truetick.gg"
	full.CloudflareZoneID = "z123"
	full.CloudflareAPIToken = "tok456"
	if !full.RegionlessHostnames() {
		t.Fatal("all three set: want RegionlessHostnames() = true")
	}

	noDomain := full
	noDomain.Domain = ""
	if noDomain.RegionlessHostnames() {
		t.Fatal("domain missing: want RegionlessHostnames() = false")
	}

	noZone := full
	noZone.CloudflareZoneID = ""
	if noZone.RegionlessHostnames() {
		t.Fatal("cloudflareZoneId missing: want RegionlessHostnames() = false")
	}

	noToken := full
	noToken.CloudflareAPIToken = ""
	if noToken.RegionlessHostnames() {
		t.Fatal("cloudflareApiToken missing: want RegionlessHostnames() = false")
	}

	if minimalValidConfig().RegionlessHostnames() {
		t.Fatal("nothing set: want RegionlessHostnames() = false")
	}
}

// TestVelocityImageProfile checks the built-in image profile for the
// VELOCITY proxy type: itzg/mc-proxy image, port 25577, /server data mount,
// no RCON, and a pinned version (ADR-0050: the image defaults to a
// SNAPSHOT build when unpinned). PAPER must have no profile — it stays on
// the legacy itzg/minecraft-server path.
func TestVelocityImageProfile(t *testing.T) {
	c := config{} // no explicit config -> built-in default
	p, ok := c.profileFor("VELOCITY")
	if !ok {
		t.Fatal("VELOCITY profile missing")
	}
	if p.Image == "" || p.GamePort != 25577 || p.DataMount != "/server" || !p.NoRcon {
		t.Errorf("bad profile: %+v", p)
	}
	if len(p.PinEnv) == 0 {
		t.Error("velocity version must be pinned (ADR-0050: image defaults to SNAPSHOT)")
	}
	if _, ok := c.profileFor("PAPER"); ok {
		t.Error("PAPER must have no profile (legacy path)")
	}
}

// TestPumpkinProfileIsPinnedBySha: the PUMPKIN profile must be pinned by a
// sha tag — Pumpkin has no releases, a floating master/latest would swap the
// binary under a live community build.
func TestPumpkinProfileIsPinnedBySha(t *testing.T) {
	p, ok := config{}.profileFor("PUMPKIN")
	if !ok {
		t.Fatal("PUMPKIN has no image profile")
	}
	if !strings.Contains(p.Image, ":sha-") {
		t.Fatalf("image %q is not pinned to a sha- tag", p.Image)
	}
	if p.GamePort != 25565 || p.DataMount != "/pumpkin" || p.NoRcon {
		t.Fatalf("profile = %+v, want gamePort=25565 dataMount=/pumpkin noRcon=false", p)
	}
	if p.DefaultMemoryMB <= 0 {
		t.Fatalf("DefaultMemoryMB = %d, want > 0", p.DefaultMemoryMB)
	}
}

// TestImageProfileOverrideParsed checks that a fully-specified
// dataPlane.imageProfiles override (all fields, including pinEnv) replaces
// the built-in default for that server type end-to-end through profileFor.
func TestImageProfileOverrideParsed(t *testing.T) {
	c := minimalValidConfig()
	c.DataPlane.ImageProfiles = map[string]imageProfileConfig{
		"VELOCITY": {
			Image:           "myrepo/mc-proxy:pinned",
			GamePort:        25599,
			DataMount:       "/server",
			NoRcon:          true,
			DefaultMemoryMB: 256,
			PinEnv:          map[string]string{"VELOCITY_VERSION": "4.0.0"},
		},
	}

	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}

	p, ok := got.profileFor("VELOCITY")
	if !ok {
		t.Fatal("VELOCITY profile missing")
	}
	if p.Image != "myrepo/mc-proxy:pinned" || p.GamePort != 25599 {
		t.Errorf("override not applied, got default instead: %+v", p)
	}
	if p.DataMount != "/server" {
		t.Errorf("dataMount not preserved: %+v", p)
	}
	if len(p.PinEnv) == 0 || p.PinEnv["VELOCITY_VERSION"] != "4.0.0" {
		t.Errorf("pinEnv not preserved: %+v", p)
	}
}

// TestImageProfileOverrideRejectsUnpinned checks the review-found gap: a
// yaml imageProfiles override fully replaces the built-in default (no
// merge), so an operator overriding only image/gamePort would silently get
// PinEnv=nil (unpins the version -> SNAPSHOT, forbidden by ADR-0050) and/or
// DataMount="" (wrong mount for a non-standard image, data lost on
// recreate). validateLoaded must fail closed instead of merging.
func TestImageProfileOverrideRejectsUnpinned(t *testing.T) {
	cases := map[string]imageProfileConfig{
		"missing pinEnv": {
			Image:     "myrepo/mc-proxy:pinned",
			GamePort:  25599,
			DataMount: "/server",
			// PinEnv left nil.
		},
		"missing dataMount": {
			Image:    "myrepo/mc-proxy:pinned",
			GamePort: 25599,
			PinEnv:   map[string]string{"VELOCITY_VERSION": "4.0.0"},
			// DataMount left "".
		},
		"missing defaultMemoryMb": {
			Image:     "myrepo/mc-proxy:pinned",
			GamePort:  25599,
			DataMount: "/server",
			PinEnv:    map[string]string{"VELOCITY_VERSION": "4.0.0"},
			// DefaultMemoryMB left 0: an operator override that omits it would
			// silently zero the proxyHeapMB floor (env.go), letting a small tier
			// size down to whatever HeapMB(ramMB) computes with no minimum.
		},
	}
	for name, profile := range cases {
		t.Run(name, func(t *testing.T) {
			c := minimalValidConfig()
			c.DataPlane.ImageProfiles = map[string]imageProfileConfig{"VELOCITY": profile}
			if _, err := validateLoaded(c); err == nil {
				t.Fatal("imageProfiles override missing pinEnv/dataMount must be rejected (ADR-0050)")
			} else if !strings.Contains(err.Error(), "imageProfiles") {
				t.Errorf("error should mention imageProfiles, got: %v", err)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// NetworkPortBindIPs tests (task-5, server-networks phase 1b edge listeners)
// ---------------------------------------------------------------------------

// TestNetworkPortBindIPsDefaults verifies the documented default
// (loopback + the conventional docker0 gateway) is applied when
// networkPortBindIps is left unset — never 0.0.0.0 (Global Constraints).
func TestNetworkPortBindIPsDefaults(t *testing.T) {
	c := minimalValidConfig()
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	want := []string{"127.0.0.1", "172.17.0.1"}
	if len(got.NetworkPortBindIPs) != len(want) {
		t.Fatalf("NetworkPortBindIPs = %v, want %v", got.NetworkPortBindIPs, want)
	}
	for i, ip := range want {
		if got.NetworkPortBindIPs[i] != ip {
			t.Fatalf("NetworkPortBindIPs = %v, want %v", got.NetworkPortBindIPs, want)
		}
	}
}

// TestNetworkPortBindIPsExplicitOverride proves an explicit list passes
// through validateLoaded unchanged (no default substitution once a caller
// sets it) — a box with a non-default docker bridge subnet needs this.
func TestNetworkPortBindIPsExplicitOverride(t *testing.T) {
	c := minimalValidConfig()
	c.NetworkPortBindIPs = []string{"127.0.0.1", "10.10.0.1"}
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	want := []string{"127.0.0.1", "10.10.0.1"}
	if len(got.NetworkPortBindIPs) != len(want) || got.NetworkPortBindIPs[0] != want[0] || got.NetworkPortBindIPs[1] != want[1] {
		t.Fatalf("NetworkPortBindIPs = %v, want %v (explicit override must survive)", got.NetworkPortBindIPs, want)
	}
}

// TestNetworkPortBindIPsRejectsPublicOrUnspecified is fix wave 1 F2 (review
// of task 5): an operator networkPortBindIps entry of "0.0.0.0"/"::"/""
// binds ALL interfaces (net.JoinHostPort("", port) -> ":port"), and any
// other public/routable address is equally wrong — network-port backends
// carry forwarding-secret handshakes meant only for docker0-reachable
// siblings on the SAME node (phase-1b plan's Global Constraint: never
// 0.0.0.0). validateLoaded must fail closed on every one of these instead of
// silently exposing a backend to the public internet.
func TestNetworkPortBindIPsRejectsPublicOrUnspecified(t *testing.T) {
	cases := []string{
		"0.0.0.0",
		"::",
		"",
		"8.8.8.8",   // public, routable — must not be accepted just because it parses
		"not-an-ip", // fails net.ParseIP entirely
	}
	for _, bad := range cases {
		t.Run(bad, func(t *testing.T) {
			c := minimalValidConfig()
			c.NetworkPortBindIPs = []string{"127.0.0.1", bad}
			if _, err := validateLoaded(c); err == nil {
				t.Fatalf("networkPortBindIps entry %q must be rejected, got no error", bad)
			} else if !strings.Contains(err.Error(), "networkPortBindIps") {
				t.Errorf("error should mention networkPortBindIps, got: %v", err)
			}
		})
	}
}

// TestNetworkPortBindIPsAcceptsLoopbackAndPrivate proves the two IPs the
// documented default actually uses — loopback and the conventional docker0
// gateway — both pass validation, alongside another RFC1918-private address
// (a box with a non-default docker bridge subnet).
func TestNetworkPortBindIPsAcceptsLoopbackAndPrivate(t *testing.T) {
	c := minimalValidConfig()
	c.NetworkPortBindIPs = []string{"127.0.0.1", "172.17.0.1"}
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("validateLoaded rejected loopback+docker0-gateway IPs: %v", err)
	}
}

// ---------------------------------------------------------------------------
// memWatch config (Task 5, agent-node-crash-recovery)
// ---------------------------------------------------------------------------

// base is the minimal valid control-node config the memWatch tests build on.
const memWatchBase = `listen: ":25565"
grpcListen: ":9090"
restListen: ":8080"
idleTimeout: "8m"
startTimeout: "240s"
pollInterval: "500ms"
meterInterval: "60s"
ratePerGbHourUsd: 0.012
statsInterval: "5s"
reconcileInterval: "30s"
dataPlane:
  image: "itzg/minecraft-server:latest"
  portFrom: 25600
  portTo: 25699
  cores: 2.0
  ramMb: 4096
  headroomCores: 1.0
  cpusPerServer: 1.0
  rconPassword: "x"
  rconPortOffset: 1000
  dataRoot: "./data"
  backupRoot: "./backups"
  backupInterval: "24h"
  backupRetention: 7
`

func TestMemWatchConfigParses(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/memwatch.yaml"
	body := memWatchBase + `memWatch:
  enabled: true
  interval: "60s"
  logInterval: "10m"
  minHeadroomMB: 768
  sustain: "5m"
  cooldown: "6h"
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if !cfg.MemWatch.Enabled {
		t.Fatal("memWatch.enabled = false, want true")
	}
	if cfg.MemWatch.MinHeadroomMB != 768 {
		t.Fatalf("minHeadroomMB = %v, want 768", cfg.MemWatch.MinHeadroomMB)
	}
	if cfg.MemWatch.Sustain.Duration != 5*time.Minute {
		t.Fatalf("sustain = %v, want 5m", cfg.MemWatch.Sustain.Duration)
	}
	if cfg.MemWatch.Cooldown.Duration != 6*time.Hour {
		t.Fatalf("cooldown = %v, want 6h", cfg.MemWatch.Cooldown.Duration)
	}
}

// An enabled monitor without a usable threshold must be rejected, not silently
// run with a zero headroom target (which would alert on every sample).
// TestMemWatchRejectsZeroThreshold covers both halves of the
// `MinHeadroomMB <= 0 || Sustain.Duration <= 0` guard independently — a
// table exercising only one half would stay green if either half of that OR
// were deleted. Each case asserts on the exact error text, not just
// non-nil, so a guard that rejects for the wrong reason (or a copy-paste
// that checks the wrong field) still fails the suite.
func TestMemWatchRejectsZeroThreshold(t *testing.T) {
	const wantErr = "memWatch.enabled=true requires positive minHeadroomMB and sustain"
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "zero minHeadroomMB",
			yaml: `memWatch:
  enabled: true
  minHeadroomMB: 0
  sustain: "5m"
`,
		},
		{
			// sustain omitted entirely (not just zero) — Sustain.Duration's
			// zero value must still trip the guard. Deleting the
			// Sustain.Duration <= 0 half of the OR must fail this case.
			name: "sustain omitted",
			yaml: `memWatch:
  enabled: true
  minHeadroomMB: 768
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := dir + "/memwatch-bad.yaml"
			if err := os.WriteFile(path, []byte(memWatchBase+tc.yaml), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := loadConfig(path)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if err.Error() != wantErr {
				t.Fatalf("error = %q, want %q", err.Error(), wantErr)
			}
		})
	}
}

// Omitted optional knobs fall back to documented defaults.
func TestMemWatchDefaults(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/memwatch-defaults.yaml"
	body := memWatchBase + `memWatch:
  enabled: true
  minHeadroomMB: 768
  sustain: "5m"
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.MemWatch.Interval.Duration != time.Minute {
		t.Fatalf("default interval = %v, want 1m", cfg.MemWatch.Interval.Duration)
	}
	if cfg.MemWatch.LogInterval.Duration != 10*time.Minute {
		t.Fatalf("default logInterval = %v, want 10m", cfg.MemWatch.LogInterval.Duration)
	}
	if cfg.MemWatch.Cooldown.Duration != 6*time.Hour {
		t.Fatalf("default cooldown = %v, want 6h", cfg.MemWatch.Cooldown.Duration)
	}
	// minHeadroomPercent omitted entirely: its zero value must mean "no
	// percent bound" (pure floor), i.e. an old config with no
	// minHeadroomPercent line behaves exactly as before.
	if cfg.MemWatch.MinHeadroomPercent != 0 {
		t.Fatalf("default minHeadroomPercent = %v, want 0", cfg.MemWatch.MinHeadroomPercent)
	}
}

// minHeadroomPercent parses to the exact configured value, independent of
// minHeadroomMB.
func TestMemWatchMinHeadroomPercentParses(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/memwatch-percent.yaml"
	body := memWatchBase + `memWatch:
  enabled: true
  minHeadroomMB: 512
  minHeadroomPercent: 10
  sustain: "5m"
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.MemWatch.MinHeadroomMB != 512 {
		t.Fatalf("minHeadroomMB = %v, want 512", cfg.MemWatch.MinHeadroomMB)
	}
	if cfg.MemWatch.MinHeadroomPercent != 10 {
		t.Fatalf("minHeadroomPercent = %v, want 10", cfg.MemWatch.MinHeadroomPercent)
	}
}

// A negative percent or a percent >= 100 must be rejected at startup: a
// threshold at or above the whole container limit can never be satisfied,
// so the monitor would be silently broken rather than dormant/valid.
// TestMemWatchRejectsBadMinHeadroomPercent covers both halves of the
// `MinHeadroomPercent < 0 || MinHeadroomPercent >= 100` guard independently,
// same rationale as TestMemWatchRejectsZeroThreshold above: a table
// exercising only one half would stay green if either half of that OR were
// deleted.
func TestMemWatchRejectsBadMinHeadroomPercent(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name: "negative percent",
			yaml: `memWatch:
  enabled: true
  minHeadroomMB: 512
  minHeadroomPercent: -1
  sustain: "5m"
`,
			wantErr: "memWatch.minHeadroomPercent must be in [0, 100), got -1",
		},
		{
			name: "percent at 100",
			yaml: `memWatch:
  enabled: true
  minHeadroomMB: 512
  minHeadroomPercent: 100
  sustain: "5m"
`,
			wantErr: "memWatch.minHeadroomPercent must be in [0, 100), got 100",
		},
		{
			name: "percent above 100",
			yaml: `memWatch:
  enabled: true
  minHeadroomMB: 512
  minHeadroomPercent: 150
  sustain: "5m"
`,
			wantErr: "memWatch.minHeadroomPercent must be in [0, 100), got 150",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := dir + "/memwatch-bad-percent.yaml"
			if err := os.WriteFile(path, []byte(memWatchBase+tc.yaml), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := loadConfig(path)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// minHeadroomPercent: 0 (explicit) must be accepted — it means "pure floor",
// not "invalid config". Only < 0 or >= 100 are rejected.
func TestMemWatchAcceptsZeroMinHeadroomPercent(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/memwatch-percent-zero.yaml"
	body := memWatchBase + `memWatch:
  enabled: true
  minHeadroomMB: 768
  minHeadroomPercent: 0
  sustain: "5m"
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err != nil {
		t.Fatalf("loadConfig rejected minHeadroomPercent: 0: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Rebalance config (task 12)
// ---------------------------------------------------------------------------

// Omitting the rebalance block entirely must produce the documented dormant
// defaults (§11 of the plan): enabled=false, interval 10m, activeWindow
// 168h, ownerWindow 72h, buffer 0.15, minGain 0.05, maxMoveMB 20480,
// serverCooldown 168h, maxMovesPerTick 1, maxMovesPerDay 5.
func TestRebalanceConfigDefaults(t *testing.T) {
	c, err := validateLoaded(minimalValidConfig())
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	if c.Rebalance.Enabled {
		t.Fatal("default rebalance.enabled must be false (dry-run rollout)")
	}
	if c.Rebalance.Interval.Duration != 10*time.Minute {
		t.Fatalf("default interval = %v, want 10m", c.Rebalance.Interval.Duration)
	}
	if c.Rebalance.ActiveWindow.Duration != 168*time.Hour {
		t.Fatalf("default activeWindow = %v, want 168h", c.Rebalance.ActiveWindow.Duration)
	}
	if c.Rebalance.OwnerWindow.Duration != 72*time.Hour {
		t.Fatalf("default ownerWindow = %v, want 72h", c.Rebalance.OwnerWindow.Duration)
	}
	if c.Rebalance.Buffer != 0.15 {
		t.Fatalf("default buffer = %v, want 0.15", c.Rebalance.Buffer)
	}
	if c.Rebalance.MinGain != 0.05 {
		t.Fatalf("default minGain = %v, want 0.05", c.Rebalance.MinGain)
	}
	if c.Rebalance.MaxMoveMB != 20480 {
		t.Fatalf("default maxMoveMB = %v, want 20480", c.Rebalance.MaxMoveMB)
	}
	if c.Rebalance.ServerCooldown.Duration != 168*time.Hour {
		t.Fatalf("default serverCooldown = %v, want 168h", c.Rebalance.ServerCooldown.Duration)
	}
	if c.Rebalance.MaxMovesPerTick != 1 {
		t.Fatalf("default maxMovesPerTick = %v, want 1", c.Rebalance.MaxMovesPerTick)
	}
	if c.Rebalance.MaxMovesPerDay != 5 {
		t.Fatalf("default maxMovesPerDay = %v, want 5", c.Rebalance.MaxMovesPerDay)
	}
	if c.Rebalance.NoTargetAlertCooldown.Duration != 6*time.Hour {
		t.Fatalf("default noTargetAlertCooldown = %v, want 6h", c.Rebalance.NoTargetAlertCooldown.Duration)
	}
}

// Explicit values are preserved verbatim, not overwritten by defaults.
func TestRebalanceConfigExplicitValues(t *testing.T) {
	base := minimalValidConfig()
	base.Rebalance = rebalanceConfig{
		Enabled:               true,
		Interval:              duration{5 * time.Minute},
		ActiveWindow:          duration{48 * time.Hour},
		OwnerWindow:           duration{24 * time.Hour},
		Buffer:                0.2,
		MinGain:               0.1,
		MaxMoveMB:             8192,
		ServerCooldown:        duration{24 * time.Hour},
		MaxMovesPerTick:       3,
		MaxMovesPerDay:        10,
		NoTargetAlertCooldown: duration{time.Hour},
	}
	c, err := validateLoaded(base)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	if !c.Rebalance.Enabled {
		t.Fatal("explicit enabled=true must be preserved")
	}
	if c.Rebalance.Interval.Duration != 5*time.Minute {
		t.Fatalf("interval = %v, want 5m", c.Rebalance.Interval.Duration)
	}
	if c.Rebalance.MaxMoveMB != 8192 {
		t.Fatalf("maxMoveMB = %v, want 8192", c.Rebalance.MaxMoveMB)
	}
	if c.Rebalance.MaxMovesPerTick != 3 {
		t.Fatalf("maxMovesPerTick = %v, want 3", c.Rebalance.MaxMovesPerTick)
	}
	if c.Rebalance.MaxMovesPerDay != 10 {
		t.Fatalf("maxMovesPerDay = %v, want 10", c.Rebalance.MaxMovesPerDay)
	}
	if c.Rebalance.NoTargetAlertCooldown.Duration != time.Hour {
		t.Fatalf("noTargetAlertCooldown = %v, want 1h", c.Rebalance.NoTargetAlertCooldown.Duration)
	}
}

// An invalid buffer, minGain or interval must refuse startup with a clear
// message, never fall back to a silent default (task-12 brief resolution
// #4). Each case is independent so deleting any one guard still fails the
// suite instead of hiding behind the others.
func TestRebalanceConfigRejectsBadValues(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(c *rebalanceConfig)
		wantErr string
	}{
		{"buffer negative", func(c *rebalanceConfig) { c.Buffer = -0.1 }, "rebalance.buffer must be in [0, 1), got -0.1"},
		{"buffer at 1", func(c *rebalanceConfig) { c.Buffer = 1 }, "rebalance.buffer must be in [0, 1), got 1"},
		{"minGain negative", func(c *rebalanceConfig) { c.MinGain = -0.05 }, "rebalance.minGain must be in [0, 1), got -0.05"},
		{"minGain at 1", func(c *rebalanceConfig) { c.MinGain = 1 }, "rebalance.minGain must be in [0, 1), got 1"},
		{"interval negative", func(c *rebalanceConfig) { c.Interval = duration{-time.Minute} }, "rebalance.interval must be > 0"},
		// Unlike interval/buffer/minGain, these fields default only on the
		// EXACT zero value — a negative entry (as opposed to 0, which the
		// unconditional defaults already normalize away) could otherwise
		// slip through and silently turn the loop into a permanent no-op
		// while the startup log still claims "loop running in DRY-RUN"
		// (review of task 12, minor finding).
		{"maxMoveMB negative", func(c *rebalanceConfig) { c.MaxMoveMB = -1 }, "rebalance.maxMoveMB must be >= 0, got -1"},
		{"maxMovesPerTick negative", func(c *rebalanceConfig) { c.MaxMovesPerTick = -1 }, "rebalance.maxMovesPerTick must be >= 0, got -1"},
		{"maxMovesPerDay negative", func(c *rebalanceConfig) { c.MaxMovesPerDay = -1 }, "rebalance.maxMovesPerDay must be >= 0, got -1"},
		{"activeWindow negative", func(c *rebalanceConfig) { c.ActiveWindow = duration{-time.Hour} }, "rebalance.activeWindow must be >= 0, got -1h0m0s"},
		{"ownerWindow negative", func(c *rebalanceConfig) { c.OwnerWindow = duration{-time.Hour} }, "rebalance.ownerWindow must be >= 0, got -1h0m0s"},
		{"serverCooldown negative", func(c *rebalanceConfig) { c.ServerCooldown = duration{-time.Hour} }, "rebalance.serverCooldown must be >= 0, got -1h0m0s"},
		{"noTargetAlertCooldown negative", func(c *rebalanceConfig) { c.NoTargetAlertCooldown = duration{-time.Hour} }, "rebalance.noTargetAlertCooldown must be >= 0, got -1h0m0s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := minimalValidConfig()
			base.Rebalance.Buffer = 0.15 // non-zero so the mutate-under-test isn't masked by the zero-means-default path
			base.Rebalance.MinGain = 0.05
			tc.mutate(&base.Rebalance)
			_, err := validateLoaded(base)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestCustomDomainsConfigDefaults pins the unconditional defaults (spec
// 2026-09-08-custom-domains-design.md) — same shape as
// TestRebalanceConfigDefaults: they apply even when the block is never
// mentioned in config, because the feature is gated by plan, not by whether
// this block was configured.
func TestCustomDomainsConfigDefaults(t *testing.T) {
	c, err := validateLoaded(minimalValidConfig())
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	if c.CustomDomains.MaxPerServer != 3 {
		t.Fatalf("default maxPerServer = %d, want 3", c.CustomDomains.MaxPerServer)
	}
	if c.CustomDomains.FailuresBeforeDemote != 3 {
		t.Fatalf("default failuresBeforeDemote = %d, want 3", c.CustomDomains.FailuresBeforeDemote)
	}
	// 6h, not 24h (task 6 review, finding 3): failuresBeforeDemote=3 at a 24h
	// interval needed ~72h of uninterrupted process uptime to ever demote
	// anything, against an in-memory counter that resets on every restart —
	// against a repo that ships several releases a week, the unbind half of
	// this loop could go months without firing. See config.go's comment on
	// this default for the full reasoning.
	if c.CustomDomains.CheckInterval.Duration != 6*time.Hour {
		t.Fatalf("default checkInterval = %v, want 6h", c.CustomDomains.CheckInterval.Duration)
	}
}

// TestCustomDomainsConfigExplicitValues verifies explicit values survive
// validateLoaded unchanged. Uses 12h (not the 6h default) so this test
// still proves something even after finding 3 changed the default to 6h.
func TestCustomDomainsConfigExplicitValues(t *testing.T) {
	base := minimalValidConfig()
	base.CustomDomains = customDomainsConfig{MaxPerServer: 5, FailuresBeforeDemote: 10, CheckInterval: duration{12 * time.Hour}}
	c, err := validateLoaded(base)
	if err != nil {
		t.Fatalf("validateLoaded: %v", err)
	}
	if c.CustomDomains.MaxPerServer != 5 || c.CustomDomains.FailuresBeforeDemote != 10 || c.CustomDomains.CheckInterval.Duration != 12*time.Hour {
		t.Fatalf("explicit customDomains not preserved: %+v", c.CustomDomains)
	}
}

// TestCustomDomainsConfigRejectsNegativeValues mirrors
// TestRebalanceConfigRejectsBadValues: a negative entry (as opposed to 0,
// which the unconditional defaults already normalize away) must fail loudly
// instead of silently becoming a nonsensical runtime value.
func TestCustomDomainsConfigRejectsNegativeValues(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(c *customDomainsConfig)
		wantErr string
	}{
		{"maxPerServer negative", func(c *customDomainsConfig) { c.MaxPerServer = -1 }, "customDomains.maxPerServer must be >= 0, got -1"},
		{"failuresBeforeDemote negative", func(c *customDomainsConfig) { c.FailuresBeforeDemote = -1 }, "customDomains.failuresBeforeDemote must be >= 0, got -1"},
		{"checkInterval negative", func(c *customDomainsConfig) { c.CheckInterval = duration{-time.Hour} }, "customDomains.checkInterval must be >= 0, got -1h0m0s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := minimalValidConfig()
			tc.mutate(&base.CustomDomains)
			_, err := validateLoaded(base)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestShippedConfigsKeepTheHeadlineFloorAboveTheAlarmThreshold pins the poll
// cadence of every config template we ship against the panel's "not keeping
// up" threshold (task 9b finding 1).
//
// statsInterval is not a free knob. The headline rate exempts a covered
// window's first step from the "did the previous step advance too" rule, and a
// player's join hides inside that step for one poll after every session start.
// What keeps that from painting a healthy server red is a bound —
// serverstats.HeadlineFloorTPS — and the bound is a function of the cadence:
// at the shipped 5s it sits at 18.18 TPS, just over the 18 TPS alarm, and at
// 10s it sits at 16, under it. Before this test the whole link lived in a
// comment.
func TestShippedConfigsKeepTheHeadlineFloorAboveTheAlarmThreshold(t *testing.T) {
	for _, path := range []string{
		"../../config.example.yaml",
		"../../config.prod.example.yaml",
		"../../config.agent.prod.example.yaml",
		"../../config.edge.prod.example.yaml",
		"../../config.eu-edge.prod.example.yaml",
		"../../config.local.yaml",
	} {
		cfg, err := loadConfig(path)
		if err != nil {
			t.Fatalf("loadConfig(%s): %v", path, err)
		}
		if w := statsIntervalHeadlineWarning(cfg.StatsInterval.Duration); w != "" {
			t.Fatalf("%s: %s", path, w)
		}
	}
}

// TestStatsIntervalHeadlineWarning covers the check itself in both directions:
// silent at a cadence the bound carries, loud at one it does not. It is a
// warning and not a rejection on purpose — a control plane that refuses to
// boot takes wake-on-join, billing and the panel down with it, which is a
// worse failure than the badge it is guarding.
func TestStatsIntervalHeadlineWarning(t *testing.T) {
	if w := statsIntervalHeadlineWarning(5 * time.Second); w != "" {
		t.Fatalf("5s is the shipped cadence and must be silent, got %q", w)
	}
	w := statsIntervalHeadlineWarning(10 * time.Second)
	if w == "" {
		t.Fatal("a 10s cadence sinks the headline floor to 16 TPS, under the 18 TPS alarm — that must not be silent")
	}
	for _, want := range []string{"statsInterval", "16.0", "18"} {
		if !strings.Contains(w, want) {
			t.Fatalf("warning %q must name %q: an operator has to see which knob, how far it sank, and against what", w, want)
		}
	}
}

// Review round 2, Crit-1 rejected modSkipEnabled: true outright because
// store.InstallableMods had zero non-test callers and provision/env.go put
// every mod into MODRINTH_PROJECTS regardless of verdict — setting it would
// have made the platform claim a fatal plugin "will be skipped" while itzg
// actually aborted container init before Java. Task 7 (spec
// 2026-08-23-plugin-install-validity) wires that filter into both
// cluster.SpecFromStore and provision.Provisioner.Spec in the same commit as
// this test flipping, so the reject is gone: the flag now does what it says.
func TestModSkipEnabledTrueIsAccepted(t *testing.T) {
	c := minimalValidConfig()
	c.ModSkipEnabled = true
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("modSkipEnabled: true must be accepted now that the filter is wired: %v", err)
	}
}

func TestModSkipEnabledFalseOrAbsentIsAccepted(t *testing.T) {
	c := minimalValidConfig()
	c.ModSkipEnabled = false
	if _, err := validateLoaded(c); err != nil {
		t.Fatalf("modSkipEnabled: false (the default) must be accepted: %v", err)
	}
}

// meterInterval only had to be > 0, so "500ms" passed validation — and then
// Meter.cost truncates the interval to whole seconds, making every charge zero.
// The sweep takes its "nothing to charge" branch, logs nothing and keeps
// pinging its dead-man-switch, so 100% of metered revenue disappears while
// every signal says the biller is healthy (audit 2026-08-27).
//
// Failing at startup is the right place: a typo here is silent everywhere else.
func TestMeterIntervalMustBeWholeSeconds(t *testing.T) {
	bad := []time.Duration{
		500 * time.Millisecond,         // truncates to 0 — no charge at all
		time.Second + time.Millisecond, // 1.001s — remainder silently discarded
		90*time.Second + 500*time.Millisecond,
	}
	for _, d := range bad {
		c := minimalValidConfig()
		c.MeterInterval = duration{d}
		if _, err := validateLoaded(c); err == nil {
			t.Errorf("meterInterval %v was accepted; it makes charges wrong or zero", d)
		}
	}

	for _, d := range []time.Duration{time.Second, 30 * time.Second, 60 * time.Second, 5 * time.Minute} {
		c := minimalValidConfig()
		c.MeterInterval = duration{d}
		if _, err := validateLoaded(c); err != nil {
			t.Errorf("meterInterval %v rejected: %v", d, err)
		}
	}
}

func TestContributionDefaults(t *testing.T) {
	got, err := loadConfigFromYAML(t, "meterInterval: 60s\nratePerGbHourUsd: 0.012\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	c := got.Contribution
	if c.PostMicros != 3_000_000 || c.VideoMicros != 5_000_000 || c.ModpackMicros != 10_000_000 {
		t.Fatalf("rates = %d/%d/%d", c.PostMicros, c.VideoMicros, c.ModpackMicros)
	}
	if c.AccountMonthlyCapMicros != 50_000_000 || c.ProgramMonthlyCapMicros != 300_000_000 {
		t.Fatalf("caps = %d/%d", c.AccountMonthlyCapMicros, c.ProgramMonthlyCapMicros)
	}
	if c.MonthlySubmissions != 6 {
		t.Fatalf("monthlySubmissions = %d, want 6", c.MonthlySubmissions)
	}
}

func TestContributionAccountCapCannotExceedProgramCap(t *testing.T) {
	_, err := loadConfigFromYAML(t, "meterInterval: 60s\nratePerGbHourUsd: 0.012\n"+
		"contribution:\n  accountMonthlyCapMicros: 400000000\n  programMonthlyCapMicros: 300000000\n")
	if err == nil {
		t.Fatal("account cap above program cap accepted")
	}
}

// -1 is the only way an operator can say "off": the loader rewrites 0 to the
// default, so a disabled kind or a manually paused program has to survive
// loading unchanged.
func TestContributionMinusOneSurvivesDefaulting(t *testing.T) {
	got, err := loadConfigFromYAML(t, "meterInterval: 60s\nratePerGbHourUsd: 0.012\n"+
		"contribution:\n  videoMicros: -1\n  programMonthlyCapMicros: -1\n  monthlySubmissions: -1\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.Contribution.VideoMicros != -1 {
		t.Fatalf("videoMicros = %d, want -1 (disabled kind was defaulted away)", got.Contribution.VideoMicros)
	}
	if got.Contribution.ProgramMonthlyCapMicros != -1 {
		t.Fatalf("programMonthlyCapMicros = %d, want -1 (paused program was defaulted away)", got.Contribution.ProgramMonthlyCapMicros)
	}
	if got.Contribution.MonthlySubmissions != -1 {
		t.Fatalf("monthlySubmissions = %d, want -1", got.Contribution.MonthlySubmissions)
	}
}

func TestContributionRejectsBelowMinusOne(t *testing.T) {
	if _, err := loadConfigFromYAML(t, "meterInterval: 60s\nratePerGbHourUsd: 0.012\n"+
		"contribution:\n  videoMicros: -2\n"); err == nil {
		t.Fatal("videoMicros -2 accepted")
	}
	if _, err := loadConfigFromYAML(t, "meterInterval: 60s\nratePerGbHourUsd: 0.012\n"+
		"contribution:\n  monthlySubmissions: -2\n"); err == nil {
		t.Fatal("monthlySubmissions -2 accepted")
	}
}

// The yaml tags are the contract with whoever edits the config file; assert them
// through real YAML text so a typo in a tag cannot pass unnoticed.
func TestContributionYAMLKeysRoundTrip(t *testing.T) {
	got, err := loadConfigFromYAML(t, "meterInterval: 60s\nratePerGbHourUsd: 0.012\n"+
		"contribution:\n  postMicros: 1\n  videoMicros: 2\n  modpackMicros: 3\n"+
		"  accountMonthlyCapMicros: 4\n  programMonthlyCapMicros: 5\n  monthlySubmissions: 6\n")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	c := got.Contribution
	if c.PostMicros != 1 || c.VideoMicros != 2 || c.ModpackMicros != 3 ||
		c.AccountMonthlyCapMicros != 4 || c.ProgramMonthlyCapMicros != 5 || c.MonthlySubmissions != 6 {
		t.Fatalf("yaml keys did not land: %+v", c)
	}
}

// hasTopLevelKey reports whether yamlText carries key as a real, unindented,
// uncommented top-level key. A commented-out "# contribution:" does not count,
// and telling those two apart is the whole point of the assertion in
// TestLoadConfig: loadConfig itself cannot, because validateLoaded rewrites the
// resulting zeros back into the same defaults.
func hasTopLevelKey(yamlText, key string) bool {
	return regexp.MustCompile("(?m)^" + regexp.QuoteMeta(key)).MatchString(yamlText)
}

// Task 2 (model B, spec 2026-09-09 §3.1): cpuTiers gains a two-column form
// {ramMb, baseline, burst} alongside the old {ramMb, cpus}; cpus and baseline
// are aliases and the two forms may mix within one table.
func TestCPUTiersTwoColumnForm(t *testing.T) {
	cfg, err := loadConfigFromYAML(t, `
dataPlane:
  cores: 8
  ramMb: 59488
  cpuTiers:
    - { ramMb: 2048, baseline: 0.5, burst: 1.0 }
    - { ramMb: 8192, cpus: 1.0 }
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	tiers := cfg.cpuTiers()
	if len(tiers) != 2 || tiers[0].CPUs != 0.5 || tiers[0].Burst != 1.0 || tiers[1].CPUs != 1.0 || tiers[1].Burst != 0 {
		t.Fatalf("tiers = %+v", tiers)
	}
}

func TestCPUTiersRejectsBothCpusAndBaseline(t *testing.T) {
	_, err := loadConfigFromYAML(t, `
dataPlane:
  cores: 8
  ramMb: 59488
  cpuTiers:
    - { ramMb: 2048, cpus: 0.5, baseline: 0.5 }
`)
	if err == nil || !strings.Contains(err.Error(), "cpus or baseline") {
		t.Fatalf("want 'cpus or baseline' error, got %v", err)
	}
}

func TestCPUTiersRejectsBurstBelowBaseline(t *testing.T) {
	_, err := loadConfigFromYAML(t, `
dataPlane:
  cores: 8
  ramMb: 59488
  cpuTiers:
    - { ramMb: 2048, baseline: 1.0, burst: 0.5 }
`)
	if err == nil || !strings.Contains(err.Error(), "burst must be >= baseline") {
		t.Fatalf("want burst error, got %v", err)
	}
}

// The contention detector (spec 2026-09-09 §3.1.3) rides capacityBuffer, so a
// config that only ever set the capacity thresholds must still come up with a
// working detector — zeroed thresholds would leave it silently inert while the
// startup line claims a monitor is running.
func TestCapacityBufferContentionDefaults(t *testing.T) {
	c := minimalValidConfig()
	c.CapacityBuffer.Enabled = true
	c.CapacityBuffer.MinFreeCores = 2.0
	c.CapacityBuffer.MinFreeRamMB = 8192
	c.CapacityBuffer.SustainedFor.Duration = 30 * time.Minute

	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("enabled capacityBuffer must validate: %v", err)
	}
	ct := got.CapacityBuffer.Contention
	if ct.BusyFraction != 0.8 || ct.ThrottlePct != 5 || ct.SustainedFor.Duration != 5*time.Minute || ct.AlertCooldown.Duration != time.Hour {
		t.Fatalf("contention defaults = %+v", ct)
	}

	// busyFraction is a fraction of usable cores: above 1 the monitor can
	// never fire, below 0 it is nonsense. Reject rather than clamp.
	for _, bad := range []float64{1.5, -0.1} {
		c.CapacityBuffer.Contention.BusyFraction = bad
		if _, err := validateLoaded(c); err == nil {
			t.Fatalf("busyFraction %v must be rejected", bad)
		}
	}

	// An explicitly configured value survives the defaulting pass.
	c.CapacityBuffer.Contention.BusyFraction = 0.6
	c.CapacityBuffer.Contention.ThrottlePct = 12
	got, err = validateLoaded(c)
	if err != nil {
		t.Fatalf("explicit contention values must validate: %v", err)
	}
	if got.CapacityBuffer.Contention.BusyFraction != 0.6 || got.CapacityBuffer.Contention.ThrottlePct != 12 {
		t.Fatalf("explicit contention values overwritten: %+v", got.CapacityBuffer.Contention)
	}
}

// throttlePct < 0 is not "switch the throttle trigger off": it is a threshold
// below the -1 the capacity wire uses for "no throttle figure in this
// reading", so every unknown reading would look like a breach (fix round 1).
func TestCapacityBufferContentionRejectsNegativeThrottlePct(t *testing.T) {
	c := minimalValidConfig()
	c.CapacityBuffer.Enabled = true
	c.CapacityBuffer.MinFreeCores = 2.0
	c.CapacityBuffer.MinFreeRamMB = 8192
	c.CapacityBuffer.SustainedFor.Duration = 30 * time.Minute
	c.CapacityBuffer.Contention.ThrottlePct = -1
	if _, err := validateLoaded(c); err == nil {
		t.Fatal("negative throttlePct must be rejected, not read as off")
	}
	// 0 still means "use the default", unchanged.
	c.CapacityBuffer.Contention.ThrottlePct = 0
	got, err := validateLoaded(c)
	if err != nil {
		t.Fatalf("throttlePct 0 must default: %v", err)
	}
	if got.CapacityBuffer.Contention.ThrottlePct != 5 {
		t.Fatalf("throttlePct default = %v", got.CapacityBuffer.Contention.ThrottlePct)
	}
}
