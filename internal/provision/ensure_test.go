package provision

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

type fixedMods struct{ mods []store.ServerMod }

func (f *fixedMods) ListServerMods(_ context.Context, _ string) ([]store.ServerMod, error) {
	return f.mods, nil
}

func ensureProv(t *testing.T, eng lifecycle.Engine, mods ModsLister) *Provisioner {
	t.Helper()
	return New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: t.TempDir(), BackupRoot: t.TempDir(),
	}, mods)
}

func TestEnsureCurrentNoDriftNoRecreate(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{}
	p := ensureProv(t, eng, mods)
	srv := store.Server{ID: "s1", Container: "mc_s1", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	// Creates, not Removed: a completed recreate clears the fake's removed flag,
	// so Removed alone cannot see one.
	if n := eng.Creates("mc_s1"); n != 1 {
		t.Fatalf("container created %d times, want 1 (no drift -> no recreate)", n)
	}
}

// The container's published game port is part of "current" too: the readiness
// probe and the edge dial srv.Addr, so a container left on another port (a
// re-provision that moved the addr, a stale container from before an agent
// restart) is a server nobody can reach while it answers pings on its own port.
// endlesshorror (na-3, 2026-09-21): container on :25710, probe on :25711, env
// identical → no recreate → "not ready within 10m" on every start.
func TestEnsureCurrentRecreatesOnPortDrift(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := ensureProv(t, eng, &fixedMods{})
	srv := store.Server{ID: "s1", Container: "mc_s1", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if addr != "127.0.0.1:25600" {
		t.Fatalf("setup: provisioned on %s, want 127.0.0.1:25600", addr)
	}

	srv.Addr = "127.0.0.1:25601"
	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	got, ok := eng.Created("mc_s1")
	if !ok || got.HostPort != 25601 {
		t.Fatalf("container game port = %d (exists=%v), want 25601", got.HostPort, ok)
	}
}

// A proxy publishes its game port under 25577/tcp, not 25565/tcp. Looking the
// binding up under the wrong key reads "not published" and would recreate every
// Velocity proxy on every wake.
func TestEnsureCurrentKeepsProxyOnItsOwnGamePort(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc",
		CpusPerServer: 1, DataRoot: t.TempDir(), BackupRoot: t.TempDir(),
		Profiles: func(serverType string) (ImageProfile, bool) {
			if serverType != "VELOCITY" {
				return ImageProfile{}, false
			}
			return ImageProfile{Image: "itzg/mc-proxy", GamePort: 25577, DataMount: "/server", NoRcon: true, DefaultMemoryMB: 512}, true
		},
	}, &fixedMods{})
	srv := store.Server{ID: "px", Container: "mc_px", Type: "VELOCITY", RamMB: 2048, State: "hibernated"}
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	if n := eng.Creates("mc_px"); n != 1 {
		t.Fatalf("proxy container created %d times, want 1", n)
	}
}

