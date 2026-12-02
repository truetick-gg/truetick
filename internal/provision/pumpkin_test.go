package provision

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// The seed is written only for PUMPKIN and carries RCON enabled with our
// password — otherwise TPS/MSPT are dead on arrival (Pumpkin ships
// rcon.enabled=false by default).
func TestWritePumpkinConfigSeed(t *testing.T) {
	dir := t.TempDir()
	// This is a content-focused test; it doesn't care about the chown side
	// effect. chownSupported() already gates the real chown off on Windows
	// dev boxes, but stub the ownership seam too so this test's intent (seed
	// content) doesn't depend on that gate or on host OS/privileges at all.
	// The seed chowns through the jail's seam (stubJailChown) since B03.
	orig := chownFile
	chownFile = func(string, int, int) error { return nil }
	defer func() { chownFile = orig }()
	stubJailChown(t, nil)
	srv := store.Server{ID: "pk", Type: "PUMPKIN", Motd: "Pumpkin community build server"}
	if err := writePumpkinConfigSeed(srv, Config{RconPassword: "s3cret"}, dir); err != nil {
		t.Fatalf("seed: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "pumpkin.toml"))
	if err != nil {
		t.Fatalf("read seed: %v", err)
	}
	got := string(b)
	for _, want := range []string{
		"[networking.rcon]", "enabled = true", `password = "s3cret"`,
		"[networking.java]", `address = "0.0.0.0:25565"`,
		`motd = "Pumpkin community build server"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("seed missing %q:\n%s", want, got)
		}
	}
}

// Autosave must be spelled out in the seed, not inherited. Under the build we
// ran until 2026-09-05 (sha-faf8c50) Pumpkin's own generated config carried
// autosave_ticks = 0 — "autosave disabled" by its own doc comment — because
// LevelConfig derived Default while only the serde path defaulted to 6000. Both
// community servers spent six weeks with no autosave. The value is ours now.
func TestPumpkinSeedEnablesAutosave(t *testing.T) {
	got := pumpkinSeed(store.Server{ID: "pk", Type: "PUMPKIN"}, Config{RconPassword: "x"})
	if !strings.Contains(got, "[world]") || !strings.Contains(got, "autosave_ticks = 6000") {
		t.Fatalf("seed does not set autosave_ticks under [world]:\n%s", got)
	}
	// A literal 0 is the disabling value; it must never be what we write.
	if strings.Contains(got, "autosave_ticks = 0") {
		t.Fatalf("seed disables autosave:\n%s", got)
	}
}

// A non-PUMPKIN server must not get someone else's config.
func TestWritePumpkinConfigSeedSkipsOtherTypes(t *testing.T) {
	dir := t.TempDir()
	if err := writePumpkinConfigSeed(store.Server{ID: "s1", Type: "PAPER"}, Config{RconPassword: "x"}, dir); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pumpkin.toml")); !os.IsNotExist(err) {
		t.Fatalf("wrote pumpkin.toml for a PAPER server")
	}
}

// Seed-once: Pumpkin rewrites the config itself, and the community edits it
// by hand. A second seed call must leave the file byte-for-byte untouched.
func TestWritePumpkinConfigSeedIsSeedOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pumpkin.toml")
	if err := os.WriteFile(path, []byte("# edited by the community\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "pk", Type: "PUMPKIN"}
	if err := writePumpkinConfigSeed(srv, Config{RconPassword: "s3cret"}, dir); err != nil {
		t.Fatalf("seed: %v", err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "# edited by the community\n" {
		t.Fatalf("existing config overwritten: %q", string(b))
	}
}

// Ownership: their image runs as 2613:2613. Checked through the ownership seam
// — since B03 the jail's (stubJailChown), the one writeAcceptsTransfers uses;
// a real chown is unavailable on Windows and cannot hand a file to a foreign
// uid in a test anyway. chownSupported is forced true so the enforcing path
// runs deterministically regardless of the host OS this test happens to run on.
func TestWritePumpkinConfigSeedChownsToGameUID(t *testing.T) {
	dir := t.TempDir()
	type call struct {
		path     string
		uid, gid int
	}
	var calls []call
	origChown, origSupported := chownFile, chownSupported
	chownFile = func(path string, uid, gid int) error {
		calls = append(calls, call{path, uid, gid})
		return nil
	}
	chownSupported = func() bool { return true }
	defer func() { chownFile, chownSupported = origChown, origSupported }()
	stubJailChown(t, func(path string, uid, gid int) { calls = append(calls, call{path, uid, gid}) })

	if err := writePumpkinConfigSeed(store.Server{ID: "pk", Type: "PUMPKIN"}, Config{RconPassword: "s3cret"}, dir); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var sawDir, sawFile bool
	for _, c := range calls {
		if c.uid != 2613 || c.gid != 2613 {
			t.Fatalf("chown to %d:%d, want 2613:2613 (their image's USER)", c.uid, c.gid)
		}
		if c.path == dir {
			sawDir = true
		}
		if c.path == filepath.Join(dir, "pumpkin.toml") {
			sawFile = true
		}
	}
	if !sawDir || !sawFile {
		t.Fatalf("chown calls = %+v, want both the data dir and the seed file", calls)
	}
}

// On a platform that cannot change ownership at all (real-world case: Windows
// dev boxes; forced here via the seam so the test doesn't depend on host OS),
// the seed must still land on disk and writePumpkinConfigSeed must return nil
// — a hard failure here would break every local dev provision on such a box,
// not just skip an enforcement step prod (Linux) still gets.
func TestWritePumpkinConfigSeedSkipsChownWhenUnsupported(t *testing.T) {
	dir := t.TempDir()
	origChown, origSupported := chownFile, chownSupported
	chownFile = func(path string, uid, gid int) error {
		t.Fatalf("chownFile(%q, %d, %d) called even though chownSupported() is false", path, uid, gid)
		return nil
	}
	chownSupported = func() bool { return false }
	defer func() { chownFile, chownSupported = origChown, origSupported }()
	stubJailChown(t, func(path string, uid, gid int) {
		t.Fatalf("jailed chown of %q to %d:%d even though chownSupported() is false", path, uid, gid)
	})

	if err := writePumpkinConfigSeed(store.Server{ID: "pk", Type: "PUMPKIN"}, Config{RconPassword: "s3cret"}, dir); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pumpkin.toml")); err != nil {
		t.Fatalf("seed not written when chown unsupported: %v", err)
	}
}

// Provision must seed the config BEFORE creating the container: start
// Pumpkin without pumpkin.toml and RCON is off, metrics are gone, and we
// would not notice.
func TestProvisionSeedsPumpkinConfig(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	root := t.TempDir()
	cfg := Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc",
		CpusPerServer: 1, DataRoot: root,
		Profiles: func(serverType string) (ImageProfile, bool) {
			if serverType != "PUMPKIN" {
				return ImageProfile{}, false
			}
			return ImageProfile{Image: "ghcr.io/pumpkin-mc/pumpkin:sha-deadbee", GamePort: 25565, DataMount: "/pumpkin", DefaultMemoryMB: 4096}, true
		},
	}
	orig := chownFile
	chownFile = func(string, int, int) error { return nil }
	defer func() { chownFile = orig }()
	stubJailChown(t, nil)

	p := New(eng, NewPortAllocator(25600, 25699), cfg, nil)
	if _, err := p.Provision(context.Background(), store.Server{ID: "pk", Container: "mc_pk", Type: "PUMPKIN", RamMB: 4096}, nil); err != nil {
		t.Fatalf("provision: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "pk", "pumpkin.toml")); err != nil {
		t.Fatalf("pumpkin.toml not seeded: %v", err)
	}
}

// A PUMPKIN server is pinned to its baseline CPU with no burst headroom.
// Measured 2026-07-26 on DEV: the core sits at ~100% of its quota even with
// zero players and no chunks loaded, so a burst-eligible Pumpkin server would
// permanently occupy every idle core the cap allows — starving the burst
// headroom paying servers on the same node share. That idle busy-loop is fixed
// in the image we run since 2026-09-05 (0.49–0.53% idle on sha-8d0d0d3); the
// rule is kept on purpose until behaviour UNDER LOAD is measured — see the
// noBurstTypes comment in provision.go.
func TestSpecPumpkinGetsNoBurst(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc",
		CpusPerServer: 1, DataRoot: t.TempDir(),
		BurstFactor: 2.0, BurstCapCores: 6.5,
		CPUTiers: lifecycle.CPUTiers{{RamMB: 2048, CPUs: 0.5}, {RamMB: 4096, CPUs: 1.0}},
		Profiles: func(serverType string) (ImageProfile, bool) {
			if serverType != "PUMPKIN" {
				return ImageProfile{}, false
			}
			return ImageProfile{Image: "ghcr.io/pumpkin-mc/pumpkin:sha-deadbee", GamePort: 25565, DataMount: "/pumpkin", DefaultMemoryMB: 4096}, true
		},
	}
	orig := chownFile
	chownFile = func(string, int, int) error { return nil }
	defer func() { chownFile = orig }()
	stubJailChown(t, nil)

	p := New(eng, NewPortAllocator(25600, 25699), cfg, nil)
	if _, err := p.Provision(context.Background(), store.Server{ID: "pk", Container: "mc_pk", Type: "PUMPKIN", RamMB: 2048}, nil); err != nil {
		t.Fatalf("provision: %v", err)
	}
	spec, ok := eng.Created("mc_pk")
	if !ok {
		t.Fatal("not created")
	}
	if spec.CPUs != 0.5 {
		t.Fatalf("CPUs = %v, want the 2048MB baseline 0.5 with no burst multiplier", spec.CPUs)
	}
	if spec.CPUShares != 0 {
		t.Fatalf("CPUShares = %d, want 0 (a hard cap, not a weighted share)", spec.CPUShares)
	}
}

// Every other core still bursts: the no-burst rule is scoped to PUMPKIN, not a
// global kill switch for model B.
func TestSpecPaperStillBursts(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc",
		CpusPerServer: 1, DataRoot: t.TempDir(),
		BurstFactor: 2.0, BurstCapCores: 6.5,
		CPUTiers: lifecycle.CPUTiers{{RamMB: 2048, CPUs: 0.5}, {RamMB: 4096, CPUs: 1.0}},
	}
	p := New(eng, NewPortAllocator(25700, 25799), cfg, nil)
	if _, err := p.Provision(context.Background(), store.Server{ID: "pp", Container: "mc_pp", Type: "PAPER", RamMB: 4096}, nil); err != nil {
		t.Fatalf("provision: %v", err)
	}
	spec, _ := eng.Created("mc_pp")
	if spec.CPUs != 2.0 || spec.CPUShares != 1024 {
		t.Fatalf("CPUs=%v shares=%d, want 2.0 / 1024 (baseline 1.0 x burstFactor 2.0)", spec.CPUs, spec.CPUShares)
	}
}
