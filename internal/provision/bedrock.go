package provision

import (
	"net"
	"strconv"
	"strings"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// Bedrock crossplay installs Geyser and Floodgate straight from GeyserMC's own
// download service through itzg's PLUGINS rail — the same pair of URLs itzg
// ships in its own examples/geyser compose file.
//
// Why not Modrinth (which is what we did until 2026-07-21): Modrinth's
// floodgate project publishes fabric/neoforge builds ONLY — zero paper/spigot
// builds across 70 versions since 2023 — and every one of geyser's 629 paper
// builds is version_type=beta while itzg resolves release. On Paper the bundle
// therefore always died in mc-image-helper, before Java started.
//
// The URLs float on "latest" deliberately: that is what lets the bundle follow
// a new Minecraft release, which is the situation that broke a customer here.
// The cost is that a bad upstream build reaches every crossplay server at once.
const (
	geyserSpigotURL    = "https://download.geysermc.org/v2/projects/geyser/versions/latest/builds/latest/downloads/spigot"
	floodgateSpigotURL = "https://download.geysermc.org/v2/projects/floodgate/versions/latest/builds/latest/downloads/spigot"
)

// crossplayBundleRefs are the catalog references naming the two plugins the
// bundle above already installs. Both the slug and the Modrinth PROJECT ID are
// listed because the panel writes ids: migration 0055 deleted only the slug
// forms ('geyser','floodgate') and so never saw the rows the Plugins tab
// actually creates — which is how slatesmp came to carry Modrinth's Geyser
// beside the bundle's own jar on 2026-08-23.
var crossplayBundleRefs = map[string]struct{}{
	"geyser":    {},
	"floodgate": {},
	"wKkoqHrH":  {}, // modrinth.com/plugin/geyser
	"bWrNNfkb":  {}, // modrinth.com/plugin/floodgate
}

// IsCrossplayBundleProject reports whether a catalog reference names a plugin
// the Bedrock crossplay bundle already installs. Adding it from the catalog is
// a duplicate jar at best; on Modrinth it also kills the container, for the
// version_type reason spelled out above.
//
// Slugs match case-insensitively (Modrinth slugs are lowercase, but the ref
// arrives from a client). Project ids match only in their exact form: they are
// base62, so "WKKOQHRH" is a different id, not a spelling of this one.
func IsCrossplayBundleProject(ref string) bool {
	if ref == "" {
		return false
	}
	if _, ok := crossplayBundleRefs[ref]; ok {
		return true
	}
	lower := strings.ToLower(ref)
	if lower == ref {
		return false // already checked in its exact form above
	}
	// Only the slug entries may match case-insensitively; a lowercased project
	// id must not suddenly become a hit.
	_, ok := crossplayBundleRefs[lower]
	return ok && (lower == "geyser" || lower == "floodgate")
}

// geyserConfigSeed is the base minimal Geyser config that turns on Floodgate
// auth. Installing both jars is NOT enough: GeyserMC's own setup instructions
// say to set auth-type to floodgate, otherwise Bedrock players still need a Java
// account. The key lives under the top-level "java:" section (config-version 7).
//
// These exact bytes were verified against itzg/minecraft-server:java25 with
// Paper 26.2 on 2026-07-21: Geyser loads this file, expands it into its full
// commented default config, and keeps auth-type: floodgate. Do not decorate it
// — the verified artifact is this content.
const geyserConfigSeed = "java:\n  auth-type: floodgate\n"

// geyserHAProxyBlock makes Geyser send a PROXY v2 header when it bridges to the
// local Java server. It is appended only for servers behind our edge
// (paperFamilyProxyProto): that Paper backend REQUIRES a PROXY header on every
// connection (proxies.proxy-protocol, ADR-0023), and Geyser's local bridge
// carries none, so the backend drops it with "End of stream" and no Bedrock
// player can join (emberbay, 2026-07-21 — the first real crossplay server on
// prod, which is edge-fronted; the DEV spike missed this because DEV's backend
// doesn't require proxy-protocol). The path is advanced.java.use-haproxy-protocol
// (config-version 7) — a SEPARATE section from java.auth-type above; the exact
// indentation was spike-verified against the real image on 2026-07-21.
const geyserHAProxyBlock = "advanced:\n  java:\n    use-haproxy-protocol: true\n"

// geyserConfigRelPath is where the Spigot build of Geyser keeps its config.
const geyserConfigRelPath = "plugins/Geyser-Spigot/config.yml"

// geyserSeedContent is the seed to write for srv: the floodgate-auth base, plus
// the haproxy block when the backend sits behind our proxy-protocol edge.
func geyserSeedContent(srv store.Server, cfg Config) string {
	if paperFamilyProxyProto(cfg, srv) {
		return geyserConfigSeed + geyserHAProxyBlock
	}
	return geyserConfigSeed
}

// bedrockBundleEnabled reports whether this server should get the crossplay
// bundle. Modpack servers and non-Paper-family types are excluded: the URLs are
// Spigot builds and we do not manage a plugins/ directory for those.
func bedrockBundleEnabled(srv store.Server) bool {
	return srv.BedrockCrossplay && paperFamilyPlain(srv.Type, srv.ModpackPlatform)
}

// bedrockPluginsEnvValue is the PLUGINS value for this server: both bundle URLs
// when crossplay is on, empty otherwise. Empty is NOT the same as absent —
// BuildEnv always emits the key so itzg reconciles its manifest and removes the
// jars it installed when the bundle is turned off.
func bedrockPluginsEnvValue(srv store.Server) string {
	if !bedrockBundleEnabled(srv) {
		return ""
	}
	return strings.Join([]string{geyserSpigotURL, floodgateSpigotURL}, ",")
}

// bedrockContainerPort is the port the bundle's server_ports row publishes
// (api.bedrockPort): Geyser's default Bedrock port.
const bedrockContainerPort = 19132

// applyBedrockNetherNet moves the crossplay bundle onto NetherNet, the only
// transport Bedrock speaks since 26.60 (2026-10-27). A NetherNet client first
// asks the server over TCP how to connect ("signaling"), then plays over WebRTC
// on UDP. Geyser's built-in signaling listens on its Bedrock port over TCP, so
// the bundle's 19132 is published for TCP too, on the SAME host port as the UDP
// row: hostname:hostPort is the address players already saved, and it is where
// the client signals to. The TCP twin carries no server_ports row of its own —
// it is part of the bundle, like the jars, and needs no slot.
//
// The transport is forced by system property, which overrides the config file:
// a config Geyser wrote under RakNet keeps `transport: raknet` on builds whose
// default is nethernet (play, 2026-10-30 — Geyser b1277 warns "NetherNet
// support is NOT enabled" on every start).
//
// Inside the container Geyser cannot know the address players reach it on —
// the node's public IP and the host port Docker forwards — so it is told: an
// advertised address the machine does not hold is announced as the public side
// of a NAT forwarding the WebRTC port (NetherNetServer.advertisedAddresses).
//
// env and the returned ports are what Spec puts on the container; the change to
// JVM_OPTS (a managed env key) is what recreates it with the new port binding.
func applyBedrockNetherNet(srv store.Server, cfg Config, env map[string]string, ports []lifecycle.PortMapping) []lifecycle.PortMapping {
	if !bedrockBundleEnabled(srv) {
		return ports
	}
	var udp *lifecycle.PortMapping
	for i := range ports {
		if ports[i].Proto == "udp" && ports[i].ContainerPort == bedrockContainerPort {
			udp = &ports[i]
			break
		}
	}
	if udp == nil {
		// Nothing to share a host port with: the owner removed the Bedrock row
		// by hand. Inventing one here would publish a port the panel does not list.
		return ports
	}
	hostPort, hostIP := udp.HostPort, udp.HostIP
	ports = append(ports, lifecycle.PortMapping{
		ContainerPort: bedrockContainerPort, Proto: "tcp", HostPort: hostPort, HostIP: hostIP,
	})
	// Port and bind address are forced as well: an owner's `port`,
	// `clone-remote-port` or a loopback `address` in config.yml would move
	// Geyser off the port published here. The signaling mode stays theirs —
	// choosing Warden (nxs) is a deliberate setup, not a broken one.
	opts := []string{
		"-DgeyserTransport=nethernet",
		"-DgeyserUdpPort=" + strconv.Itoa(bedrockContainerPort),
		"-DgeyserUdpAddress=0.0.0.0",
	}
	if cfg.BedrockAdvertiseIP != "" {
		// Without it Geyser announces the container's own address, which no
		// player can reach; newProvisionConfig warns once at startup instead.
		opts = append(opts, "-DgeyserAdvertiseAddresses="+net.JoinHostPort(cfg.BedrockAdvertiseIP, strconv.Itoa(hostPort)))
	}
	if prev := env["JVM_OPTS"]; prev != "" {
		opts = append([]string{prev}, opts...)
	}
	env["JVM_OPTS"] = strings.Join(opts, " ")
	return ports
}

// writeGeyserConfigSeed drops the Geyser seed into the server's data dir.
// Seed-once, like writePresetSeed: an existing config belongs to the server's
// owner and is never overwritten, so their Geyser settings survive every
// container recreate. Called from both Provision and EnsureCurrent because
// crossplay is usually enabled long after the server was created.
//
// Everything goes through the jail (os.OpenRoot, jailfs.go). The pre-jail
// version os.Stat'ed the config path, and os.Stat calls a DANGLING symlink "not
// found": a tenant who pointed plugins/Geyser-Spigot/config.yml (or either
// parent) at a path outside their data dir had this root-owned MkdirAll +
// WriteFile + chown land there instead (rest:sec-01). The jail refuses any link
// that leaves the data dir, and seedOwned never writes through an existing
// entry. It also no longer recreates a missing data dir as a side effect: the
// root has to exist to be opened.
func writeGeyserConfigSeed(srv store.Server, cfg Config, dataDir string) error {
	if !bedrockBundleEnabled(srv) {
		return nil
	}
	j, err := openJail(dataDir)
	if err != nil {
		return err
	}
	defer j.close()
	// The control-plane and agent run as root, so what we create is root-owned,
	// but Geyser runs as the game uid (1000) and must WRITE its config — it
	// expands our seed into the full commented config on first load. A
	// root-owned config bricks Geyser startup ("Failed to read/create
	// config.yml"), the same silent-until-boot class as the 2026-07-20
	// server.properties incident, and it does NOT self-heal on an existing server:
	// itzg only chowns /data recursively when the top level isn't already the game
	// uid, so a server that has booted before (data dir already 1000) leaves our
	// subdir root-owned forever (emberbay, 2026-07-21). So the file and every
	// directory the seed creates go to the data dir's owner. On a brand-new server
	// the data dir is still root here (itzg fixes it on first boot), so this is a
	// no-op and does no harm; on an existing server it is the fix.
	return j.seedOwned(geyserConfigRelPath, []byte(geyserSeedContent(srv, cfg)), 0o644, j.ownerOf("."))
}