// An unreadable binding must not turn into a recreate: EnsureCurrent runs on
// every wake, so a flaky inspect would otherwise churn containers fleet-wide.
func TestEnsureCurrentKeepsContainerWhenPortUnreadable(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := ensureProv(t, eng, &fixedMods{})
	srv := store.Server{ID: "s1", Container: "mc_s1", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	eng.SetHostPortErr("mc_s1", errors.New("inspect: daemon busy"))

	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	// Creates, not Removed: a completed recreate clears the fake's removed flag.
	if n := eng.Creates("mc_s1"); n != 1 {
		t.Fatalf("container created %d times, want 1 (unreadable port binding must not recreate)", n)
	}
}

func TestEnsureCurrentRecreatesOnModsDrift(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{}
	p := ensureProv(t, eng, mods)
	srv := store.Server{ID: "s1", Container: "mc_s1", Type: "FABRIC", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr

	mods.mods = []store.ServerMod{{Source: "modrinth", ProjectID: "sodium"}} // user added a mod
	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	spec, ok := eng.Created("mc_s1")
	if !ok {
		t.Fatal("container must be recreated")
	}
	if spec.Env["MODRINTH_PROJECTS"] != "sodium" {
		t.Fatalf("recreated env MODRINTH_PROJECTS = %q, want sodium", spec.Env["MODRINTH_PROJECTS"])
	}

	mods.mods = nil // user removed the mod -> drift the other way
	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	spec, _ = eng.Created("mc_s1")
	if spec.Env["MODRINTH_PROJECTS"] != "" {
		t.Fatal("removed mod must disappear from env")
	}
}

// Resource-drift at model-B mechanics being armed is fixed IN PLACE via
// UpdateResources: env doesn't drift, so Remove/Create must not fire, but the
// live CPU cap/shares must move to the burst-armed values. Arrange: a
// container created BEFORE BurstFactor was armed (old caps: cpus=baseline,
// shares=0, via a factor=0 provisioner), then EnsureCurrent is called through
// a second provisioner sharing the same engine/data dirs but with
// BurstFactor=2/BurstCapCores=6.5 — the actual drift scenario this branch
// exists for (a config rollout, not a server property change).
func TestEnsureCurrentUpdatesCPUInPlace(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{}
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	base := Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: backupRoot,
	}
	before := New(eng, NewPortAllocator(25600, 25699), base, mods)
	srv := store.Server{ID: "s1", Container: "mc_s1", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := before.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr
	if cpus, shares, err := eng.CPUResources(context.Background(), "mc_s1"); err != nil || cpus != 1.0 || shares != 0 {
		t.Fatalf("precondition: pre-W3 caps = (%v,%d,%v), want (1.0,0,nil)", cpus, shares, err)
	}

	armed := base
	armed.BurstFactor, armed.BurstCapCores = 2.0, 6.5
	p := New(eng, NewPortAllocator(25600, 25699), armed, mods)

	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	if eng.Removed("mc_s1") {
		t.Fatal("resource drift must be fixed in place, never via recreate")
	}
	if got := eng.Creates("mc_s1"); got != 1 {
		t.Fatalf("Creates(mc_s1) = %d, want 1 (only the original Provision)", got)
	}
	cpus, shares, err := eng.CPUResources(context.Background(), "mc_s1")
	if err != nil {
		t.Fatal(err)
	}
	if cpus != 2.0 || shares != 1024 {
		t.Fatalf("CPUResources = (%v,%d), want (2.0,1024)", cpus, shares)
	}
}

// At BurstFactor==0 EnsureCurrent must not touch resources at all (zero
// UpdateResources calls) — today's behavior bit-for-bit. Since fix round 1 it
// holds for a different reason than a guard: the reconcile always compares, and
// on an unarmed node the desired plan IS what the container already runs
// (baseline cap, default weight), so there is no drift to write. The
// distinction matters — see TestReconcileCPUUnarmedNodeRollsBackStaleBurst for
// the case where an unarmed node DOES write.
func TestEnsureCurrentNoResourceTouchWhenOff(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{}
	p := ensureProv(t, eng, mods) // BurstFactor defaults to 0 (off)
	srv := store.Server{ID: "s1", Container: "mc_s1", Type: "PAPER", Version: "1.20.6", RamMB: 4096, State: "hibernated"}
	addr, err := p.Provision(context.Background(), srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Addr = addr

	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	if got := eng.UpdateResourcesCalls("mc_s1"); got != 0 {
		t.Fatalf("UpdateResourcesCalls(mc_s1) = %d, want 0 (factor==0 must not touch resources)", got)
	}
	cpus, shares, err := eng.CPUResources(context.Background(), "mc_s1")
	if err != nil {
		t.Fatal(err)
	}
	if cpus != 1.0 || shares != 0 {
		t.Fatalf("CPUResources = (%v,%d), want (1.0,0) unchanged", cpus, shares)
	}
}

// TestEnvDrift checks the drift-detection helper directly.
func TestEnvDrift(t *testing.T) {
	cases := []struct {
		name    string
		desired map[string]string
		actual  map[string]string
		want    bool
	}{
		{
			name:    "equal maps no drift",
			desired: map[string]string{"TYPE": "PAPER", "VERSION": "1.20.6"},
			actual:  map[string]string{"TYPE": "PAPER", "VERSION": "1.20.6"},
			want:    false,
		},
		{
			name:    "desired key changed",
			desired: map[string]string{"TYPE": "FABRIC", "VERSION": "1.20.6"},
			actual:  map[string]string{"TYPE": "PAPER", "VERSION": "1.20.6"},
			want:    true,
		},
		{
			name:    "managed key present in actual but absent in desired",
			desired: map[string]string{"TYPE": "PAPER", "VERSION": "1.20.6"},
			actual:  map[string]string{"TYPE": "PAPER", "VERSION": "1.20.6", "MODRINTH_PROJECTS": "sodium"},
			want:    true,
		},
		{
			name:    "unmanaged PATH in actual ignored",
			desired: map[string]string{"TYPE": "PAPER", "VERSION": "1.20.6"},
			actual:  map[string]string{"TYPE": "PAPER", "VERSION": "1.20.6", "PATH": "/usr/bin"},
			want:    false,
		},
		// Previously-missed keys: MODRINTH_MODPACK, MODRINTH_VERSION, CF_SLUG,
		// CF_FILE_ID, CF_API_KEY were absent from the old inline watchlist.
		{
			name:    "MODRINTH_MODPACK present in actual but absent in desired is drift",
			desired: map[string]string{"TYPE": "FABRIC", "VERSION": "1.20.6"},
			actual:  map[string]string{"TYPE": "FABRIC", "VERSION": "1.20.6", "MODRINTH_MODPACK": "some-pack"},
			want:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := envDrift(tc.desired, tc.actual); got != tc.want {
				t.Fatalf("envDrift = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestManagedEnvKeysCoversAllBuildEnvOutputs is a skew-tripwire: it calls
// BuildEnv with representative inputs, unions all emitted keys, and asserts
// every one appears in managedEnvKeys. A future contributor who adds a key to
// BuildEnv without updating managedEnvKeys will see this test fail.
func TestManagedEnvKeysCoversAllBuildEnvOutputs(t *testing.T) {
	managedSet := map[string]bool{}
	for _, k := range managedEnvKeys {
		managedSet[k] = true
	}

	cfgWithKey := Config{
		DefaultVersion: "1.20.6",
		RconPassword:   "pw",
		CFAPIKey:       "cf-key",
	}
	cfgNoKey := Config{DefaultVersion: "1.20.6", RconPassword: "pw"}

	cases := []struct {
		name      string
		srv       store.Server
		mods      []store.ServerMod
		cfg       Config
		setupOnly bool
		installed *Installed
	}{
		{
			name:      "plain FABRIC with both-source mods and CF key",
			srv:       store.Server{Type: "FABRIC", Version: "1.20.6", RamMB: 2048},
			mods:      []store.ServerMod{{Source: "modrinth", ProjectID: "sodium"}, {Source: "curseforge", ProjectID: "jei", VersionSpec: "1.0"}},
			cfg:       cfgWithKey,
			setupOnly: false,
		},
		{
			name:      "MODRINTH modpack setupOnly",
			srv:       store.Server{ModpackPlatform: "MODRINTH", ModpackRef: "pack", ModpackVersion: "1.0", RamMB: 2048},
			cfg:       cfgNoKey,
			setupOnly: true,
		},
		{
			name: "CURSEFORGE modpack",
			srv:  store.Server{ModpackPlatform: "CURSEFORGE", ModpackRef: "slug", ModpackVersion: "123", RamMB: 2048},
			cfg:  cfgWithKey,
		},
		// installed != nil cases: this is the branch Task 7 added (boot from a
		// jar already on disk instead of letting itzg re-resolve it from a
		// vendor API). Without these, this tripwire would not catch a missing
		// CUSTOM_SERVER/FAMILY entry — nor would it have caught a missing
		// PAPER_CUSTOM_JAR in Task 1.
		{
			name:      "PAPER boots from installed jar",
			srv:       store.Server{Type: "PAPER", Version: "1.21.11", RamMB: 2048},
			cfg:       cfgNoKey,
			installed: &Installed{Jar: "/data/paper-1.21.11-132.jar", Build: "132"},
		},
		{
			name:      "PURPUR boots from installed jar (routes through CUSTOM+FAMILY)",
			srv:       store.Server{Type: "PURPUR", Version: "1.21.11", RamMB: 2048},
			cfg:       cfgNoKey,
			installed: &Installed{Jar: "/data/purpur-1.21.11-2401.jar", Build: "2401"},
		},
		{
			name:      "VANILLA boots from installed jar (routes through CUSTOM+FAMILY)",
			srv:       store.Server{Type: "VANILLA", Version: "1.21.11", RamMB: 2048},
			cfg:       cfgNoKey,
			installed: &Installed{Jar: "/data/minecraft_server.1.21.11.jar"},
		},
	}

	emitted := map[string]bool{}
	for _, tc := range cases {
		env, err := BuildEnv(tc.srv, tc.mods, tc.cfg, tc.setupOnly, tc.installed, nil)
		if err != nil {
			t.Fatalf("BuildEnv(%s): %v", tc.name, err)
		}
		for k := range env {
			emitted[k] = true
		}
	}

	for k := range emitted {
		if !managedSet[k] {
			t.Errorf("BuildEnv emits key %q which is NOT in managedEnvKeys — add it", k)
		}
	}
}

// The panel's list and the container's env are different questions. Filtering
// happens where the env is built, never inside ListServerMods — an owner has
// to keep seeing the entry in order to remove it.
func TestSpecOmitsFatalModsOnTheLocalPath(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{mods: []store.ServerMod{
		{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK},
		{Source: "modrinth", ProjectID: "emotecraft", InstallState: store.ModStatePrereleaseOnly},
	}}
	p := New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: t.TempDir(), BackupRoot: t.TempDir(),
		SkipFatalMods: true,
	}, mods)

	srv := store.Server{ID: "s1", Container: "mc_s1", Type: "PAPER", Version: "1.21.11", RamMB: 4096, State: "hibernated"}
	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatal(err)
	}
	spec, ok := eng.Created("mc_s1")
	if !ok {
		t.Fatal("container must be created")
	}
	if spec.Env["MODRINTH_PROJECTS"] != "chunky" {
		t.Fatalf("MODRINTH_PROJECTS = %q, want \"chunky\"", spec.Env["MODRINTH_PROJECTS"])
	}
}

// The kill switch, on the local path too.
func TestSpecKeepsFatalModsWhenSkipDisabled(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{mods: []store.ServerMod{
		{Source: "modrinth", ProjectID: "emotecraft", InstallState: store.ModStatePrereleaseOnly},
	}}
	p := ensureProv(t, eng, mods) // SkipFatalMods defaults to false there
	srv := store.Server{ID: "s2", Container: "mc_s2", Type: "PAPER", Version: "1.21.11", RamMB: 4096, State: "hibernated"}
	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatal(err)
	}
	spec, _ := eng.Created("mc_s2")
	if spec.Env["MODRINTH_PROJECTS"] != "emotecraft" {
		t.Fatalf("with the switch off nothing is filtered, got %q", spec.Env["MODRINTH_PROJECTS"])
	}
}

// I1 (review round 1): the drop must leave a trace on the local path too, the
// same as cluster.SpecFromStore's — see that test's doc for why the Discord
// alert alone is not an instrument for "did this boot drop anything".
func TestSpecLogsWhatItDroppedOnTheLocalPath(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{mods: []store.ServerMod{
		{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK},
		{Source: "modrinth", ProjectID: "emotecraft", InstallState: store.ModStatePrereleaseOnly},
	}}
	p := New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: t.TempDir(), BackupRoot: t.TempDir(),
		SkipFatalMods: true,
	}, mods)

	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })

	srv := store.Server{ID: "s3", Container: "mc_s3", Type: "PAPER", Version: "1.21.11", RamMB: 4096, State: "hibernated"}
	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatal(err)
	}

	line := logs.String()
	if !strings.Contains(line, "s3") {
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

// The negative twin of the test above (review round 2): nothing dropped must
// not log a line at all — mirrors internal/cluster's
// TestSpecFromStoreLogsNothingWhenNothingDropped, which had this guard on
// the cluster path but not, until now, on the local-provision path.
func TestSpecLogsNothingWhenNothingDroppedOnTheLocalPath(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{mods: []store.ServerMod{
		{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK},
	}}
	p := New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: t.TempDir(), BackupRoot: t.TempDir(),
		SkipFatalMods: true,
	}, mods)

	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })

	srv := store.Server{ID: "s6", Container: "mc_s6", Type: "PAPER", Version: "1.21.11", RamMB: 4096, State: "hibernated"}
	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatal(err)
	}

	if logs.Len() != 0 {
		t.Errorf("expected no log line when nothing was dropped, got %q", logs.String())
	}
}

