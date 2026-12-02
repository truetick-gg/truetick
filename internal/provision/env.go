package provision

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"mchost/internal/serverprops"
	"mchost/internal/store"
)

// ErrCurseForgeDisabled is returned when a CurseForge modpack/mod is requested
// but no CF_API_KEY is configured (the CF rail is config-gated, like crypto).
var ErrCurseForgeDisabled = errors.New("curseforge rail is not configured (CF_API_KEY missing)")

// managedEnvKeys is every STATIC key BuildEnv can emit. envDrift treats a
// managed key present on the live container but absent from the desired env
// as drift, so ANY static key added to BuildEnv must be here (and nowhere
// else); the serverprops keys are appended from the registry so the two never
// drift. This list does NOT cover a profile's PinEnv keys (e.g.
// VELOCITY_VERSION, set via proxyEnv below): those vary per profile and can't
// be enumerated statically.
//
// PinEnv keys don't need a static entry here because proxyEnv unconditionally
// copies ALL of the server's current profile.PinEnv into the desired env
// (below), so any key a live *active* profile still pins is already caught by
// envDrift's plain value comparison. envDrift's extraManaged parameter (see
// EnsureCurrent in provision.go, which passes the current profile's PinEnv
// key names) exists for callers/tests that want that check made explicit; it
// cannot, by construction, catch a pin key that a config edit removed
// entirely (its name is no longer available from "current" config once it's
// gone) — that residual gap needs either persisting the previous PinEnv key
// set or a denylist-style check scoped to profiled containers, neither of
// which this fix wave implements.
var managedEnvKeys = append([]string{
	"EULA", "CREATE_CONSOLE_IN_PIPE", "MEMORY", "ENABLE_RCON", "RCON_PASSWORD",
	"TYPE", "VERSION", "MOTD", "USE_AIKAR_FLAGS",
	"MODPACK_PLATFORM", "MODRINTH_MODPACK", "MODRINTH_VERSION",
	"CF_API_KEY", "CF_API_BASE_URL", "CF_SLUG", "CF_FILE_ID",
	"MODRINTH_PROJECTS", "MODRINTH_LOADER", "CURSEFORGE_FILES",
	"SETUP_ONLY", "PATCH_DEFINITIONS",
	"MCHOST_EXTRA_PORTS", "PAPER_CUSTOM_JAR", "PLUGINS",
	"CUSTOM_SERVER", "FAMILY", "JVM_OPTS",
}, serverprops.EnvKeys()...)

// extraPortsEnvValue encodes a server's extra ports as a stable, sorted string so
// envDrift recreates the container when the set changes. Format: "slot=proto:port"
// entries joined by ';', ordered by slot. "" when there are no ports.
func extraPortsEnvValue(ports []store.ServerPort) string {
	if len(ports) == 0 {
		return ""
	}
	sorted := append([]store.ServerPort(nil), ports...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Slot < sorted[j].Slot })
	parts := make([]string, len(sorted))
	for i, p := range sorted {
		parts[i] = fmt.Sprintf("%d=%s:%d", p.Slot, p.Proto, p.ContainerPort)
	}
	return strings.Join(parts, ";")
}

