package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

func TestPortAllocator(t *testing.T) {
	p := NewPortAllocator(25600, 25602)
	got, err := p.Allocate([]int{25600})
	if err != nil || got != 25601 {
		t.Fatalf("allocate = %d %v, want 25601", got, err)
	}
	if _, err := p.Allocate([]int{25600, 25601, 25602}); err == nil {
		t.Fatal("expected exhaustion error")
	}
}

func TestAllocateDoesNotHandOutSamePortTwice(t *testing.T) {
	a := NewPortAllocator(25000, 25002)
	p1, err1 := a.Allocate(nil)
	p2, err2 := a.Allocate(nil) // same empty `used` snapshot
	if err1 != nil || err2 != nil {
		t.Fatalf("alloc err: %v %v", err1, err2)
	}
	if p1 == p2 {
		t.Fatalf("allocator handed out %d twice", p1)
	}
}

func TestReleaseLetsPortBeReused(t *testing.T) {
	a := NewPortAllocator(25000, 25000) // single-port range
	p1, err := a.Allocate(nil)
	if err != nil {
		t.Fatalf("first alloc: %v", err)
	}
	if _, err := a.Allocate(nil); err == nil {
		t.Fatal("expected exhaustion before release")
	}
	a.Release(p1)
	p2, err := a.Allocate(nil)
	if err != nil {
		t.Fatalf("alloc after release: %v", err)
	}
	if p2 != p1 {
		t.Fatalf("after release got %d, want reused %d", p2, p1)
	}
}

func TestUsedPorts(t *testing.T) {
	used := UsedPorts([]store.Server{{Addr: "127.0.0.1:25600"}, {Addr: ""}, {Addr: "127.0.0.1:25605"}})
	if len(used) != 2 || used[0] != 25600 || used[1] != 25605 {
		t.Fatalf("used = %v", used)
	}
}

func TestCPUPlan(t *testing.T) {
	cases := []struct {
		name                 string
		baseline, burst, cap float64
		wantCPUs             float64
		wantShares           int64
	}{
		{"off: burst 0 → cap=baseline, docker default shares", 1.0, 0, 6.5, 1.0, 0},
		{"burst below node cap", 1.0, 2.0, 6.5, 2.0, 1024},
		{"burst clipped to node cap", 4.0, 8.0, 6.5, 6.5, 4096},
		{"cap 0 = unclipped", 1.0, 3.0, 0, 3.0, 1024},
		{"fractional baseline keeps proportional shares", 0.25, 1.0, 6.5, 1.0, 256},
	}
	for _, c := range cases {
		gotCPUs, gotShares := cpuPlan(c.baseline, c.burst, c.cap)
		if gotCPUs != c.wantCPUs || gotShares != c.wantShares {
			t.Errorf("%s: cpuPlan(%v,%v,%v) = (%v,%d) want (%v,%d)", c.name, c.baseline, c.burst, c.cap, gotCPUs, gotShares, c.wantCPUs, c.wantShares)
		}
	}
}

func TestSpecUsesTierBurstColumn(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{
		Image: "img", DataRoot: t.TempDir(), BackupRoot: t.TempDir(), RconPassword: "x", RconPortOffset: 100,
		CpusPerServer: 1.0,
		CPUTiers:      lifecycle.CPUTiers{{RamMB: 8192, CPUs: 1.0, Burst: 3.0}}.Sorted(),
		BurstFactor:   0, // factor OFF — the column alone must arm model B
		BurstCapCores: 6.5,
	}
	p := New(eng, NewPortAllocator(25565, 25600), cfg, nil)
	spec, err := p.Spec(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 8192, Type: "PAPER", Addr: "0.0.0.0:25565"}, 25565, false)
	if err != nil {
		t.Fatal(err)
	}
	if spec.CPUs != 3.0 || spec.CPUShares != 1024 {
		t.Fatalf("spec cpus/shares = %v/%d, want 3.0/1024", spec.CPUs, spec.CPUShares)
	}
}

func TestProvisionBuildsSpec(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, DataRoot: t.TempDir()}, nil)
	addr, err := p.Provision(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 4096}, nil)
	if err != nil || addr != "127.0.0.1:25600" {
		t.Fatalf("provision = %q %v", addr, err)
	}
	spec, ok := eng.Created("mc_s1")
	// MemoryMB (container limit) stays the full tier; MEMORY (JVM heap) is the
	// reduced HeapMB(4096)=3072 (ADR-0040 headroom).
	if !ok || spec.MemoryMB != 4096 || spec.CPUs != 1 || spec.Env["TYPE"] != "PAPER" ||
		spec.Env["ENABLE_RCON"] != "TRUE" || spec.Env["MEMORY"] != "3072M" {
		t.Fatalf("spec = %+v ok=%v", spec, ok)
	}
	if err := p.Deprovision(context.Background(), store.Server{ID: "s1", Container: "mc_s1"}); err != nil || !eng.Removed("mc_s1") {
		t.Fatalf("deprovision err=%v removed=%v", err, eng.Removed("mc_s1"))
	}
}

// TestProvisionVelocitySpecUsesProfile: a server whose Type has an image
// profile (Task 2/3) gets the profile's image/GamePort/DataMount/NoRcon in
// its ContainerSpec instead of the itzg/minecraft-server defaults.
func TestProvisionVelocitySpecUsesProfile(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc",
		CpusPerServer: 1, DataRoot: t.TempDir(),
		Profiles: func(serverType string) (ImageProfile, bool) {
			if serverType != "VELOCITY" {
				return ImageProfile{}, false
			}
			return ImageProfile{
				Image: "itzg/mc-proxy", GamePort: 25577, DataMount: "/server", NoRcon: true,
				DefaultMemoryMB: 512, PinEnv: map[string]string{"VELOCITY_VERSION": "4.0.0"},
			}, true
		},
	}
	p := New(eng, NewPortAllocator(25600, 25699), cfg, nil)
	if _, err := p.Provision(context.Background(), store.Server{ID: "px", Container: "mc_px", Type: "VELOCITY", RamMB: 2048}, nil); err != nil {
		t.Fatalf("provision: %v", err)
	}
	spec, ok := eng.Created("mc_px")
	if !ok {
		t.Fatal("not created")
	}
	if spec.Image != "itzg/mc-proxy" || spec.GamePort != 25577 || spec.DataMount != "/server" || !spec.NoRcon {
		t.Fatalf("spec = %+v, want image=itzg/mc-proxy gamePort=25577 dataMount=/server noRcon=true", spec)
	}
}

