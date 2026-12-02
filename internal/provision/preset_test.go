package provision

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"

	"mchost/internal/lifecycle"
	"mchost/internal/serverprops"
	"mchost/internal/store"
)

// Each valid server type must get an explicit answer. The enumeration here is
// the oracle: the list of types must not be duplicated, so the bridge to
// validServerTypes lives as a separate test in internal/api (Task 2).
func TestJVMCoreClassifiesEveryValidType(t *testing.T) {
	for typ, want := range map[string]bool{
		"PAPER": true, "PURPUR": true, "VANILLA": true,
		"FORGE": true, "NEOFORGE": true, "FABRIC": true, "": true,
		"PUMPKIN": false, "VELOCITY": false,
	} {
		if got := jvmCore(typ); got != want {
			t.Errorf("jvmCore(%q) = %v, want %v", typ, got, want)
		}
	}
}

// The type arrives from the API request and is not normalized end-to-end.
func TestJVMCoreIsCaseInsensitive(t *testing.T) {
	if !jvmCore("fabric") {
		t.Error(`jvmCore("fabric") = false, want true`)
	}
	if jvmCore("pumpkin") {
		t.Error(`jvmCore("pumpkin") = true, want false`)
	}
}

func TestPresetForNewServerStampsJVMCoresOnly(t *testing.T) {
	for _, typ := range []string{"PAPER", "PURPUR", "VANILLA", "FORGE", "NEOFORGE", "FABRIC", ""} {
		if got := PresetForNewServer(typ); got != PresetV2 {
			t.Errorf("PresetForNewServer(%q) = %q, want %q", typ, got, PresetV2)
		}
	}
	for _, typ := range []string{"PUMPKIN", "VELOCITY"} {
		if got := PresetForNewServer(typ); got != "" {
			t.Errorf("PresetForNewServer(%q) = %q, want empty", typ, got)
		}
	}
}

func TestPresetPropsOnlyForV2(t *testing.T) {
	got := PresetProps(PresetV2)
	want := map[string]string{"sync-chunk-writes": "false", "simulation-distance": "6"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PresetProps(v2) = %v, want %v", got, want)
	}
	// view-distance режет то, что игрок видит глазами; решение основателя —
	// не трогать. Тест держит это решение, а не документирует его.
	if _, ok := got["view-distance"]; ok {
		t.Error("view-distance не должен входить в пресет")
	}
	for _, p := range []string{PresetV1, PresetV2JVM, ""} {
		if got := PresetProps(p); got != nil {
			t.Errorf("PresetProps(%q) = %v, want nil", p, got)
		}
	}
}

// Возвращается копия: вызывающий кладёт в неё запрошенные клиентом значения.
func TestPresetPropsReturnsCopy(t *testing.T) {
	a := PresetProps(PresetV2)
	a["simulation-distance"] = "32"
	if b := PresetProps(PresetV2); b["simulation-distance"] != "6" {
		t.Fatalf("таблица пресета мутировала: %q", b["simulation-distance"])
	}
}

// Опечатка в ключе или значении не должна доехать до прода незамеченной:
// именно эта таблица идёт в SetServerProperties, которая валидирует по реестру.
func TestPresetPropsPassRegistryValidation(t *testing.T) {
	if err := serverprops.Validate(PresetProps(PresetV2)); err != nil {
		t.Fatalf("дефолты пресета не проходят валидацию реестра: %v", err)
	}
}

// A backfilled server already exists: its configs belong to the admin, and
// Provision is called not only at creation but also on a node-to-node move
// (internal/cluster/router.go:208). Seeding there would resurrect a file the
// admin deleted.
func TestWritePresetSeedSkipsBackfillStamp(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Type: "PAPER", PerfPreset: PresetV2JVM}
	if err := writePresetSeed(srv, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "spigot.yml")); !os.IsNotExist(err) {
		t.Fatalf("v2-jvm must not seed files, stat spigot.yml err = %v", err)
	}
}

// v2 is the stamp for a brand-new server: the Paper family gets its files.
func TestWritePresetSeedWritesForV2Paper(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Type: "PAPER", PerfPreset: PresetV2}
	if err := writePresetSeed(srv, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "spigot.yml")); err != nil {
		t.Fatalf("v2 Paper must be seeded: %v", err)
	}
}

// A non-Paper core with the v2 stamp does not get the Paper YAML: those files
// are not read there.
func TestWritePresetSeedSkipsNonPaperV2(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Type: "FABRIC", PerfPreset: PresetV2}
	if err := writePresetSeed(srv, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "spigot.yml")); !os.IsNotExist(err) {
		t.Fatalf("FABRIC must not get Paper YAML, stat err = %v", err)
	}
}