// BuildEnv assembles the itzg container env for srv. setupOnly adds
// SETUP_ONLY=true (install-everything-then-exit pass used by pre-install).
// For modpack servers TYPE/VERSION are omitted — itzg infers the loader from
// the pack manifest. Managed mods/plugins map to MODRINTH_PROJECTS /
// CURSEFORGE_FILES (itzg installs into mods/ or plugins/ based on TYPE and
// removes entries dropped from the list).
//
// installed (nil = none) is the jar already on the node's disk. When present,
// the env boots straight from it instead of letting itzg re-resolve the jar
// from its vendor's API — see the PAPER branch. Stays a parameter rather than a
// disk read so BuildEnv remains a pure function of its inputs; the Provisioner
// does the I/O and decides when the disk may be trusted.
//
// heap (nil = none) is the JMX heap exporter to attach via JVM_OPTS. Like
// installed, it stays a parameter rather than a disk check (e.g. does the
// agent jar exist on this node) so BuildEnv has no I/O of its own — the
// Provisioner does that preflight and decides whether to pass one in.
func BuildEnv(srv store.Server, mods []store.ServerMod, cfg Config, setupOnly bool, installed *Installed, heap *HeapAgent) (map[string]string, error) {
	// A profiled type (VELOCITY, …) runs a different image with a different env
	// contract entirely — none of the MC install machinery below (VERSION/EULA/
	// TYPE=CUSTOM/PAPER_CUSTOM_JAR/mods/serverprops) applies to it, so it gets a
	// dedicated, minimal env and returns early.
	if cfg.Profiles != nil {
		if profile, ok := cfg.Profiles(srv.Type); ok {
			return proxyEnv(srv, profile), nil
		}
	}
	env := map[string]string{
		"EULA": "TRUE",
		// itzg creates a console-in FIFO and hands it to mc-server-runner
		// (--named-pipe), so `mc-send-to-console` writes to the server's REAL
		// console. Without it the panel console can only use RCON, whose sender
		// dies with the call — a plugin replying asynchronously (LuckPerms and
		// friends) is dropped entirely, log included.
		"CREATE_CONSOLE_IN_PIPE": "true",
		// JVM heap is set BELOW the container limit (srv.RamMB) to leave room for
		// JVM non-heap + cgroup page cache, else the kernel OOM-kills under load
		// (ADR-0040). srv.RamMB stays the container limit (Spec.MemoryMB).
		"MEMORY":        fmt.Sprintf("%dM", HeapMB(srv.RamMB)),
		"ENABLE_RCON":   "TRUE",
		"RCON_PASSWORD": cfg.RconPassword,
	}
	if srv.Motd != "" {
		env["MOTD"] = srv.Motd
	}
	if srv.PerfPreset != "" {
		// Perf preset (v1): tuned G1GC. itzg derives the flag set from MEMORY,
		// so this composes with the heap headroom (ADR-0040). Env half of the
		// preset — ours to manage, unlike the seeded files which the admin owns.
		env["USE_AIKAR_FLAGS"] = "true"
	}
	if heap != nil {
		// itzg passes JVM_OPTS through to the java command line
		// (/image/scripts/start-finalExec). The platform owns this key — Spec
		// appends the Bedrock NetherNet flags after it (applyBedrockNetherNet);
		// it is in managedEnvKeys so adding/removing either recreates the
		// container on the next start.
		env["JVM_OPTS"] = heap.JVMOpts()
	}
	if v := extraPortsEnvValue(srv.Ports); v != "" {
		env["MCHOST_EXTRA_PORTS"] = v
	}
	switch srv.ModpackPlatform {
	case "":
		typ := srv.Type
		if typ == "" {
			typ = "PAPER"
		}
		ver := serverVersion(srv, cfg)
		env["TYPE"] = typ
		env["VERSION"] = ver
		if installed != nil {
			switch typ {
			case "PAPER":
				// Boot the jar that is already on disk and skip install-paper
				// entirely. itzg asks fill.papermc.io for the latest build on EVERY
				// start and hard-fails the boot when that API is down — on
				// 2026-07-16 a 502 blocked a paying customer's wake twice with the
				// jar sitting right there. PAPER_CUSTOM_JAR is the only lever in the
				// image that skips the check; it leaves TYPE/FAMILY untouched, so
				// plugins and the proxy-protocol patch behave exactly as before.
				env["PAPER_CUSTOM_JAR"] = installed.Jar
			case "PURPUR", "VANILLA":
				// Neither has a *_CUSTOM_JAR lever, so route through TYPE=CUSTOM,
				// which start-deployCustom accepts as a plain local path and which
				// rejoins the normal chain at start-setupWorld. FAMILY must be set
				// explicitly: start-deployCustom defaults it to HYBRID, which would
				// turn on both mods and plugins handling (start-utils:619,634).
				env["TYPE"] = "CUSTOM"
				env["CUSTOM_SERVER"] = installed.Jar
				// MODRINTH_LOADER is not optional here: itzg hard-exits when
				// MODRINTH_PROJECTS merely EXISTS (`[[ -v ... ]]`, so
				// present-and-empty counts) while TYPE=CUSTOM and no loader is
				// pinned (start-setupModpack:273-278). Rewriting TYPE is what
				// took the derivation away from the image, so hand back exactly
				// the value it would have computed from the real type: datapack
				// for the VANILLA family (:281), the type lowercased otherwise
				// (:285).
				if typ == "PURPUR" {
					env["FAMILY"] = "SPIGOT"
					env["MODRINTH_LOADER"] = "purpur"
				} else {
					env["FAMILY"] = "VANILLA"
					env["MODRINTH_LOADER"] = "datapack"
				}
			}
		}
		if paperFamilyProxyProto(cfg, srv) {
			env["PATCH_DEFINITIONS"] = "/data/.mchost-patches"
		}
	case "MODRINTH":
		env["MODPACK_PLATFORM"] = "MODRINTH"
		env["MODRINTH_MODPACK"] = srv.ModpackRef
		env["MODRINTH_VERSION"] = srv.ModpackVersion
	case "CURSEFORGE":
		if cfg.CFAPIKey == "" {
			return nil, ErrCurseForgeDisabled
		}
		env["MODPACK_PLATFORM"] = "AUTO_CURSEFORGE"
		setCFAuth(env, cfg)
		env["CF_SLUG"] = srv.ModpackRef
		env["CF_FILE_ID"] = srv.ModpackVersion
	default:
		return nil, fmt.Errorf("unknown modpack platform %q", srv.ModpackPlatform)
	}
	var modrinth, curseforge []string
	for _, m := range mods {
		ref := m.ProjectID
		if m.VersionSpec != "" {
			ref += ":" + m.VersionSpec
		}
		switch m.Source {
		case "modrinth":
			modrinth = append(modrinth, ref)
		case "curseforge":
			curseforge = append(curseforge, ref)
		case "upload":
			// User-uploaded jar: it already lives on the persistent bind-mount
			// (plugins/ or mods/), so itzg picks it up directly. It must NOT go
			// into MODRINTH_PROJECTS/CURSEFORGE_FILES — mc-image-helper only
			// manages (and removes) jars in those lists, so an unlisted jar
			// survives reconcile untouched.
		default:
			return nil, fmt.Errorf("unknown mod source %q", m.Source)
		}
	}
	// MODRINTH_PROJECTS stays present even when the list is empty: itzg's
	// mc-image-helper reconciles its mods manifest only when the var exists,
	// so omitting it after the last mod is removed strands that mod's jar in
	// mods/ forever (live-verified: an orphaned jar kept crash-looping a boot).
	// Provisioner.Spec may still drop it afterwards, but only for a non-empty
	// list already installed exactly as-is (skipModrinthRun), where there is
	// nothing to reconcile.
	env["MODRINTH_PROJECTS"] = strings.Join(modrinth, ",")
	// Bedrock crossplay bundle. Always emitted (present-and-empty when off) for
	// the same reason as MODRINTH_PROJECTS above: itzg reconciles the jars it
	// installed only while the variable exists.
	env["PLUGINS"] = bedrockPluginsEnvValue(srv)
	if len(curseforge) > 0 {
		if cfg.CFAPIKey == "" {
			return nil, ErrCurseForgeDisabled
		}
		setCFAuth(env, cfg)
		env["CURSEFORGE_FILES"] = strings.Join(curseforge, ",")
	} else if cfg.CFAPIKey != "" {
		// Same cleanup trigger for the CF rail — but only when auth exists to
		// run the phase. (Residual: mods added under a key that's since been
		// removed from config can still strand jars; acceptable edge.)
		setCFAuth(env, cfg)
		env["CURSEFORGE_FILES"] = ""
	}
	// Editable server.properties (internal/serverprops). Only emit keys the user
	// actually set; unset props let itzg use its defaults. Validation happened at
	// the API boundary, so values here are already well-formed.
	for _, p := range serverprops.Props {
		if v, ok := srv.Properties[p.Key]; ok && v != "" {
			env[p.Env] = v
		}
	}
	// AFTER the owner's own properties, and deliberately overriding one of
	// them (whole-branch review I1). writeBackendNetworkConfig writes
	// online-mode=false into server.properties on the pre-start step, but
	// itzg's own properties pass runs INSIDE the container, i.e. after us, and
	// it overwrites any property whose env var is set: mc-image-helper's
	// SetPropertiesCommand.processProperties does
	//
	//	final String envValue = environmentVariablesProvider.get(definition.getEnv());
	//	if (envValue != null) { ... properties.setProperty(name, targetValue); }
	//
	// (itzg/mc-image-helper, .../properties/SetPropertiesCommand.java, opened
	// 2026-08-17), and files/property-definitions.json maps "online-mode" to
	// ONLINE_MODE. Unlike accepts-transfers — whose enforce-each-boot technique
	// this render was copied from — online-mode therefore has an env, and the
	// env wins.
	//
	// Without this, a member whose owner ever set online-mode=true boots in
	// online-mode behind modern forwarding: Velocity kicks every player at
	// login and the backend's own log is clean. That is exactly the §1 failure
	// this arc exists to remove. The panel's block on the toggle does not cover
	// it — the public API/CLI/MCP can set the property at any time — so the
	// invariant has to live in the layer that actually wins.
	//
	// The second branch is the same argument reaching the opposite conclusion
	// (go-fix round 2, N1). writeBackendNetworkConfig's no-op case — member of
	// an eligible type whose network auth mode is not sourced yet — is
	// documented as "leave the managed block exactly as it is", and
	// networkOwnsOnlineMode's own doc claims the env leaves online-mode exactly
	// as it is to match. It did not: the serverprops loop above had already
	// emitted the owner's stored value, and itzg REWRITES the property from any
	// env var that is set. So in the one window where the render writes
	// nothing, the env was writing something — and the file it wrote into still
	// carries online-mode=false plus an ENABLED proxies.velocity block from the
	// last good render. Flipping online-mode back to true under that block is
	// the clean-log login kick again.
	//
	// The window is reachable, not theoretical: EnrichNetworkSpec fails OPEN on
	// a NetworkAuthMode read error (internal/registry/networkspec.go), leaving
	// "" behind, and a new-agent/old-control deploy skew produces the same
	// state. Deleting is the only way to say "don't touch this property" —
	// there is no env value that means it. ONLINE_MODE is in managedEnvKeys via
	// serverprops.EnvKeys(), so a live container still carrying the old value
	// is drift and gets recreated rather than keeping it forever.
	switch {
	case networkOwnsOnlineMode(srv):
		env["ONLINE_MODE"] = "false"
	case srv.NetworkID != "" && networkBackendConfigEligible(srv):
		delete(env, "ONLINE_MODE")
	}
	if setupOnly {
		env["SETUP_ONLY"] = "true"
	}
	return env, nil
}