// TestProvisionPumpkinSpecUsesProfile: a profiled PUMPKIN server gets its
// image/port/mount from the profile, but, unlike VELOCITY, KEEPS RCON
// published — the panel's TPS/MSPT reading depends on it.
func TestProvisionPumpkinSpecUsesProfile(t *testing.T) {
	// Provision now seeds pumpkin.toml (Task 3), which chowns to the fixed
	// game uid 2613:2613 — stub the seam since real os.Chown is unsupported
	// on Windows and this test only cares about the resulting container spec.
	// Since B03 the seed chowns through the jail's seam (stubJailChown).
	origChown := chownFile
	chownFile = func(string, int, int) error { return nil }
	defer func() { chownFile = origChown }()
	stubJailChown(t, nil)

	eng := lifecycle.NewFakeEngine()
	cfg := Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc",
		CpusPerServer: 1, DataRoot: t.TempDir(),
		Profiles: func(serverType string) (ImageProfile, bool) {
			if serverType != "PUMPKIN" {
				return ImageProfile{}, false
			}
			return ImageProfile{
				Image: "ghcr.io/pumpkin-mc/pumpkin:sha-deadbee", GamePort: 25565,
				DataMount: "/pumpkin", NoRcon: false, DefaultMemoryMB: 4096,
			}, true
		},
	}
	p := New(eng, NewPortAllocator(25600, 25699), cfg, nil)
	if _, err := p.Provision(context.Background(), store.Server{ID: "pk", Container: "mc_pk", Type: "PUMPKIN", RamMB: 4096}, nil); err != nil {
		t.Fatalf("provision: %v", err)
	}
	spec, ok := eng.Created("mc_pk")
	if !ok {
		t.Fatal("not created")
	}
	if spec.Image != "ghcr.io/pumpkin-mc/pumpkin:sha-deadbee" || spec.GamePort != 25565 || spec.DataMount != "/pumpkin" || spec.NoRcon {
		t.Fatalf("spec = %+v", spec)
	}
	if spec.RconHostPort == 0 {
		t.Fatalf("RCON not published: TPS/MSPT would be dead on arrival")
	}
}

// TestProvisionPaperSpecHasZeroProfileFields: a server type with no profile
// (or a nil Profiles func, matching production configs with no VELOCITY
// servers) keeps the legacy zero-value GamePort/DataMount/NoRcon, which
// lifecycle's *OrDefault helpers read as "use the itzg/minecraft-server
// defaults" (25565//data/RCON on).
func TestProvisionPaperSpecHasZeroProfileFields(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, DataRoot: t.TempDir()}, nil)
	if _, err := p.Provision(context.Background(), store.Server{ID: "s1b", Container: "mc_s1b", RamMB: 4096}, nil); err != nil {
		t.Fatalf("provision: %v", err)
	}
	spec, ok := eng.Created("mc_s1b")
	if !ok {
		t.Fatal("not created")
	}
	if spec.GamePort != 0 || spec.DataMount != "" || spec.NoRcon {
		t.Fatalf("spec = %+v, want zero-value GamePort/DataMount/NoRcon", spec)
	}
}

func TestProvisionSetsRconPort(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, RconPortOffset: 1000, DataRoot: t.TempDir()}, nil)
	if _, err := p.Provision(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 4096}, nil); err != nil {
		t.Fatal(err)
	}
	spec, _ := eng.Created("mc_s1")
	if spec.HostPort != 25600 || spec.RconHostPort != 26600 {
		t.Fatalf("ports game=%d rcon=%d (want 25600/26600)", spec.HostPort, spec.RconHostPort)
	}
}

func TestProvisionUsesServerTypeVersion(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, RconPortOffset: 1000, DataRoot: t.TempDir()}, nil)
	_, err := p.Provision(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 4096, Type: "PURPUR", Version: "1.21.1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := eng.Created("mc_s1")
	if spec.Env["TYPE"] != "PURPUR" || spec.Env["VERSION"] != "1.21.1" {
		t.Fatalf("env type=%q version=%q", spec.Env["TYPE"], spec.Env["VERSION"])
	}
	// fallback to PAPER + cfg.DefaultVersion when empty:
	_, _ = p.Provision(context.Background(), store.Server{ID: "s2", Container: "mc_s2", RamMB: 4096}, nil)
	d, _ := eng.Created("mc_s2")
	if d.Env["TYPE"] != "PAPER" || d.Env["VERSION"] != "1.20.6" {
		t.Fatalf("fallback env type=%q version=%q", d.Env["TYPE"], d.Env["VERSION"])
	}
}

func TestProvisionSetsDataDir(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	root := t.TempDir()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, RconPortOffset: 1000, DataRoot: root}, nil)
	if _, err := p.Provision(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 4096}, nil); err != nil {
		t.Fatal(err)
	}
	spec, _ := eng.Created("mc_s1")
	want := filepath.Join(root, "s1")
	if spec.DataDir != want {
		t.Fatalf("DataDir = %q, want %q", spec.DataDir, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("data dir not created: %v", err)
	}
	// deprovision removes the data dir
	if err := p.Deprovision(context.Background(), store.Server{ID: "s1", Container: "mc_s1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Fatalf("data dir survived deprovision: %v", err)
	}
}

func TestDeprovisionRemovesBackups(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(backupRoot, "s1"), 0o755)
	_ = os.WriteFile(filepath.Join(backupRoot, "s1", "x.tar.gz"), []byte("z"), 0o644)
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "i", DefaultVersion: "1", RconPassword: "rc", CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: backupRoot}, nil)
	if err := p.Deprovision(context.Background(), store.Server{ID: "s1", Container: "mc_s1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(backupRoot, "s1")); !os.IsNotExist(err) {
		t.Fatalf("backups survived deprovision: %v", err)
	}
}