// Every seed file must be valid YAML and carry the spec's tuned values —
// a malformed spigot.yml would crash the first boot.
func TestWritePresetSeedWritesTunedFiles(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Type: "PAPER", PerfPreset: PresetV1}
	if err := writePresetSeed(srv, dir); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"spigot.yml", "bukkit.yml", filepath.Join("config", "paper-world-defaults.yml")} {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		var v map[string]any
		if err := yaml.Unmarshal(b, &v); err != nil {
			t.Fatalf("%s: invalid yaml: %v", rel, err)
		}
	}
	// Spot-check the biggest lever (villagers EAR) survives YAML nesting.
	var sp struct {
		WorldSettings struct {
			Default struct {
				EAR map[string]any `yaml:"entity-activation-range"`
			} `yaml:"default"`
		} `yaml:"world-settings"`
	}
	b, _ := os.ReadFile(filepath.Join(dir, "spigot.yml"))
	if err := yaml.Unmarshal(b, &sp); err != nil {
		t.Fatal(err)
	}
	if sp.WorldSettings.Default.EAR["villagers"] != 16 {
		t.Fatalf("spigot.yml villagers EAR = %v, want 16", sp.WorldSettings.Default.EAR["villagers"])
	}
	if _, err := os.Stat(filepath.Join(dir, "purpur.yml")); !os.IsNotExist(err) {
		t.Fatal("purpur.yml must not be seeded for PAPER")
	}
}

func TestWritePresetSeedPurpurAddsDab(t *testing.T) {
	dir := t.TempDir()
	srv := store.Server{ID: "s1", Type: "PURPUR", PerfPreset: PresetV1}
	if err := writePresetSeed(srv, dir); err != nil {
		t.Fatal(err)
	}
	var p struct {
		WorldSettings struct {
			Default struct {
				Dab map[string]any `yaml:"dab"`
			} `yaml:"default"`
		} `yaml:"world-settings"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "purpur.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	if p.WorldSettings.Default.Dab["enabled"] != true {
		t.Fatalf("purpur.yml dab.enabled = %v, want true", p.WorldSettings.Default.Dab["enabled"])
	}
}

// Seed-once: an existing file belongs to the admin and is never touched,
// while still-missing files are seeded.
func TestWritePresetSeedRespectsExistingFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "spigot.yml"), []byte("mine: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := store.Server{ID: "s1", Type: "PAPER", PerfPreset: PresetV1}
	if err := writePresetSeed(srv, dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "spigot.yml"))
	if string(b) != "mine: true\n" {
		t.Fatalf("existing spigot.yml was overwritten: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "bukkit.yml")); err != nil {
		t.Fatal("missing bukkit.yml should still be seeded")
	}
}

func TestWritePresetSeedGates(t *testing.T) {
	for name, srv := range map[string]store.Server{
		"no preset":  {ID: "s1", Type: "PAPER", PerfPreset: ""},
		"modpack":    {ID: "s1", Type: "PAPER", PerfPreset: PresetV1, ModpackPlatform: "MODRINTH"},
		"wrong type": {ID: "s1", Type: "FABRIC", PerfPreset: PresetV1},
	} {
		dir := t.TempDir()
		if err := writePresetSeed(srv, dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(ents) != 0 {
			t.Fatalf("%s: seeded %d entries, want none", name, len(ents))
		}
	}
}

// Provision() must seed for preset servers and stay silent otherwise —
// the same shared path serves control mode and the EU agent.
func TestProvisionSeedsPresetFiles(t *testing.T) {
	dataRoot := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "i", DefaultVersion: "1.21", RconPassword: "rc", CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: t.TempDir()}, nil)
	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 2048, Type: "PAPER", PerfPreset: PresetV1}
	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1", "spigot.yml")); err != nil {
		t.Fatal("spigot.yml not seeded through Provision")
	}
}

func TestProvisionNoSeedWithoutPreset(t *testing.T) {
	dataRoot := t.TempDir()
	eng := lifecycle.NewFakeEngine()
	p := New(eng, NewPortAllocator(25600, 25699),
		Config{Image: "i", DefaultVersion: "1.21", RconPassword: "rc", CpusPerServer: 1, RconPortOffset: 1000, DataRoot: dataRoot, BackupRoot: t.TempDir()}, nil)
	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 2048, Type: "PAPER"}
	if _, err := p.Provision(context.Background(), srv, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1", "spigot.yml")); !os.IsNotExist(err) {
		t.Fatal("legacy (no-preset) server must not be seeded")
	}
}
