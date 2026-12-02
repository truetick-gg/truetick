package main

import (
	"fmt"
	"log"
	"net"
	"os"

	"mchost/internal/cluster"
	"mchost/internal/provision"
)

// newProvisionConfig builds the provisioner config shared by control mode
// (main.go) and agent mode (agent.go). SIDE EFFECT: it also arms cluster's
// package-level kill switch (cluster.SetSkipFatalMods(cfg.ModSkipEnabled)),
// which both cluster.SpecFromStore (what control sends an agent) and
// cmd/controlplane's mod-verdict alert copy (cluster.SkipFatalModsEnabled)
// read. That is deliberate, not an oversight to "clean up": review round 1
// (I4) put this in a standalone wireModSkipEnabled call in main() instead,
// and found the finding was NOT actually closed — deleting a bare statement
// inline in main() failed no test, so the risk just moved. This function's
// result, by contrast, feeds provision.New, the installer, the PreStart
// hook, the reprovisioner and api.NewService, so newProvisionConfig cannot
// be deleted from main() without breaking the build — the ONE call site a
// future edit truly cannot silently drop. If you are here to extract this
// side effect back out into its own function, read why round 1's version of
// that already failed before you do (see TestNewProvisionConfigWiresSkipFatalMods).
//
// It is also the ONLY place that wires the CF rail auth from the
// environment: the 2026-07-03 incident happened because agent.go kept its
// own config literal and silently dropped CF_API_KEY, so an agent node
// ignored a delivered key. Every provisioning node needs the key — it is
// baked into the itzg container env for pack downloads.
func newProvisionConfig(cfg config) provision.Config {
	// Control-node-only in effect, harmless to call on an agent: an agent
	// never calls cluster.SpecFromStore (that converts a store.Server into
	// the spec pushed TO an agent — a decision only control ever makes), so
	// this store has no reader on that path either way.
	cluster.SetSkipFatalMods(cfg.ModSkipEnabled)
	return provision.Config{
		Image:          cfg.DataPlane.Image,
		DefaultVersion: cfg.DataPlane.DefaultVersion,
		RconPassword:   cfg.DataPlane.RconPassword,
		RconKey:        cfg.DataPlane.rconKey, // each container's own RCON password (api-01)
		CpusPerServer:  cfg.DataPlane.CpusPerServer,
		CPUTiers:       cfg.cpuTiers(),
		// BurstFactor/BurstCapCores (strategy W3, Task 4): sourced from the same
		// dataPlaneConfig fields that feed lifecycle.Capacity in main.go/agent.go
		// (Cap: lifecycle.Capacity{Cores, HeadroomCores, ...}), so the burst cap
		// can never exceed this node's admission ceiling. Because this is the
		// ONE builder shared by control mode and agent mode (see doc comment
		// above — the 2026-07-03 CF_API_KEY incident is why it's shared, not
		// duplicated), wiring it here reaches both processes with no risk of
		// the two literals drifting apart.
		BurstFactor:            cfg.DataPlane.BurstFactor,
		BurstCapCores:          cfg.DataPlane.Cores - cfg.DataPlane.HeadroomCores,
		RconPortOffset:         cfg.DataPlane.RconPortOffset,
		DataRoot:               cfg.DataPlane.DataRoot,
		BackupRoot:             cfg.DataPlane.BackupRoot,
		CFAPIKey:               os.Getenv("CF_API_KEY"),
		CFAPIBase:              os.Getenv("CF_API_BASE_URL"),
		ProxyProtocolToBackend: cfg.DataPlane.ProxyProtocol.ToBackend,
		ExtraPortBaseOffset:    cfg.DataPlane.ExtraPortBaseOffset,
		ExtraPortStride:        cfg.DataPlane.ExtraPortStride,
		MaxExtraPortsPerServer: cfg.DataPlane.MaxExtraPortsPerServer,
		BedrockAdvertiseIP:     cfg.bedrockAdvertiseIP(),
		Profiles:               imageProfileAdapter(cfg),
		HeapMetrics: provision.HeapMetricsConfig{
			Enabled:    cfg.DataPlane.HeapMetrics.Enabled,
			AgentJar:   cfg.DataPlane.HeapMetrics.AgentJar,
			ConfigFile: cfg.DataPlane.HeapMetrics.ConfigFile,
			PortOffset: cfg.DataPlane.HeapMetrics.PortOffset,
		},
		// SkipFatalMods (Task 7, spec 2026-08-23-plugin-install-validity) is
		// load-bearing ONLY on the control node's own local servers
		// (provision.Provisioner.Spec doc): on an agent it is a no-op because
		// InstallState never rides the cluster spec (see cluster.SpecFromStore's
		// doc), so wiring it through the shared builder is safe for both modes.
		SkipFatalMods: cfg.ModSkipEnabled,
	}
}