// Deprovision joins the id onto both roots and removes the result, so an id
// that is not a single, undotted path component is refused before anything is
// touched: "" is the data root itself — every server on the node — and ".."
// its parent; ".rcon" and "cluster" are the platform's own state beside the
// data (the node's RCON key, na-1's cluster CA). The container is not touched
// either: its name comes from the same id, and the Docker SDK joins it into
// the request path — "a/../x" would force-remove container x (orphan-guard
// review 4, I-2). The refusal is an ALERT: no caller surfaces it.
func TestDeprovisionRefusesAnIDThatIsNotAServerID(t *testing.T) {
	logs := &bytes.Buffer{}
	old := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(old) })
	node := filepath.Join(t.TempDir(), "node")
	dataRoot, backupRoot := filepath.Join(node, "data"), filepath.Join(node, "backups")
	plantWorld(t, filepath.Join(dataRoot, "s1"))
	kept := []string{
		filepath.Join(dataRoot, ".rcon", "key"),
		filepath.Join(dataRoot, "cluster", "ca.crt"),
		filepath.Join(backupRoot, "s1", "b1.tar.gz"),
		filepath.Join(node, "keep"),
	}
	for _, f := range kept {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "i", DefaultVersion: "1", RconPassword: "rc", CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: backupRoot}, nil)
	for _, id := range []string{"", ".", "..", "a/b", "a/../s1", ".rcon", ".orphans", "cluster"} {
		for name, deprovision := range map[string]func(context.Context, store.Server) error{
			"Deprovision":           p.Deprovision,
			"DeprovisionKeepBackup": p.DeprovisionKeepBackup,
		} {
			logs.Reset()
			if err := deprovision(context.Background(), freshSrv(id)); err == nil {
				t.Fatalf("%s(%q): want a refusal", name, id)
			}
			if eng.Removed("mc_"+id) || eng.Removed("mc_s1") || eng.Removed("s1") {
				t.Fatalf("%s(%q): a refused id reached the engine — its container name is built from the id", name, id)
			}
			if !strings.Contains(logs.String(), "ALERT deprovision: "+strconv.Quote(id)+" is not a server id") {
				t.Fatalf("%s(%q): the refusal must be an ALERT naming the id, got:\n%s", name, id, logs.String())
			}
		}
	}
	if got := mustRead(t, filepath.Join(dataRoot, "s1", "world", "level.dat")); got != "someone else's world" {
		t.Fatalf("s1 was touched by a refused deprovision: %q", got)
	}
	for _, f := range kept {
		if got := mustRead(t, f); got != "keep" {
			t.Fatalf("%s was touched by a refused deprovision: %q", f, got)
		}
	}
	if entries, err := os.ReadDir(backupRoot); err != nil || len(entries) != 1 {
		t.Fatalf("a refused deprovision set something aside in %s: %v %v", backupRoot, entries, err)
	}
}

// TestDeprovisionKeepBackupPreservesBackups is the mirror-image of
// TestDeprovisionRemovesBackups: DeprovisionKeepBackup removes the container
// and the data dir but must keep the backup directory (and its contents)
// intact on disk (critical fix, Task B5 review: the free-tier reaper backs
// up right before deprovisioning, and the old plain Deprovision wiped that
// backup before the nightly offsite-mirror cron could copy it to R2). Kept
// under .orphans, not under the id: see
// TestDeprovisionKeepBackupSetsTheBackupDirAside.
func TestDeprovisionKeepBackupPreservesBackups(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	dataDir := filepath.Join(dataRoot, "s1")
	_ = os.MkdirAll(dataDir, 0o755)
	backupDir := filepath.Join(backupRoot, "s1")
	_ = os.MkdirAll(backupDir, 0o755)
	backupFile := filepath.Join(backupDir, "x.tar.gz")
	_ = os.WriteFile(backupFile, []byte("z"), 0o644)
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "i", DefaultVersion: "1", RconPassword: "rc", CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: backupRoot}, nil)

	if err := p.DeprovisionKeepBackup(context.Background(), store.Server{ID: "s1", Container: "mc_s1"}); err != nil {
		t.Fatal(err)
	}
	if !eng.Removed("mc_s1") {
		t.Fatal("container must be removed")
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("data dir survived DeprovisionKeepBackup: %v", err)
	}
	if _, err := os.Stat(backupDir); !os.IsNotExist(err) {
		t.Fatalf("the backup dir must leave the id's path, got: %v", err)
	}
	kept, err := filepath.Glob(filepath.Join(backupRoot, OrphansDir, "s1-reaped-*", "x.tar.gz"))
	if err != nil || len(kept) != 1 {
		t.Fatalf("the backup must survive under .orphans/s1-reaped-*, found %v (%v)", kept, err)
	}
	if b, err := os.ReadFile(kept[0]); err != nil || string(b) != "z" {
		t.Fatalf("backup file must survive intact: content=%q err=%v", b, err)
	}
}

func TestRconAddr(t *testing.T) {
	got, err := RconAddr("127.0.0.1:25600", 1000)
	if err != nil || got != "127.0.0.1:26600" {
		t.Fatalf("RconAddr = %q %v", got, err)
	}
}

// UsedPortsExcept must omit the named server's own port: on re-provision its
// stale addr is actually free, and counting it would walk the port forward on
// every recreation.
func TestUsedPortsExceptOmitsOwnAddr(t *testing.T) {
	servers := []store.Server{
		{ID: "a", Addr: "127.0.0.1:25600"},
		{ID: "b", Addr: "127.0.0.1:25601"},
		{ID: "c", Addr: ""}, // never provisioned — no port
	}
	got := UsedPortsExcept(servers, "a")
	if len(got) != 1 || got[0] != 25601 {
		t.Fatalf("UsedPortsExcept = %v, want [25601]", got)
	}
}

// EnsureCurrent does Remove-then-Create to apply env drift. A transient Create
// failure after the Remove must be retried once so the joining player isn't
// dropped to the next reconcile tick. A double failure still falls back to the
// reconciler.
func TestEnsureCurrentRetriesCreateOnce(t *testing.T) {
	prev := ensureCreateBackoff
	ensureCreateBackoff = time.Millisecond // keep the test fast
	defer func() { ensureCreateBackoff = prev }()

	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, DataRoot: t.TempDir()}, nil)

	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 4096, Addr: "127.0.0.1:25600", Version: "1.21.1"}
	// Seed a live container with a stale env (different VERSION) so EnsureCurrent
	// detects drift and takes the Remove+Create recreate path. It sits on
	// srv.Addr's port so env is the only drift under test.
	if err := eng.Create(context.Background(), lifecycle.ContainerSpec{Name: "mc_s1", HostPort: 25600, Env: map[string]string{"VERSION": "1.20.6"}}); err != nil {
		t.Fatal(err)
	}
	baseline := eng.Creates("mc_s1") // the seeding Create

	// First post-Remove Create fails, the retry succeeds.
	eng.SetCreateFails(1)
	if err := p.EnsureCurrent(context.Background(), srv); err != nil {
		t.Fatalf("EnsureCurrent should recover via one retry, got %v", err)
	}
	// Two more Create calls: the failed one + the successful retry.
	if n := eng.Creates("mc_s1") - baseline; n != 2 {
		t.Fatalf("Create called %d times during recreate, want 2 (initial fail + retry)", n)
	}
	if _, ok := eng.Created("mc_s1"); !ok {
		t.Fatal("container missing after EnsureCurrent retry")
	}
}

