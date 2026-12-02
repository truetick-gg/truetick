package provision

import (
	"errors"
	"strings"
	"testing"

	"mchost/internal/serverprops"
	"mchost/internal/store"
)

var envCfg = Config{Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw", CFAPIKey: ""}

// cfgWithVelocityProfile returns envCfg with a VELOCITY image profile wired,
// mirroring cmd/controlplane's defaultImageProfiles["VELOCITY"] (Task 2).
func cfgWithVelocityProfile() Config {
	c := envCfg
	c.Profiles = func(serverType string) (ImageProfile, bool) {
		if serverType != "VELOCITY" {
			return ImageProfile{}, false
		}
		return ImageProfile{
			Image:           "itzg/mc-proxy",
			GamePort:        25577,
			DataMount:       "/server",
			NoRcon:          true,
			DefaultMemoryMB: 512,
			PinEnv:          map[string]string{"VELOCITY_VERSION": "4.0.0"},
		}, true
	}
	return c
}

// TestBuildEnvVelocity: a VELOCITY server goes through the image-profile path
// (Task 3) instead of the MC env branch — it gets TYPE + MEMORY + the
// profile's version pin, and none of the MC-only keys (VERSION/EULA).
func TestBuildEnvVelocity(t *testing.T) {
	srv := store.Server{ID: "px", Type: "VELOCITY", RamMB: 2048}
	env, err := BuildEnv(srv, nil, cfgWithVelocityProfile(), false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["TYPE"] != "VELOCITY" {
		t.Errorf("TYPE = %q", env["TYPE"])
	}
	if env["MEMORY"] == "" {
		t.Error("MEMORY must be set for proxy image")
	}
	if _, ok := env["VERSION"]; ok {
		t.Error("VERSION is MC-only, must be absent for a proxy")
	}
	if _, ok := env["EULA"]; ok {
		t.Error("EULA is MC-only, must be absent for a proxy")
	}
	if env["VELOCITY_VERSION"] != "4.0.0" {
		t.Errorf("VELOCITY_VERSION (profile pin) = %q, want 4.0.0", env["VELOCITY_VERSION"])
	}
}

// TestBuildEnvVelocityMemoryFlooredByProfile is the review-found coverage gap
// (F4): proxyHeapMB's floor branch (profile.DefaultMemoryMB > HeapMB(ramMB))
// was never exercised — every existing test used a tier big enough that
// HeapMB's own headroom-adjusted value already cleared the profile floor.
// ramMB=2048 -> HeapMB=1024 (see heap_test.go's table); a 1536 floor exceeds
// that, so MEMORY must come from the floor, not from HeapMB.
func TestBuildEnvVelocityMemoryFlooredByProfile(t *testing.T) {
	cfg := envCfg
	cfg.Profiles = func(serverType string) (ImageProfile, bool) {
		if serverType != "VELOCITY" {
			return ImageProfile{}, false
		}
		return ImageProfile{
			Image: "itzg/mc-proxy", GamePort: 25577, DataMount: "/server", NoRcon: true,
			DefaultMemoryMB: 1536, PinEnv: map[string]string{"VELOCITY_VERSION": "4.0.0"},
		}, true
	}
	srv := store.Server{ID: "px", Type: "VELOCITY", RamMB: 2048}
	env, err := BuildEnv(srv, nil, cfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if HeapMB(srv.RamMB) >= 1536 {
		t.Fatalf("test setup invalid: HeapMB(%d)=%d must be below the 1536 floor to exercise it", srv.RamMB, HeapMB(srv.RamMB))
	}
	if env["MEMORY"] != "1536M" {
		t.Errorf("MEMORY = %q, want 1536M (profile floor, since HeapMB(%d)=%d is below it)", env["MEMORY"], srv.RamMB, HeapMB(srv.RamMB))
	}
}

func TestBuildEnvPaperBootsFromInstalledJar(t *testing.T) {
	srv := store.Server{Type: "PAPER", Version: "1.21.11", RamMB: 4096}
	inst := &Installed{Jar: "/data/paper-1.21.11-132.jar", Build: "132"}
	env, err := BuildEnv(srv, nil, envCfg, false, inst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["PAPER_CUSTOM_JAR"] != "/data/paper-1.21.11-132.jar" {
		t.Fatalf("PAPER_CUSTOM_JAR = %q", env["PAPER_CUSTOM_JAR"])
	}
	// TYPE must stay PAPER: PAPER_CUSTOM_JAR only short-circuits install-paper,
	// it must not change the family, plugin handling or the proxy-protocol patch.
	if env["TYPE"] != "PAPER" || env["VERSION"] != "1.21.11" {
		t.Fatalf("bad env: %v", env)
	}
}

func TestBuildEnvPaperWithoutInstalledKeepsInstallPath(t *testing.T) {
	srv := store.Server{Type: "PAPER", Version: "1.21.11", RamMB: 4096}
	env, err := BuildEnv(srv, nil, envCfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := env["PAPER_CUSTOM_JAR"]; ok {
		t.Fatal("PAPER_CUSTOM_JAR must be absent so itzg bakes the jar")
	}
}

// PAPER_CUSTOM_JAR must be a managed key: envDrift has to notice when it
// appears or disappears, otherwise a server keeps booting the old way until
// something else happens to change its env.
func TestPaperCustomJarIsManaged(t *testing.T) {
	desired := map[string]string{"TYPE": "PAPER"}
	actual := map[string]string{"TYPE": "PAPER", "PAPER_CUSTOM_JAR": "/data/old.jar"}
	if !envDrift(desired, actual) {
		t.Fatal("dropping PAPER_CUSTOM_JAR must count as drift")
	}
}

// TestEnvDriftDetectsPinEnvKeyRemoval is the review-found gap (F3): a
// profile's PinEnv keys (e.g. VELOCITY_VERSION) are dynamic per-profile, so
// they can't live in the static managedEnvKeys list the way PAPER_CUSTOM_JAR
// does. Without extraManaged, a running container carrying VELOCITY_VERSION
// whose desired env no longer sets it is invisible to envDrift — only a
// VALUE change (both sides have the key) was ever caught. extraManaged lets
// the caller (EnsureCurrent) fold the current profile's PinEnv keys into the
// "must disappear" check.
func TestEnvDriftDetectsPinEnvKeyRemoval(t *testing.T) {
	desired := map[string]string{"TYPE": "VELOCITY", "MEMORY": "512M"}
	actual := map[string]string{"TYPE": "VELOCITY", "MEMORY": "512M", "VELOCITY_VERSION": "4.0.0"}
	if envDrift(desired, actual) {
		t.Fatal("VELOCITY_VERSION is not a static managed key; bare envDrift must not see it (this documents the gap, not the fix)")
	}
	if !envDrift(desired, actual, "VELOCITY_VERSION") {
		t.Fatal("dropping a pinned profile key must count as drift once it's passed as extraManaged")
	}
}

func TestBuildEnvPlainPaper(t *testing.T) {
	env, err := BuildEnv(store.Server{Type: "PAPER", Version: "1.21.1", RamMB: 4096}, nil, envCfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["TYPE"] != "PAPER" || env["VERSION"] != "1.21.1" || env["MEMORY"] != "3072M" || env["EULA"] != "TRUE" {
		t.Fatalf("bad env: %v", env)
	}
	if _, ok := env["SETUP_ONLY"]; ok {
		t.Fatal("SETUP_ONLY must be absent")
	}
	if _, ok := env["MODPACK_PLATFORM"]; ok {
		t.Fatal("MODPACK_PLATFORM must be absent")
	}
}

func TestBuildEnvModrinthModpack(t *testing.T) {
	srv := store.Server{RamMB: 6144, ModpackPlatform: "MODRINTH", ModpackRef: "adrenaline", ModpackVersion: "ver1"}
	env, err := BuildEnv(srv, nil, envCfg, true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["MODPACK_PLATFORM"] != "MODRINTH" || env["MODRINTH_MODPACK"] != "adrenaline" || env["MODRINTH_VERSION"] != "ver1" {
		t.Fatalf("bad modpack env: %v", env)
	}
	if env["SETUP_ONLY"] != "true" {
		t.Fatal("setupOnly must set SETUP_ONLY=true")
	}
	if _, ok := env["TYPE"]; ok {
		t.Fatal("TYPE must be absent for modpack servers (itzg infers the loader)")
	}
}

func TestBuildEnvCurseForgeRequiresKey(t *testing.T) {
	srv := store.Server{RamMB: 6144, ModpackPlatform: "CURSEFORGE", ModpackRef: "all-the-mods-9", ModpackVersion: "5555"}
	if _, err := BuildEnv(srv, nil, envCfg, false, nil, nil); !errors.Is(err, ErrCurseForgeDisabled) {
		t.Fatalf("want ErrCurseForgeDisabled, got %v", err)
	}
	withKey := envCfg
	withKey.CFAPIKey = "k"
	env, err := BuildEnv(srv, nil, withKey, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["MODPACK_PLATFORM"] != "AUTO_CURSEFORGE" || env["CF_SLUG"] != "all-the-mods-9" || env["CF_FILE_ID"] != "5555" || env["CF_API_KEY"] != "k" {
		t.Fatalf("bad CF env: %v", env)
	}
	// no proxy configured -> itzg uses its default api.curseforge.com
	if _, ok := env["CF_API_BASE_URL"]; ok {
		t.Fatalf("CF_API_BASE_URL must be absent when CFAPIBase is unset: %v", env)
	}
}

// TestBuildEnvCurseForgeProxyBase verifies the Worker-proxy base URL (ADR-0021)
// is threaded into the itzg env for both modpacks and managed CF mods.
func TestBuildEnvCurseForgeProxyBase(t *testing.T) {
	cfg := envCfg
	cfg.CFAPIKey = "proxy-token"
	cfg.CFAPIBase = "https://cf-proxy.example.workers.dev"

	pack := store.Server{RamMB: 6144, ModpackPlatform: "CURSEFORGE", ModpackRef: "all-the-mods-9", ModpackVersion: "5555"}
	env, err := BuildEnv(pack, nil, cfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["CF_API_BASE_URL"] != "https://cf-proxy.example.workers.dev" {
		t.Fatalf("modpack CF_API_BASE_URL = %q", env["CF_API_BASE_URL"])
	}

	mods := []store.ServerMod{{Source: "curseforge", ProjectID: "jei", VersionSpec: "100"}}
	env, err = BuildEnv(store.Server{Type: "FABRIC", Version: "1.20.6", RamMB: 4096}, mods, cfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["CF_API_BASE_URL"] != "https://cf-proxy.example.workers.dev" {
		t.Fatalf("managed-mod CF_API_BASE_URL = %q", env["CF_API_BASE_URL"])
	}
}

func TestBuildEnvManagedMods(t *testing.T) {
	mods := []store.ServerMod{
		{Source: "modrinth", ProjectID: "sodium"},
		{Source: "modrinth", ProjectID: "lithium", VersionSpec: "v2"},
		{Source: "curseforge", ProjectID: "jei", VersionSpec: "100"},
	}
	withKey := envCfg
	withKey.CFAPIKey = "k"
	env, err := BuildEnv(store.Server{Type: "FABRIC", Version: "1.20.6", RamMB: 4096}, mods, withKey, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["MODRINTH_PROJECTS"] != "sodium,lithium:v2" {
		t.Fatalf("MODRINTH_PROJECTS = %q", env["MODRINTH_PROJECTS"])
	}
	if env["CURSEFORGE_FILES"] != "jei:100" {
		t.Fatalf("CURSEFORGE_FILES = %q", env["CURSEFORGE_FILES"])
	}
	if _, err := BuildEnv(store.Server{Type: "FABRIC", RamMB: 4096}, mods, envCfg, false, nil, nil); !errors.Is(err, ErrCurseForgeDisabled) {
		t.Fatalf("want ErrCurseForgeDisabled for CF mods without key, got %v", err)
	}
}

// Removing the LAST managed mod must keep MODRINTH_PROJECTS present (empty):
// itzg's mc-image-helper only reconciles its mods manifest when the env var
// exists, so omitting it strands the removed mod's jar in mods/ forever
// (live-verified: an orphaned spark jar kept crash-looping the server).
func TestBuildEnvEmptyModListStillTriggersCleanup(t *testing.T) {
	env, err := BuildEnv(store.Server{Type: "FABRIC", Version: "1.20.6", RamMB: 4096}, nil, envCfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := env["MODRINTH_PROJECTS"]; !ok || v != "" {
		t.Fatalf("MODRINTH_PROJECTS must be present-and-empty, got %q (present=%v)", v, ok)
	}
	// CF mirror: only when the CF rail is configured (the var is useless — and
	// untestable against the real image — without API auth alongside it).
	withKey := envCfg
	withKey.CFAPIKey = "k"
	env, err = BuildEnv(store.Server{Type: "FABRIC", Version: "1.20.6", RamMB: 4096}, nil, withKey, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := env["CURSEFORGE_FILES"]; !ok || v != "" {
		t.Fatalf("CURSEFORGE_FILES must be present-and-empty with CF key, got %q (present=%v)", v, ok)
	}
	// Without a CF key the var must stay absent (no auth to run the phase with).
	env, err = BuildEnv(store.Server{Type: "FABRIC", Version: "1.20.6", RamMB: 4096}, nil, envCfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := env["CURSEFORGE_FILES"]; ok {
		t.Fatal("CURSEFORGE_FILES must be absent without a CF key")
	}
}

func TestBuildEnvModpackWithManagedMods(t *testing.T) {
	srv := store.Server{RamMB: 6144, ModpackPlatform: "MODRINTH", ModpackRef: "adrenaline", ModpackVersion: "ver1"}
	mods := []store.ServerMod{{Source: "modrinth", ProjectID: "sodium"}}
	env, err := BuildEnv(srv, mods, envCfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["MODPACK_PLATFORM"] != "MODRINTH" || env["MODRINTH_PROJECTS"] != "sodium" {
		t.Fatalf("modpack and managed mods must coexist: %v", env)
	}
}

func TestBuildEnvCarriesMotd(t *testing.T) {
	srv := store.Server{ID: "s1", Type: "PAPER", Version: "1.20.6", RamMB: 2048, Motd: "My cool server"}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", DefaultVersion: "1.20.6"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["MOTD"] != "My cool server" {
		t.Fatalf("MOTD env = %q, want set", env["MOTD"])
	}

	// empty motd -> key absent (itzg default), and MOTD is drift-managed so
	// clearing it recreates the container.
	srv.Motd = ""
	env, err = BuildEnv(srv, nil, Config{RconPassword: "x", DefaultVersion: "1.20.6"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := env["MOTD"]; ok {
		t.Fatal("empty motd must not emit MOTD env")
	}
	found := false
	for _, k := range managedEnvKeys {
		if k == "MOTD" {
			found = true
		}
	}
	if !found {
		t.Fatal("MOTD must be in managedEnvKeys (envDrift on clear)")
	}
}

func TestBuildEnvEmitsProperties(t *testing.T) {
	srv := store.Server{
		RamMB: 4096, Type: "PAPER", Version: "1.21.4",
		Properties: map[string]string{"gamemode": "creative", "pvp": "false", "max-players": "20"},
	}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", DefaultVersion: "1.21.4"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["MODE"] != "creative" || env["PVP"] != "false" || env["MAX_PLAYERS"] != "20" {
		t.Fatalf("property env not set: %+v", env)
	}
}

func TestBuildEnvProxyProtocolPaperEmitsPatchDefs(t *testing.T) {
	srv := store.Server{ID: "s1", RamMB: 2048, Type: "PAPER", Version: "1.20.6"}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", ProxyProtocolToBackend: true}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["PATCH_DEFINITIONS"] != "/data/.mchost-patches" {
		t.Fatalf("PATCH_DEFINITIONS = %q, want /data/.mchost-patches", env["PATCH_DEFINITIONS"])
	}
}

func TestBuildEnvProxyProtocolFabricSkipsPatch(t *testing.T) {
	srv := store.Server{ID: "s1", RamMB: 4096, Type: "FABRIC", Version: "1.20.6"}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", ProxyProtocolToBackend: true}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := env["PATCH_DEFINITIONS"]; ok {
		t.Fatal("Fabric must NOT get the Paper proxy-protocol patch")
	}
}

func TestManagedEnvKeysCoverServerprops(t *testing.T) {
	have := map[string]bool{}
	for _, k := range managedEnvKeys {
		have[k] = true
	}
	for _, k := range serverprops.EnvKeys() {
		if !have[k] {
			t.Fatalf("managedEnvKeys missing %q — envDrift would treat it as drift", k)
		}
	}
}

func TestBuildEnvSkipsUploadMods(t *testing.T) {
	srv := store.Server{ID: "s1", Type: "PAPER", RamMB: 2048}
	mods := []store.ServerMod{
		{ServerID: "s1", Source: "modrinth", ProjectID: "sodium"},
		{ServerID: "s1", Source: "upload", ProjectID: "plugins/Foo.jar", Name: "Foo.jar"},
	}
	env, err := BuildEnv(srv, mods, Config{RconPassword: "x", DefaultVersion: "1.21"}, false, nil, nil)
	if err != nil {
		t.Fatalf("BuildEnv: %v", err)
	}
	if got := env["MODRINTH_PROJECTS"]; got != "sodium" {
		t.Fatalf("MODRINTH_PROJECTS = %q, want \"sodium\" (upload must not appear)", got)
	}
	if _, ok := env["CURSEFORGE_FILES"]; ok {
		t.Fatalf("CURSEFORGE_FILES set unexpectedly: %q", env["CURSEFORGE_FILES"])
	}
}

func TestBuildEnvEmitsGeneratorSettings(t *testing.T) {
	env, err := BuildEnv(store.Server{ID: "s1", RamMB: 4096, Properties: map[string]string{"generator-settings": `{"Topography-Preset":"Sky Factory 4"}`}}, nil, envCfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["GENERATOR_SETTINGS"] != `{"Topography-Preset":"Sky Factory 4"}` {
		t.Fatalf("GENERATOR_SETTINGS = %q", env["GENERATOR_SETTINGS"])
	}
}

func TestEnvDriftDetectsExtraPortChange(t *testing.T) {
	desired := map[string]string{"MCHOST_EXTRA_PORTS": "0=udp:19132"}
	actual := map[string]string{} // container created without the port
	if !envDrift(desired, actual) {
		t.Fatal("adding an extra port must be drift")
	}
	// removing the last port: desired lacks the key, actual still has it.
	if !envDrift(map[string]string{}, map[string]string{"MCHOST_EXTRA_PORTS": "0=udp:19132"}) {
		t.Fatal("removing an extra port must be drift")
	}
}

// Preset servers get tuned G1GC via itzg's USE_AIKAR_FLAGS; legacy servers
// (perf_preset="") must NOT get the key — emitting it would env-drift-recreate
// every existing container on its next wake.
func TestBuildEnvAikarFlagsWithPreset(t *testing.T) {
	env, err := BuildEnv(store.Server{ID: "s1", Type: "PAPER", PerfPreset: "v1"}, nil,
		Config{DefaultVersion: "1.21", RconPassword: "x"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["USE_AIKAR_FLAGS"] != "true" {
		t.Fatalf("USE_AIKAR_FLAGS = %q, want true", env["USE_AIKAR_FLAGS"])
	}
}

// The whole point of the backfill stamp is this line: if v2-jvm didn't emit
// the flags, the migration would stamp 10 servers and change nothing.
func TestBuildEnvAikarFlagsForEveryPresetStamp(t *testing.T) {
	for _, tc := range []struct {
		preset string
		want   bool
	}{
		{PresetV1, true},
		{PresetV2, true},
		{PresetV2JVM, true}, // the entire point of the backfill
		{"", false},         // legacy: emitting the key would recreate the container
	} {
		env, err := BuildEnv(store.Server{ID: "s1", Type: "FABRIC", PerfPreset: tc.preset}, nil,
			Config{DefaultVersion: "1.21", RconPassword: "x"}, false, nil, nil)
		if err != nil {
			t.Fatalf("preset %q: %v", tc.preset, err)
		}
		_, got := env["USE_AIKAR_FLAGS"]
		if got != tc.want {
			t.Errorf("preset %q: USE_AIKAR_FLAGS present = %v, want %v", tc.preset, got, tc.want)
		}
	}
}

func TestBuildEnvNoAikarFlagsWithoutPreset(t *testing.T) {
	env, err := BuildEnv(store.Server{ID: "s1", Type: "PAPER"}, nil,
		Config{DefaultVersion: "1.21", RconPassword: "x"}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := env["USE_AIKAR_FLAGS"]; ok {
		t.Fatal("USE_AIKAR_FLAGS must be absent for legacy servers")
	}
}

func TestBuildEnvPurpurBootsFromDiskAsCustom(t *testing.T) {
	inst := &Installed{Jar: "/data/purpur-1.21.11-2401.jar", Build: "2401"}
	env, err := BuildEnv(store.Server{Type: "PURPUR", Version: "1.21.11", RamMB: 4096}, nil, envCfg, false, inst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["TYPE"] != "CUSTOM" || env["CUSTOM_SERVER"] != "/data/purpur-1.21.11-2401.jar" {
		t.Fatalf("bad env: %v", env)
	}
	// FAMILY is not cosmetic: start-deployCustom defaults it to HYBRID, which
	// flips usesMods AND usesPlugins on (start-utils:619,634). Purpur is SPIGOT.
	if env["FAMILY"] != "SPIGOT" {
		t.Fatalf("FAMILY = %q, want SPIGOT", env["FAMILY"])
	}
}

func TestBuildEnvVanillaBootsFromDiskAsCustom(t *testing.T) {
	inst := &Installed{Jar: "/data/minecraft_server.1.21.11.jar"}
	env, err := BuildEnv(store.Server{Type: "VANILLA", Version: "1.21.11", RamMB: 4096}, nil, envCfg, false, inst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["TYPE"] != "CUSTOM" || env["FAMILY"] != "VANILLA" {
		t.Fatalf("bad env: %v", env)
	}
	if env["CUSTOM_SERVER"] != "/data/minecraft_server.1.21.11.jar" {
		t.Fatalf("CUSTOM_SERVER = %q, want the installed jar", env["CUSTOM_SERVER"])
	}
}

// Booting from disk rewrites TYPE to CUSTOM, and MODRINTH_PROJECTS is always
// present (present-and-empty when there are no mods, so itzg keeps reconciling
// its manifest). itzg refuses that pair outright:
//
//	start-setupModpack:273  if [[ -v MODRINTH_PROJECTS ]]; then
//	start-setupModpack:274    if isType CUSTOM; then
//	start-setupModpack:275      if ! [[ $MODRINTH_LOADER ]]; then
//	start-setupModpack:276        logError "MODRINTH_LOADER must be set when using TYPE=CUSTOM and MODRINTH_PROJECTS"; exit 1
//
// `-v` tests PRESENCE, not emptiness, so a mod-less server trips it too. Live
// cost of not setting the var: free-tier `balls` (VANILLA 1.21.1) never started
// once — 6 boots, all exit 1 — and its owner's earlier server `outlaws` died the
// same way and was deleted. The value must be what itzg would have derived
// itself had we not overwritten TYPE: `datapack` for the VANILLA family
// (start-setupModpack:281 `elif isFamily VANILLA; then loader=datapack`) and the
// real type lowercased otherwise (:285 `loader="${TYPE,,}"`).
func TestBuildEnvCustomJarSetsModrinthLoader(t *testing.T) {
	for _, tc := range []struct {
		typ  string
		jar  string
		want string
	}{
		{typ: "VANILLA", jar: "/data/minecraft_server.1.21.11.jar", want: "datapack"},
		{typ: "PURPUR", jar: "/data/purpur-1.21.11-2401.jar", want: "purpur"},
	} {
		env, err := BuildEnv(store.Server{Type: tc.typ, Version: "1.21.11", RamMB: 4096}, nil, envCfg, false, &Installed{Jar: tc.jar}, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.typ, err)
		}
		if env["TYPE"] != "CUSTOM" {
			t.Fatalf("%s: TYPE = %q, want CUSTOM (precondition of this test)", tc.typ, env["TYPE"])
		}
		if _, ok := env["MODRINTH_PROJECTS"]; !ok {
			t.Fatalf("%s: MODRINTH_PROJECTS absent — itzg's guard would not fire and this test would prove nothing", tc.typ)
		}
		if got := env["MODRINTH_LOADER"]; got != tc.want {
			t.Errorf("%s: MODRINTH_LOADER = %q, want %q — itzg exits 1 on boot without it", tc.typ, got, tc.want)
		}
	}
}

// The Paper path keeps TYPE=PAPER (PAPER_CUSTOM_JAR), so itzg derives the loader
// itself and MODRINTH_LOADER must stay absent: emitting it there would pin a
// value the image is perfectly able to compute, and every value we pin is one
// more thing that can drift from the real type.
func TestBuildEnvNoModrinthLoaderWhenTypeIsNotCustom(t *testing.T) {
	inst := &Installed{Jar: "/data/paper-1.21.11-132.jar", Build: "132"}
	env, err := BuildEnv(store.Server{Type: "PAPER", Version: "1.21.11", RamMB: 4096}, nil, envCfg, false, inst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["TYPE"] != "PAPER" {
		t.Fatalf("TYPE = %q, want PAPER (precondition)", env["TYPE"])
	}
	if v, ok := env["MODRINTH_LOADER"]; ok {
		t.Fatalf("MODRINTH_LOADER = %q, want absent when TYPE is not CUSTOM", v)
	}
}

// paperFamilyProxyProto/paperFamilyPlain read srv.Type (the DB field), not
// env["TYPE"] — so booting Purpur from disk, which sets env["TYPE"]="CUSTOM",
// must NOT silently drop the ADR-0023 proxy-protocol patch (real client IP to
// the backend). This was previously verified only with a throwaway test that
// got deleted; committing it so a future change that makes the patch decision
// key off env["TYPE"] instead of srv.Type breaks loudly here rather than
// silently dropping player IPs on every Purpur server.
func TestBuildEnvPurpurCustomJarStillGetsPatchDefinitions(t *testing.T) {
	srv := store.Server{Type: "PURPUR", Version: "1.21.11", RamMB: 4096}
	inst := &Installed{Jar: "/data/purpur-1.21.11-2401.jar", Build: "2401"}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", ProxyProtocolToBackend: true}, false, inst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["PATCH_DEFINITIONS"] != "/data/.mchost-patches" {
		t.Fatalf("PATCH_DEFINITIONS = %q, want /data/.mchost-patches — the patch must survive booting from disk", env["PATCH_DEFINITIONS"])
	}
	// Pin the exact coupling this test protects: env TYPE changed to CUSTOM,
	// but the patch still fires because the decision reads srv.Type.
	if env["TYPE"] != "CUSTOM" {
		t.Fatalf("TYPE = %q, want CUSTOM", env["TYPE"])
	}
}

func TestBuildEnvBedrockCrossplayInstallsBothPluginsByURL(t *testing.T) {
	srv := store.Server{ID: "s1", Type: "PAPER", Version: "26.2", RamMB: 2048, BedrockCrossplay: true}
	env, err := BuildEnv(srv, nil, Config{}, false, nil, nil)
	if err != nil {
		t.Fatalf("BuildEnv: %v", err)
	}
	got := env["PLUGINS"]
	if !strings.Contains(got, geyserSpigotURL) || !strings.Contains(got, floodgateSpigotURL) {
		t.Fatalf("PLUGINS = %q, want both GeyserMC urls", got)
	}
}

// PLUGINS must be present-and-empty when the bundle is off, exactly like
// MODRINTH_PROJECTS: itzg only reconciles (and removes) the jars it installed
// when the variable exists. Omitting it strands both jars in plugins/ forever.
func TestBuildEnvPluginsPresentAndEmptyWhenCrossplayOff(t *testing.T) {
	srv := store.Server{ID: "s1", Type: "PAPER", Version: "26.2", RamMB: 2048}
	env, err := BuildEnv(srv, nil, Config{}, false, nil, nil)
	if err != nil {
		t.Fatalf("BuildEnv: %v", err)
	}
	if v, ok := env["PLUGINS"]; !ok || v != "" {
		t.Fatalf("PLUGINS must be present-and-empty, got %q (present=%v)", v, ok)
	}
}

// A modpack server has no plugins/ handling we control and the URLs are the
// Spigot builds, so the bundle stays off there regardless of the flag.
func TestBuildEnvBedrockCrossplaySkipsModpacks(t *testing.T) {
	srv := store.Server{ID: "s1", ModpackPlatform: "MODRINTH", ModpackRef: "pack", ModpackVersion: "v1", RamMB: 2048, BedrockCrossplay: true}
	env, err := BuildEnv(srv, nil, Config{}, false, nil, nil)
	if err != nil {
		t.Fatalf("BuildEnv: %v", err)
	}
	if env["PLUGINS"] != "" {
		t.Fatalf("PLUGINS = %q, want empty for a modpack server", env["PLUGINS"])
	}
}

// A non-Paper-family plain server (e.g. Fabric) must never get the bundle
// installed even with the flag on — this is the installer side of the
// predicate that internal/api's SetBedrockCrossplay RPC gate must mirror
// exactly (provision.PaperFamilyPlain). If the two predicates ever diverge
// again, this test alone won't catch an RPC-side regression (see
// internal/api/bedrock_test.go's TestSetBedrockCrossplayRejectsNonPaperType
// for that), but it pins down what BuildEnv actually does when the flag is
// on for an ineligible type.
func TestBuildEnvBedrockCrossplayNonPaperTypeGetsEmptyPlugins(t *testing.T) {
	srv := store.Server{ID: "s1", Type: "FABRIC", Version: "1.21.1", RamMB: 2048, BedrockCrossplay: true}
	env, err := BuildEnv(srv, nil, envCfg, false, nil, nil)
	if err != nil {
		t.Fatalf("BuildEnv: %v", err)
	}
	if env["PLUGINS"] != "" {
		t.Fatalf("PLUGINS = %q, want empty — Fabric is not paper-family, the bundle must never install", env["PLUGINS"])
	}
}

func TestEnvDriftSeesCrossplayFlip(t *testing.T) {
	desired := map[string]string{"TYPE": "PAPER", "VERSION": "26.2", "MODRINTH_PROJECTS": "", "PLUGINS": geyserSpigotURL + "," + floodgateSpigotURL}
	actual := map[string]string{"TYPE": "PAPER", "VERSION": "26.2", "MODRINTH_PROJECTS": "", "PLUGINS": ""}
	if !envDrift(desired, actual) {
		t.Fatalf("flipping crossplay must be drift, or disabling never removes the jars")
	}
}

func TestBuildEnvSetsJVMOptsWhenHeapAgentPresent(t *testing.T) {
	srv := store.Server{ID: "s1", RamMB: 4096, Type: "PAPER"}
	heap := &HeapAgent{JarPath: "/mchost-agent/jmx.jar", ConfigPath: "/mchost-agent/heap-exporter.yaml"}
	env, err := BuildEnv(srv, nil, Config{}, false, nil, heap)
	if err != nil {
		t.Fatal(err)
	}
	if got := env["JVM_OPTS"]; got != heap.JVMOpts() {
		t.Fatalf("JVM_OPTS = %q, want %q", got, heap.JVMOpts())
	}
}

func TestBuildEnvOmitsJVMOptsWithoutHeapAgent(t *testing.T) {
	srv := store.Server{ID: "s1", RamMB: 4096, Type: "PAPER"}
	env, err := BuildEnv(srv, nil, Config{}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := env["JVM_OPTS"]; ok {
		t.Fatalf("JVM_OPTS set with no heap agent: %q", env["JVM_OPTS"])
	}
}

func TestJVMOptsIsManaged(t *testing.T) {
	for _, k := range managedEnvKeys {
		if k == "JVM_OPTS" {
			return
		}
	}
	t.Fatal("JVM_OPTS missing from managedEnvKeys: env drift would not recreate the container")
}

// The generic property loop already has TestBuildEnvEmitsProperties above; this
// pins the two halves that are specific to log-ips and would each ship a
// toggle that lies:
//
//  1. set -> LOG_IPS reaches the container. Without it the panel switch is
//     decorative and the IP keeps landing in the log.
//  2. unset -> LOG_IPS is ABSENT, not "true". Emitting a default here would
//     rewrite the env of every server that never touched the setting, and
//     envDrift (provision.go) turns an env change into a container RECREATE —
//     so a cosmetic default would bounce the whole fleet on next wake.
func TestBuildEnvLogIPs(t *testing.T) {
	cfg := Config{RconPassword: "x", DefaultVersion: "1.21.4"}
	base := store.Server{RamMB: 4096, Type: "PAPER", Version: "1.21.4"}

	off := base
	off.Properties = map[string]string{"log-ips": "false"}
	env, err := BuildEnv(off, nil, cfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env["LOG_IPS"] != "false" {
		t.Errorf("LOG_IPS = %q, want %q", env["LOG_IPS"], "false")
	}

	env, err = BuildEnv(base, nil, cfg, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := env["LOG_IPS"]; ok {
		t.Errorf("LOG_IPS = %q on a server that never set it, want absent (an env change forces a recreate)", v)
	}
}

// The env half of the same gate: no PATCH_DEFINITIONS for a pre-1.19 Paper, or
// itzg spends every boot applying a patch whose target file does not exist.
func TestBuildEnvProxyProtocolPrePaperGlobalSkipsPatchDefs(t *testing.T) {
	srv := store.Server{ID: "s1", RamMB: 6144, Type: "PAPER", Version: "1.8.8"}
	env, err := BuildEnv(srv, nil, Config{RconPassword: "x", ProxyProtocolToBackend: true}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := env["PATCH_DEFINITIONS"]; ok {
		t.Fatalf("PATCH_DEFINITIONS = %q, want absent — Paper 1.8.8 has no config/paper-global.yml", v)
	}
}

func TestBuildEnvEnablesConsolePipe(t *testing.T) {
	srv := store.Server{ID: "s1", Type: "PAPER", Version: "1.21.11", RamMB: 2048}
	env, err := BuildEnv(srv, nil, Config{}, false, nil, nil)
	if err != nil {
		t.Fatalf("BuildEnv: %v", err)
	}
	if env["CREATE_CONSOLE_IN_PIPE"] != "true" {
		t.Fatalf("CREATE_CONSOLE_IN_PIPE = %q, want \"true\" (itzg reads it with isTrue)", env["CREATE_CONSOLE_IN_PIPE"])
	}
	// A container created before this change has no such key, and the console
	// path stays dead until it is recreated — so this MUST read as drift.
	live := map[string]string{}
	for k, v := range env {
		live[k] = v
	}
	delete(live, "CREATE_CONSOLE_IN_PIPE")
	if !envDrift(env, live) {
		t.Fatal("envDrift = false for a container without the console pipe; it would never be recreated")
	}
}