// M4 (review round 1): the filter held only by construction (it runs before
// the setupOnly branch even looks at mods) — pin it so a future refactor that
// moves the filter after a setupOnly early-return cannot silently reopen the
// install-pass path to a fatal entry.
func TestSpecFiltersFatalModsEvenForSetupOnly(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{mods: []store.ServerMod{
		{Source: "modrinth", ProjectID: "chunky", InstallState: store.ModStateOK},
		{Source: "modrinth", ProjectID: "emotecraft", InstallState: store.ModStatePrereleaseOnly},
	}}
	p := New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: t.TempDir(), BackupRoot: t.TempDir(),
		SkipFatalMods: true,
	}, mods)

	srv := store.Server{ID: "s4", Container: "mc_s4", Type: "PAPER", Version: "1.21.11", RamMB: 4096}
	spec, err := p.Spec(context.Background(), srv, 25601, true)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Env["MODRINTH_PROJECTS"] != "chunky" {
		t.Fatalf("setupOnly MODRINTH_PROJECTS = %q, want \"chunky\" (fatal entry must be filtered on the install pass too)", spec.Env["MODRINTH_PROJECTS"])
	}
}

// M5 (review round 1): when every entry is fatal the var must still be
// PRESENT and empty, never omitted — env.go's own doc says mc-image-helper
// only reconciles (and removes orphaned jars for) a manifest that exists at
// all, so omitting MODRINTH_PROJECTS after the last mod is filtered would
// strand any previously-installed jar in mods/ forever instead of removing it.
func TestSpecAllFatalModsLeavesModrinthProjectsPresentAndEmpty(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	mods := &fixedMods{mods: []store.ServerMod{
		{Source: "modrinth", ProjectID: "emotecraft", InstallState: store.ModStatePrereleaseOnly},
	}}
	p := New(eng, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "pw",
		CpusPerServer: 1, RconPortOffset: 1000, DataRoot: t.TempDir(), BackupRoot: t.TempDir(),
		SkipFatalMods: true,
	}, mods)

	srv := store.Server{ID: "s5", Container: "mc_s5", Type: "PAPER", Version: "1.21.11", RamMB: 4096, State: "hibernated"}
	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatal(err)
	}
	spec, ok := eng.Created("mc_s5")
	if !ok {
		t.Fatal("container must be created")
	}
	val, present := spec.Env["MODRINTH_PROJECTS"]
	if !present {
		t.Fatal("MODRINTH_PROJECTS must stay PRESENT (empty) when every entry is filtered, not omitted")
	}
	if val != "" {
		t.Fatalf("MODRINTH_PROJECTS = %q, want empty when every entry is filtered", val)
	}
}