func TestSpecCPUsFromTier(t *testing.T) {
	p := New(nil, NewPortAllocator(25600, 25699), Config{
		Image:         "itzg/minecraft-server",
		CpusPerServer: 1.0, // fallback
		CPUTiers: lifecycle.CPUTiers{
			{RamMB: 2048, CPUs: 0.5},
			{RamMB: 4096, CPUs: 1.0},
		}.Sorted(),
		DataRoot: t.TempDir(),
	}, nil)
	spec, err := p.Spec(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 2048, Addr: "127.0.0.1:25601"}, 25601, false)
	if err != nil {
		t.Fatal(err)
	}
	if spec.CPUs != 0.5 {
		t.Errorf("2GB server: CPUs=%v want 0.5", spec.CPUs)
	}
}

func TestWriteProxyProtocolPatchPaperWritesFile(t *testing.T) {
	dir := t.TempDir()
	if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "PAPER"}, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".mchost-patches", "proxy-protocol.json"))
	if err != nil {
		t.Fatalf("patch file not written: %v", err)
	}
	if string(b) != proxyProtocolPatchJSON {
		t.Fatalf("patch content mismatch:\ngot  %s\nwant %s", b, proxyProtocolPatchJSON)
	}
	// Guard the itzg directory-mode format: PATCH_DEFINITIONS names a DIRECTORY,
	// so each file must be a single PatchDefinition ({file, ops}), never a PatchSet
	// ({"patches":[...]}). A PatchSet makes mc-image-helper fail with
	// `Unrecognized field "patches"` and the container crash-loops (prod incident
	// 2026-06-23). This check would have caught it; the old test only compared to
	// the (wrong) const, which was tautological.
	var pd map[string]any
	if err := json.Unmarshal(b, &pd); err != nil {
		t.Fatalf("patch JSON invalid: %v", err)
	}
	if _, isSet := pd["patches"]; isSet {
		t.Fatal(`patch must be a single PatchDefinition (directory mode), not a {"patches":[...]} PatchSet`)
	}
	if pd["file"] != "/data/config/paper-global.yml" {
		t.Fatalf(`patch "file" = %v, want /data/config/paper-global.yml`, pd["file"])
	}
	if _, ok := pd["ops"]; !ok {
		t.Fatal(`patch missing "ops"`)
	}
}

func TestWriteProxyProtocolPatchPurpurAndEmptyWriteFile(t *testing.T) {
	for _, typ := range []string{"PURPUR", ""} {
		dir := t.TempDir()
		if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: typ}, dir); err != nil {
			t.Fatalf("type %q: %v", typ, err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".mchost-patches", "proxy-protocol.json")); err != nil {
			t.Fatalf("type %q: patch file not written: %v", typ, err)
		}
	}
}

func TestWriteProxyProtocolPatchModpackSkips(t *testing.T) {
	dir := t.TempDir()
	if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "PAPER", ModpackPlatform: "MODRINTH"}, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mchost-patches")); !os.IsNotExist(err) {
		t.Fatal("modpack must not get a patch dir")
	}
}

func TestWriteProxyProtocolPatchFabricSkips(t *testing.T) {
	dir := t.TempDir()
	if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "FABRIC"}, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mchost-patches")); !os.IsNotExist(err) {
		t.Fatal("Fabric must not get a patch dir")
	}
}

func TestWriteProxyProtocolPatchDisabledSkips(t *testing.T) {
	dir := t.TempDir()
	if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: false}, store.Server{Type: "PAPER"}, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mchost-patches")); !os.IsNotExist(err) {
		t.Fatal("disabled must not write a patch dir")
	}
}

func TestSpecCPUsNilTierUsesFallback(t *testing.T) {
	p := New(nil, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", CpusPerServer: 1.0, DataRoot: t.TempDir(),
	}, nil)
	spec, err := p.Spec(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 2048, Addr: "127.0.0.1:25601"}, 25601, false)
	if err != nil {
		t.Fatal(err)
	}
	if spec.CPUs != 1.0 {
		t.Errorf("nil tiers: CPUs=%v want fallback 1.0", spec.CPUs)
	}
}

// TestSpecAddsHeapAgentWhenFilesPresent: with heap metrics enabled and both the
// agent jar and its yaml config present on disk (same directory), Spec must
// publish the derived host port, mount that directory read-only at
// HeapMountPath, and set JVM_OPTS to the container-side -javaagent argument.
func TestSpecAddsHeapAgentWhenFilesPresent(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "jmx.jar")
	yml := filepath.Join(dir, "heap-exporter.yaml")
	for _, f := range []string{jar, yml} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := New(nil, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, DataRoot: t.TempDir(),
		HeapMetrics: HeapMetricsConfig{Enabled: true, AgentJar: jar, ConfigFile: yml, PortOffset: 1200},
	}, nil)
	spec, err := p.Spec(context.Background(), store.Server{ID: "s1", RamMB: 4096, Type: "PAPER"}, 25601, false)
	if err != nil {
		t.Fatal(err)
	}
	if spec.HeapHostPort != 26801 {
		t.Fatalf("HeapHostPort = %d, want 26801", spec.HeapHostPort)
	}
	if len(spec.ROMounts) != 1 || spec.ROMounts[0].ContainerPath != HeapMountPath {
		t.Fatalf("ROMounts = %+v, want one mount at %s", spec.ROMounts, HeapMountPath)
	}
	if spec.ROMounts[0].HostPath != dir {
		t.Fatalf("ROMounts[0].HostPath = %q, want %q", spec.ROMounts[0].HostPath, dir)
	}
	want := "-javaagent:" + HeapMountPath + "/jmx.jar=9404:" + HeapMountPath + "/heap-exporter.yaml"
	if spec.Env["JVM_OPTS"] != want {
		t.Fatalf("JVM_OPTS = %q, want %q", spec.Env["JVM_OPTS"], want)
	}
}