// proxyEnv builds the itzg env for a server running under a non-standard-
// Minecraft image profile (e.g. VELOCITY's itzg/mc-proxy): TYPE, JVM heap
// sizing, and the profile's version pin (ADR-0050: these images resolve an
// unpinned tag to a SNAPSHOT build). Deliberately minimal — no EULA/VERSION/
// RCON/mods/serverprops, none of which apply to a proxy image.
func proxyEnv(srv store.Server, profile ImageProfile) map[string]string {
	env := map[string]string{
		"TYPE": srv.Type,
		// Same ADR-0040 headroom math as the MC path (heap strictly below the
		// container's cgroup limit), floored at the profile's DefaultMemoryMB so
		// a small tier (e.g. a 512MB-class proxy) never gets sized down to
		// something itzg can't boot in.
		"MEMORY": fmt.Sprintf("%dM", proxyHeapMB(srv.RamMB, profile.DefaultMemoryMB)),
	}
	for k, v := range profile.PinEnv {
		env[k] = v
	}
	return env
}

// proxyHeapMB is HeapMB's headroom calculation floored at floorMB (the
// profile's DefaultMemoryMB), so a tier too small to clear the floor on its
// own still gets a bootable heap.
func proxyHeapMB(ramMB, floorMB int) int {
	heap := HeapMB(ramMB)
	if heap < floorMB {
		return floorMB
	}
	return heap
}

// setCFAuth sets the CurseForge auth env for the itzg container: the API key
// (or, when proxied, the proxy token), plus the base-URL override that routes
// itzg's CF API calls through the Cloudflare Worker proxy (ADR-0021). The file
// CDN (forgecdn.net) is reached directly and is not overridden.
func setCFAuth(env map[string]string, cfg Config) {
	env["CF_API_KEY"] = cfg.CFAPIKey
	if cfg.CFAPIBase != "" {
		env["CF_API_BASE_URL"] = cfg.CFAPIBase
	}
}