// heapURLFor returns the loopback /metrics URL of a server's read-only JMX heap
// exporter (ADR-0054), or "" when this server has no exporter to poll —
// serverstats treats "" as "skip heap for this server".
//
// It lives here, next to newProvisionConfig, for the reason spelled out in that
// function's doc comment: control mode (main.go) and agent mode (agent.go) each
// build their own serverstats.ServerAddr list, and a rule expressed twice
// drifts (2026-07-03 CF_API_KEY incident). One helper, both call sites.
//
// The profile check is the SAME gate the provisioner uses (provision.Spec:
// profiled types short-circuit through proxyEnv and never consume a heap
// agent), so a VELOCITY proxy has no exporter listening on <base+offset> — not
// "not yet", but never. Without this gate every proxy makes a doomed HTTP
// attempt on every tick for its whole life.
func heapURLFor(cfg config, serverType, addr string) string {
	h := cfg.DataPlane.HeapMetrics
	if !h.Enabled || h.PortOffset <= 0 {
		return ""
	}
	if _, profiled := cfg.profileFor(serverType); profiled {
		return ""
	}
	base, err := provision.HostPort(addr)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d/metrics", base+h.PortOffset)
}

// imageProfileAdapter wraps cfg.profileFor as a provision.Config.Profiles
// func: provision can't import cmd/controlplane (a main package), so it
// carries its own ImageProfile type (Task 3) and this converts field-by-field.
// Wired through newProvisionConfig — the single builder shared by main.go and
// agent.go — so both processes get it, per the 2026-07-03 CF-auth incident
// (agent.go must never carry its own drifted copy of this wiring).
func imageProfileAdapter(cfg config) func(string) (provision.ImageProfile, bool) {
	return func(serverType string) (provision.ImageProfile, bool) {
		p, ok := cfg.profileFor(serverType)
		if !ok {
			return provision.ImageProfile{}, false
		}
		return provision.ImageProfile{
			Image:           p.Image,
			GamePort:        p.GamePort,
			DataMount:       p.DataMount,
			NoRcon:          p.NoRcon,
			DefaultMemoryMB: p.DefaultMemoryMB,
			PinEnv:          p.PinEnv,
		}, true
	}
}

// bedrockAdvertiseIP is dataPlane.bedrockAdvertiseIp, else the node's publicIp:
// the address Geyser's NetherNet signaling sends Bedrock players to
// (provision/bedrock.go). Anything but an IPv4 is dropped with a warning, once
// per process — empty leaves crossplay servers on this node unreachable over
// NetherNet, so the operator has to hear about it at startup, not per server.
func (c config) bedrockAdvertiseIP() string {
	ip, key := c.DataPlane.BedrockAdvertiseIP, "dataPlane.bedrockAdvertiseIp"
	if ip == "" {
		ip, key = c.PublicIP, "publicIp"
	}
	if ip == "" {
		log.Printf("WARN bedrock: neither dataPlane.bedrockAdvertiseIp nor publicIp is set; Bedrock crossplay on this node cannot be reached over NetherNet")
		return ""
	}
	if parsed := net.ParseIP(ip); parsed == nil || parsed.To4() == nil {
		log.Printf("WARN bedrock: %s %q is not an IPv4; Bedrock crossplay on this node cannot be reached over NetherNet", key, ip)
		return ""
	}
	return ip
}