// TestSpecSkipsHeapAgentWhenJarMissing: the vendor's own jmx_exporter docs say a
// missing/unreadable jar fails JVM STARTUP — a half-rolled-out node (files not
// yet placed) must degrade to "no heap tile", never to "server won't boot".
func TestSpecSkipsHeapAgentWhenJarMissing(t *testing.T) {
	dir := t.TempDir()
	yml := filepath.Join(dir, "heap-exporter.yaml")
	if err := os.WriteFile(yml, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := New(nil, NewPortAllocator(25600, 25699), Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, DataRoot: t.TempDir(),
		HeapMetrics: HeapMetricsConfig{Enabled: true, AgentJar: filepath.Join(dir, "absent.jar"), ConfigFile: yml, PortOffset: 1200},
	}, nil)
	spec, err := p.Spec(context.Background(), store.Server{ID: "s1", RamMB: 4096, Type: "PAPER"}, 25601, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := spec.Env["JVM_OPTS"]; ok {
		t.Fatalf("JVM_OPTS set with a missing jar — the JVM would refuse to start")
	}
	if spec.HeapHostPort != 0 || len(spec.ROMounts) != 0 {
		t.Fatalf("port/mount published without an agent: %d %+v", spec.HeapHostPort, spec.ROMounts)
	}
}

// TestSpecProfiledServerSkipsHeapAgentEvenWhenFilesPresent: a profiled type
// (VELOCITY, …) gets BuildEnv's proxyEnv short-circuit (env.go), which never
// consumes a heap agent — no -javaagent flag is ever emitted for it. Wiring
// HeapHostPort/ROMounts anyway would be the exact "mount+port present, flag
// absent" partially-applied shape the on-disk preflight exists to prevent:
// nothing would ever listen on the exporter port. A profiled server must get
// neither the mount/port nor JVM_OPTS, even with heapMetrics enabled and both
// files present on disk.
func TestSpecProfiledServerSkipsHeapAgentEvenWhenFilesPresent(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "jmx.jar")
	yml := filepath.Join(dir, "heap-exporter.yaml")
	for _, f := range []string{jar, yml} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{
		Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc",
		CpusPerServer: 1, DataRoot: t.TempDir(),
		HeapMetrics: HeapMetricsConfig{Enabled: true, AgentJar: jar, ConfigFile: yml, PortOffset: 1200},
		Profiles: func(serverType string) (ImageProfile, bool) {
			if serverType != "VELOCITY" {
				return ImageProfile{}, false
			}
			return ImageProfile{Image: "itzg/mc-proxy", GamePort: 25577, DataMount: "/server", NoRcon: true}, true
		},
	}
	p := New(nil, NewPortAllocator(25600, 25699), cfg, nil)
	spec, err := p.Spec(context.Background(), store.Server{ID: "px", Type: "VELOCITY", RamMB: 2048}, 25601, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := spec.Env["JVM_OPTS"]; ok {
		t.Fatalf("profiled server got JVM_OPTS=%q — proxyEnv never consumes a heap agent", spec.Env["JVM_OPTS"])
	}
	if spec.HeapHostPort != 0 || len(spec.ROMounts) != 0 {
		t.Fatalf("profiled server got heap port/mount with no corresponding agent: port=%d mounts=%+v", spec.HeapHostPort, spec.ROMounts)
	}
}

func TestSpecPicksJavaImageByVersion(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "itzg/minecraft-server:java21", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, DataRoot: t.TempDir()}, nil)

	// Legacy Forge MC (1.12.2) must run on the Java 8 image.
	if _, err := p.Provision(context.Background(), store.Server{ID: "old", Container: "mc_old", RamMB: 4096, Type: "FORGE", Version: "1.12.2"}, nil); err != nil {
		t.Fatal(err)
	}
	if spec, _ := eng.Created("mc_old"); spec.Image != "itzg/minecraft-server:java8" {
		t.Fatalf("legacy image = %q, want itzg/minecraft-server:java8", spec.Image)
	}

	// Modern MC uses the configured image unchanged.
	if _, err := p.Provision(context.Background(), store.Server{ID: "new", Container: "mc_new", RamMB: 4096, Version: "1.20.6"}, nil); err != nil {
		t.Fatal(err)
	}
	if spec, _ := eng.Created("mc_new"); spec.Image != "itzg/minecraft-server:java21" {
		t.Fatalf("modern image = %q, want itzg/minecraft-server:java21", spec.Image)
	}
}

func TestResetWorldDeletesWorldDirsOnly(t *testing.T) {
	root := t.TempDir()
	p := New(lifecycle.NewFakeEngine(), NewPortAllocator(25600, 25699),
		Config{Image: "itzg/minecraft-server", DefaultVersion: "1.20.6", RconPassword: "rc", CpusPerServer: 1, DataRoot: root}, nil)
	dir := filepath.Join(root, "s1")
	for _, d := range []string{"world", "world_nether", "world_the_end", "mods"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.ResetWorld(context.Background(), store.Server{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"world", "world_nether", "world_the_end"} {
		if _, err := os.Stat(filepath.Join(dir, d)); !os.IsNotExist(err) {
			t.Errorf("%s should be deleted", d)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "mods")); err != nil {
		t.Errorf("mods must survive: %v", err)
	}
	if err := p.ResetWorld(context.Background(), store.Server{ID: "s1"}); err != nil {
		t.Fatalf("second reset should be a no-op: %v", err)
	}
}

func TestInstalledForSkippedInsideUpdateWindow(t *testing.T) {
	now := time.Date(2026, 7, 16, 20, 0, 0, 0, time.UTC)
	p := &Provisioner{cfg: Config{DataRoot: t.TempDir(), DefaultVersion: "1.21.11"}, now: func() time.Time { return now }}

	// Write the manifest + jar BEFORE the fresh-marker assertion below. If this
	// is skipped, the fresh case would return nil simply because ReadInstalled
	// finds nothing on disk — proving nothing about the time-box itself. With
	// the jar present, a nil result can only come from installedFor's own
	// window check short-circuiting before it ever reaches ReadInstalled.
	dir := filepath.Join(p.cfg.DataRoot, "s1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeInstall(t, dir, realPaperManifest, "paper-1.21.11-132.jar")

	fresh := now.Add(-30 * time.Second)
	srv := store.Server{ID: "s1", Type: "PAPER", Version: "1.21.11", BuildUpdateRequestedAt: &fresh}
	if got := p.installedFor(srv, "1.21.11"); got != nil {
		t.Fatal("a fresh owner request must open the networked install path")
	}

	// Expired marker: back to the safe path, WITHOUT anyone clearing the field.
	// This is the whole point of a time-box — a failed install boot must not
	// leave later player wakes depending on a vendor API. The jar written above
	// is still on disk; only the marker changes.
	stale := now.Add(-10 * time.Minute)
	srv.BuildUpdateRequestedAt = &stale
	if got := p.installedFor(srv, "1.21.11"); got == nil {
		t.Fatal("an expired marker must fall back to the on-disk jar")
	}
}

// TestInstalledForRefusesFutureMarker is Fix 5 (final whole-branch review): the
// marker is written by Postgres now() and compared against the AGENT's own Go
// clock (p.now()). p.now().Sub(*at) < buildUpdateWindow is a plain duration
// check — if the agent's clock is BEHIND the DB's (at is in the agent's
// future), Sub returns a NEGATIVE duration, which is always < 2 minutes, so the
// marker reads as fresh for the full skew PLUS the 2-minute window instead of
// being refused. An agent AHEAD of the DB only shortens the window (benign);
// only "behind" fails open. The fix additionally requires the marker not be in
// the agent's own future.
func TestInstalledForRefusesFutureMarker(t *testing.T) {
	now := time.Date(2026, 7, 16, 20, 0, 0, 0, time.UTC)
	p := &Provisioner{cfg: Config{DataRoot: t.TempDir(), DefaultVersion: "1.21.11"}, now: func() time.Time { return now }}

	dir := filepath.Join(p.cfg.DataRoot, "s1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeInstall(t, dir, realPaperManifest, "paper-1.21.11-132.jar")

	// The DB wrote the marker 10 minutes "ahead" of this agent's clock — e.g. the
	// agent's clock is 10 minutes behind Postgres's. Without the future guard,
	// now().Sub(future) = -10m, and -10m < 2m is true, so the window would read
	// as open for 10m (skew) + 2m (window) = 12 minutes instead of never.
	future := now.Add(10 * time.Minute)
	srv := store.Server{ID: "s1", Type: "PAPER", Version: "1.21.11", BuildUpdateRequestedAt: &future}
	if got := p.installedFor(srv, "1.21.11"); got == nil {
		t.Fatal("a marker in the agent's own future must be refused (clock-skew fail-open), not treated as fresh")
	}
}

// --- Task 5: InstalledJar (string-only surface for cluster.LocalProvisioner) ---

func TestInstalledJarReportsBuildAndJarFromManifest(t *testing.T) {
	p := &Provisioner{cfg: Config{DataRoot: t.TempDir(), DefaultVersion: "1.21.11"}}
	dir := filepath.Join(p.cfg.DataRoot, "s1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeInstall(t, dir, realPaperManifest, "paper-1.21.11-132.jar")

	build, jar := p.InstalledJar(store.Server{ID: "s1", Type: "PAPER", Version: "1.21.11"})
	if build != "132" {
		t.Fatalf("build = %q, want 132", build)
	}
	if jar != "/data/paper-1.21.11-132.jar" {
		t.Fatalf("jar = %q, want /data/paper-1.21.11-132.jar", jar)
	}
}

// TestInstalledJarEmptyWhenNothingProvablyInstalled is the honesty case: no
// manifest on disk (never baked) must report ("", ""), never a guess.
func TestInstalledJarEmptyWhenNothingProvablyInstalled(t *testing.T) {
	p := &Provisioner{cfg: Config{DataRoot: t.TempDir(), DefaultVersion: "1.21.11"}}
	build, jar := p.InstalledJar(store.Server{ID: "s1", Type: "PAPER", Version: "1.21.11"})
	if build != "" || jar != "" {
		t.Fatalf("want (\"\",\"\"), got build=%q jar=%q", build, jar)
	}
}

// TestInstalledJarIgnoresUpdateWindow verifies InstalledJar reports what is on
// disk RIGHT NOW regardless of BuildUpdateRequestedAt. Unlike installedFor
// (the boot-time decision, which returns nil inside the window so the next
// boot takes the networked path), the panel must show the truth about the
// currently-running jar even while an owner-initiated update window is open —
// the window decides the NEXT boot, not what is on disk today.
func TestInstalledJarIgnoresUpdateWindow(t *testing.T) {
	now := time.Date(2026, 7, 16, 20, 0, 0, 0, time.UTC)
	p := &Provisioner{cfg: Config{DataRoot: t.TempDir(), DefaultVersion: "1.21.11"}, now: func() time.Time { return now }}
	dir := filepath.Join(p.cfg.DataRoot, "s1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeInstall(t, dir, realPaperManifest, "paper-1.21.11-132.jar")

	fresh := now.Add(-30 * time.Second)
	srv := store.Server{ID: "s1", Type: "PAPER", Version: "1.21.11", BuildUpdateRequestedAt: &fresh}
	build, _ := p.InstalledJar(srv)
	if build != "132" {
		t.Fatalf("InstalledJar must ignore the update window, got build=%q", build)
	}
}

// Paper's proxies.proxy-protocol key lives in config/paper-global.yml — a file
// that only exists on Paper 1.19+. On older builds itzg logs
// "/data/config/paper-global.yml is not an existing file" and the patch is a
// silent no-op, so the backend never speaks proxy-protocol while the probe and
// the edge still prefix every connection with a PROXY v2 header. That is how
// tealsmp (PAPER 1.8.8, flat plan) failed every readiness probe for ~3h on
// 2026-08-26: it booted in 1.0s and answered a plain status ping in full, but
// dropped every PROXY-prefixed connection, so the controller RCON-stopped it
// after each 4m gate.
func TestWriteProxyProtocolPatchSkipsPrePaperGlobalVersions(t *testing.T) {
	for _, v := range []string{"1.8.8", "1.12.2", "1.16.5", "1.18.2"} {
		dir := t.TempDir()
		if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "PAPER", Version: v}, dir); err != nil {
			t.Fatalf("version %s: %v", v, err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".mchost-patches", "proxy-protocol.json")); !os.IsNotExist(err) {
			t.Fatalf("version %s: patch must NOT be written (no config/paper-global.yml before 1.19), stat err = %v", v, err)
		}
	}
	for _, v := range []string{"1.19", "1.19.4", "1.20.6", "1.21.11", "26.2", "LATEST", ""} {
		dir := t.TempDir()
		if err := writeProxyProtocolPatch(Config{ProxyProtocolToBackend: true}, store.Server{Type: "PAPER", Version: v}, dir); err != nil {
			t.Fatalf("version %q: %v", v, err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".mchost-patches", "proxy-protocol.json")); err != nil {
			t.Fatalf("version %q: patch must be written on 1.19+: %v", v, err)
		}
	}
}

// The version that decides the gate is the one itzg will actually boot, i.e.
// serverVersion(srv, cfg) — an empty srv.Version falls back to the node's
// defaultVersion. Keying off the raw field instead would let a node configured
// with an old default write a no-op patch while the probe still sends a header.
func TestWriteProxyProtocolPatchResolvesNodeDefaultVersion(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{ProxyProtocolToBackend: true, DefaultVersion: "1.8.8"}
	if err := writeProxyProtocolPatch(cfg, store.Server{Type: "PAPER"}, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mchost-patches", "proxy-protocol.json")); !os.IsNotExist(err) {
		t.Fatalf("empty srv.Version must resolve to defaultVersion 1.8.8 and skip the patch, stat err = %v", err)
	}
}

// ── Model-B live CPU reconcile (task 4, spec 2026-09-09 §3.1.2/§3.3) ─────────

// mustCreate stands a container up in the fake engine with the CPU cap/shares
// it was created with — the "yesterday's caps" precondition every live-reconcile
// test needs. Create records those values in the fake's live CPU state, which
// is what CPUResources reads back.
func mustCreate(t *testing.T, eng lifecycle.Engine, name string, cpus float64, shares int64) {
	t.Helper()
	if err := eng.Create(context.Background(), lifecycle.ContainerSpec{Name: name, Image: "img", CPUs: cpus, CPUShares: shares}); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
}

// noSpecMods fails the test if the reconcile path ever builds a full Spec.
// ListServerMods is a DB read; on a 30-second ticker over every running server
// that is exactly the cost cpuFor exists to avoid (fix round 1, finding #4),
// and Spec also stats the heap agent, reads the installed-mods marker off disk
// and runs logDroppedMods, a boot-scoped instrument.
type noSpecMods struct{ t *testing.T }

func (m noSpecMods) ListServerMods(context.Context, string) ([]store.ServerMod, error) {
	m.t.Fatal("the reconcile must not build a Spec: ListServerMods is a DB read on a 30s ticker")
	return nil, nil
}

// The Burst COLUMN alone (BurstFactor stays 0) must arm the live path: a table
// edit reaches an already-RUNNING server through docker update, never a
// recreate, and the second pass is a no-op. The mods lister fails the test if
// the path builds a Spec.
func TestReconcileCPUUpdatesInPlaceOnDrift(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{Image: "img", DataRoot: t.TempDir(), BackupRoot: t.TempDir(), RconPassword: "x", RconPortOffset: 100,
		CpusPerServer: 1.0, CPUTiers: lifecycle.CPUTiers{{RamMB: 8192, CPUs: 1.0, Burst: 2.0}}.Sorted(), BurstCapCores: 6.5}
	p := New(eng, NewPortAllocator(25565, 25600), cfg, noSpecMods{t})
	// Addr is set as a real running server has one, and deliberately so: it is
	// what lets noSpecMods catch a reconcile that goes back to building a Spec
	// instead of failing earlier on a missing addr.
	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 8192, Type: "PAPER", Addr: "0.0.0.0:25565"}
	// Container exists with yesterday's caps: 1.0 core, default shares.
	mustCreate(t, eng, "mc_s1", 1.0, 0)
	changed, err := p.ReconcileCPU(context.Background(), srv)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if cpus, shares, _ := eng.CPUResources(context.Background(), "mc_s1"); cpus != 2.0 || shares != 1024 {
		t.Fatalf("live caps = %v/%d, want 2.0/1024", cpus, shares)
	}
	if eng.UpdateResourcesCalls("mc_s1") != 1 {
		t.Fatalf("update calls = %d, want 1", eng.UpdateResourcesCalls("mc_s1"))
	}
	if eng.Creates("mc_s1") != 1 {
		t.Fatalf("container was recreated (create calls %d)", eng.Creates("mc_s1"))
	}
	// Idempotent: second pass touches nothing.
	if changed, _ := p.ReconcileCPU(context.Background(), srv); changed {
		t.Fatal("second pass must be a no-op")
	}
}

// Rolling a server back to "no burst" means desired shares 0 — which docker
// reads as "leave the weight alone" in a partial update. Unless the reconcile
// sends the default weight explicitly, the inspect keeps reading the old 2048
// back, every tick re-issues the same dead update and the shares half of the
// rollback never lands. Arrange the exact case: an ARMED node (Burst column)
// whose server is a burst-opted-out type, so desired is (baseline, 0), over a
// container still carrying yesterday burst caps.
func TestReconcileCPUResetsSharesToDockerDefault(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{Image: "img", DataRoot: t.TempDir(), BackupRoot: t.TempDir(), RconPassword: "x", RconPortOffset: 100,
		CpusPerServer: 1.0, CPUTiers: lifecycle.CPUTiers{{RamMB: 8192, CPUs: 1.0, Burst: 2.0}}.Sorted(), BurstCapCores: 6.5}
	p := New(eng, NewPortAllocator(25565, 25600), cfg, nil)
	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 8192, Type: "PUMPKIN"}
	if cpus, shares := p.cpuFor(srv); cpus != 1.0 || shares != 0 {
		t.Fatalf("precondition: desired = %v/%d, want 1.0/0", cpus, shares)
	}
	mustCreate(t, eng, "mc_s1", 2.0, 2048) // live: yesterday burst caps
	changed, err := p.ReconcileCPU(context.Background(), srv)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	// 1024, not 0: the daemon would have ignored a literal 0.
	if cpus, shares, _ := eng.CPUResources(context.Background(), "mc_s1"); cpus != 1.0 || shares != 1024 {
		t.Fatalf("live caps = %v/%d, want 1.0/1024 (docker default weight sent explicitly)", cpus, shares)
	}
	// The loop this guards against: without the normalised compare the second
	// pass sees 1024 != 0 and updates again, forever.
	if changed, err := p.ReconcileCPU(context.Background(), srv); changed || err != nil {
		t.Fatalf("second pass must be a no-op, got changed=%v err=%v", changed, err)
	}
	if got := eng.UpdateResourcesCalls("mc_s1"); got != 1 {
		t.Fatalf("update calls = %d, want 1 (a repeat every tick is the bug)", got)
	}
}

// An unarmed node whose containers already run at the desired caps must write
// nothing: the compare runs, finds no drift, and no docker update is issued.
// This is what keeps an always-on reconcile free on a node that never had
// burst — note the container was created with shares 0 and the desired plan is
// also 0, which only compares equal because both sides are normalised.
func TestReconcileCPUUnarmedNodeAtDesiredWritesNothing(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{Image: "img", DataRoot: t.TempDir(), BackupRoot: t.TempDir(), RconPassword: "x", RconPortOffset: 100,
		CpusPerServer: 1.0, CPUTiers: lifecycle.CPUTiers{{RamMB: 8192, CPUs: 1.0}}.Sorted()}
	p := New(eng, NewPortAllocator(25565, 25600), cfg, nil)
	mustCreate(t, eng, "mc_s1", 1.0, 0) // pre-W3 container, at its baseline
	changed, err := p.ReconcileCPU(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 8192, Type: "PAPER"})
	if err != nil || changed || eng.UpdateResourcesCalls("mc_s1") != 0 {
		t.Fatalf("no drift must mean no write: changed=%v err=%v calls=%d", changed, err, eng.UpdateResourcesCalls("mc_s1"))
	}
}

// The disarm rollback: the operator removed the Burst column (and never set a
// factor), so this node is unarmed — but its containers are still running on
// yesterday burst caps. One pass must pull them back to the tier baseline at
// the default weight, WITHOUT a restart and without model B being armed. An
// armed-only reconcile would leave the whole node bursting until every server
// happened to wake.
func TestReconcileCPUUnarmedNodeRollsBackStaleBurst(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{Image: "img", DataRoot: t.TempDir(), BackupRoot: t.TempDir(), RconPassword: "x", RconPortOffset: 100,
		CpusPerServer: 1.0, CPUTiers: lifecycle.CPUTiers{{RamMB: 8192, CPUs: 1.0}}.Sorted()}
	p := New(eng, NewPortAllocator(25565, 25600), cfg, nil)
	mustCreate(t, eng, "mc_s1", 2.0, 2048) // still on the reverted table caps
	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 8192, Type: "PAPER"}
	changed, err := p.ReconcileCPU(context.Background(), srv)
	if err != nil || !changed {
		t.Fatalf("a disarmed node must roll its containers back: changed=%v err=%v", changed, err)
	}
	if cpus, shares, _ := eng.CPUResources(context.Background(), "mc_s1"); cpus != 1.0 || shares != 1024 {
		t.Fatalf("live caps = %v/%d, want 1.0/1024", cpus, shares)
	}
	if changed, _ := p.ReconcileCPU(context.Background(), srv); changed {
		t.Fatal("second pass must be a no-op")
	}
	if got := eng.UpdateResourcesCalls("mc_s1"); got != 1 {
		t.Fatalf("update calls = %d, want 1", got)
	}
}

// A missing container is a normal race with hibernate: it is logged and the
// pass CONTINUES. The failing server is deliberately FIRST, with healthy ones
// after it — put it last and the test passes even if one error aborts the whole
// pass, which is the bug it exists to catch.
func TestReconcileCPUAllCountsAndContinuesOnError(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{Image: "img", DataRoot: t.TempDir(), BackupRoot: t.TempDir(), RconPassword: "x", RconPortOffset: 100,
		CpusPerServer: 1.0, CPUTiers: lifecycle.CPUTiers{{RamMB: 8192, CPUs: 1.0, Burst: 2.0}}.Sorted(), BurstCapCores: 6.5}
	p := New(eng, NewPortAllocator(25565, 25600), cfg, nil)
	mustCreate(t, eng, "mc_a", 1.0, 0)
	mustCreate(t, eng, "mc_c", 1.0, 0)
	// mc_b does not exist → CPUResources errors → logged, skipped, and the two
	// servers AFTER it are still reconciled.
	n := p.ReconcileCPUAll(context.Background(), []store.Server{
		{ID: "b", Container: "mc_b", RamMB: 8192, Type: "PAPER"},
		{ID: "a", Container: "mc_a", RamMB: 8192, Type: "PAPER"},
		{ID: "c", Container: "mc_c", RamMB: 8192, Type: "PAPER"},
	})
	if n != 2 {
		t.Fatalf("changed = %d, want 2", n)
	}
	if eng.UpdateResourcesCalls("mc_a") != 1 || eng.UpdateResourcesCalls("mc_c") != 1 {
		t.Fatalf("both healthy servers must be updated: a=%d c=%d", eng.UpdateResourcesCalls("mc_a"), eng.UpdateResourcesCalls("mc_c"))
	}
}

// A no-burst core (PUMPKIN — see noBurstTypes) stays pinned to its tier
// BASELINE even when the tier row carries an explicit Burst column. The column
// arms model B for the node; the per-type opt-out still wins per server, and a
// pinned server keeps docker's default shares (0), never baseline×1024.
func TestSpecPumpkinIgnoresTierBurstColumn(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	cfg := Config{Image: "img", DefaultVersion: "1.20.6", DataRoot: t.TempDir(), BackupRoot: t.TempDir(), RconPassword: "x", RconPortOffset: 100,
		CpusPerServer: 1.0, CPUTiers: lifecycle.CPUTiers{{RamMB: 8192, CPUs: 1.0, Burst: 3.0}}.Sorted(), BurstCapCores: 6.5}
	p := New(eng, NewPortAllocator(25565, 25600), cfg, nil)
	spec, err := p.Spec(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 8192, Type: "PUMPKIN"}, 25565, false)
	if err != nil {
		t.Fatal(err)
	}
	if spec.CPUs != 1.0 {
		t.Fatalf("spec.CPUs = %v, want 1.0 (tier baseline, Burst column ignored for PUMPKIN)", spec.CPUs)
	}
	if spec.CPUShares != 0 {
		t.Fatalf("spec.CPUShares = %d, want 0 (a pinned type keeps docker's default weight)", spec.CPUShares)
	}
}
