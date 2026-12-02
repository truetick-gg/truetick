package provision

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// A manifest in the shape mc-image-helper's modrinth command writes: files[]
// relative to /data and not aligned with projects[] (ClickVillagers' jar comes
// first while WorldEdit, 1u6JkXh5, is listed first — see modpresence_test.go).
const twoProjectManifest = `{"@type":"me.itzg.helpers.modrinth.ModrinthManifest","timestamp":"2026-09-26T15:00:00Z","files":["plugins/ClickVillagers-paper-1.6.3.jar","plugins/worldedit-bukkit-7.3.17.jar"],"projects":["1u6JkXh5","5kZMR4tZ"]}`

var twoProjectJars = []string{"plugins/ClickVillagers-paper-1.6.3.jar", "plugins/worldedit-bukkit-7.3.17.jar"}

var paper12111 = modrinthContext{Type: "PAPER", Version: "1.21.11"}

func writeModrinthInstall(t *testing.T, dir, manifest string, jars ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if manifest != "" {
		if err := os.WriteFile(filepath.Join(dir, ".modrinth-manifest.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, j := range jars {
		if err := os.WriteFile(filepath.Join(dir, j), []byte("jar"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// writeContext records rc as recordModrinthContext would have when the
// manifest was the one hashing to before ("none" = no manifest yet).
func writeContext(t *testing.T, dir string, rc modrinthContext, before string, at time.Time) {
	t.Helper()
	rc.ManifestBefore = before
	rc.At = at
	b, err := json.Marshal(rc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, modrinthContextFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// installedIn writes a manifest + jars and a context record taken before that
// manifest existed: a run in rc succeeded.
func installedIn(t *testing.T, dir string, rc modrinthContext) {
	t.Helper()
	writeModrinthInstall(t, dir, twoProjectManifest, twoProjectJars...)
	writeContext(t, dir, rc, "none", time.Now().Add(-time.Hour))
}

func TestModrinthOnDiskWhenListJarsAndContextMatch(t *testing.T) {
	dir := t.TempDir()
	installedIn(t, dir, paper12111)
	// Order is irrelevant: the rows come out of the DB in their own order.
	if !ModrinthOnDisk(dir, "5kZMR4tZ,1u6JkXh5", paper12111) {
		t.Fatal("the exact list, every jar present, run succeeded in this context: must boot from disk")
	}
}

// Every one of these must refuse: skipping the modrinth run is only safe when
// that run would change nothing.
func TestModrinthOnDiskRefusesWhenUnproven(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		jars     []string
		want     string
	}{
		{"empty list", twoProjectManifest, twoProjectJars, ""},
		{"no manifest", "", twoProjectJars, "1u6JkXh5,5kZMR4tZ"},
		{"garbage manifest", "{not json", twoProjectJars, "1u6JkXh5,5kZMR4tZ"},
		{"project added", twoProjectManifest, twoProjectJars, "1u6JkXh5,5kZMR4tZ,P1OZGk5p"},
		{"project removed", twoProjectManifest, twoProjectJars, "1u6JkXh5"},
		{"pin changed", twoProjectManifest, twoProjectJars, "1u6JkXh5:7.3.16,5kZMR4tZ"},
		{"jar deleted", twoProjectManifest, twoProjectJars[:1], "1u6JkXh5,5kZMR4tZ"},
		{"projects without files", `{"files":[],"projects":["1u6JkXh5"]}`, nil, "1u6JkXh5"},
		{"file escapes data dir", `{"files":["../outside.jar"],"projects":["1u6JkXh5"]}`, nil, "1u6JkXh5"},
		{"absolute file", `{"files":["/etc/passwd"],"projects":["1u6JkXh5"]}`, nil, "1u6JkXh5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeModrinthInstall(t, dir, c.manifest, c.jars...)
			writeContext(t, dir, paper12111, "none", time.Now().Add(-time.Hour))
			if ModrinthOnDisk(dir, c.want, paper12111) {
				t.Fatal("must not skip the modrinth run")
			}
		})
	}
}

// The manifest records neither loader, game version nor world, so the jars on
// disk can be builds for a context the server has left (review C2). Each of
// these boots would otherwise load the old set: 1.21.1 mods on 1.21.4, Fabric
// jars under NeoForge, datapacks in a world that is no longer loaded.
func TestModrinthOnDiskRefusesOtherContext(t *testing.T) {
	for name, now := range map[string]modrinthContext{
		"version changed": {Type: "PAPER", Version: "1.21.4"},
		"type changed":    {Type: "FABRIC", Version: "1.21.11"},
		"now a modpack":   {Modpack: "MODRINTH:adrenaline:1.2"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			installedIn(t, dir, paper12111)
			if ModrinthOnDisk(dir, "1u6JkXh5,5kZMR4tZ", now) {
				t.Fatal("jars resolved for another context must not be booted")
			}
		})
	}
}

// The context changed and the run that followed failed (Modrinth down): the
// manifest on disk is still the old context's. Recording the new context must
// not by itself make that manifest count.
func TestModrinthOnDiskNeedsARunAfterTheContextChanged(t *testing.T) {
	dir := t.TempDir()
	writeModrinthInstall(t, dir, twoProjectManifest, twoProjectJars...)
	if err := recordModrinthContext(dir, paper12111, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if ModrinthOnDisk(dir, "1u6JkXh5,5kZMR4tZ", paper12111) {
		t.Fatal("manifest older than the context record: no run succeeded in this context yet")
	}
	// A server that never had a record — every server right after rollout —
	// gets one networked boot before it is trusted.
	dir2 := t.TempDir()
	writeModrinthInstall(t, dir2, twoProjectManifest, twoProjectJars...)
	if ModrinthOnDisk(dir2, "1u6JkXh5,5kZMR4tZ", paper12111) {
		t.Fatal("no context record: must not skip")
	}
}

// recordModrinthContext keeps At at the moment the context CHANGED; bumping it
// on every Spec would push it past the manifest of the run that just succeeded.
func TestRecordModrinthContextKeepsAtForSameContext(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Date(2026, 9, 26, 15, 0, 0, 0, time.UTC)
	if err := recordModrinthContext(dir, paper12111, t0); err != nil {
		t.Fatal(err)
	}
	if err := recordModrinthContext(dir, paper12111, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var got modrinthContext
	raw, _ := os.ReadFile(filepath.Join(dir, modrinthContextFile))
	if err := json.Unmarshal(raw, &got); err != nil || !got.At.Equal(t0) {
		t.Fatalf("same context re-recorded: At = %v (err %v), want %v", got.At, err, t0)
	}
	changed := paper12111
	changed.Version = "1.21.4"
	if err := recordModrinthContext(dir, changed, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, modrinthContextFile))
	if err := json.Unmarshal(raw, &got); err != nil || !got.At.Equal(t0.Add(2*time.Hour)) || got.Version != "1.21.4" {
		t.Fatalf("changed context: got %+v (err %v)", got, err)
	}
}

func TestModrinthOnDiskMissingDataDir(t *testing.T) {
	if ModrinthOnDisk(filepath.Join(t.TempDir(), "never-started"), "1u6JkXh5", paper12111) {
		t.Fatal("a server that never started has nothing on disk")
	}
}

func specProv(t *testing.T, mods *fixedMods, now time.Time) *Provisioner {
	t.Helper()
	p := New(lifecycle.NewFakeEngine(), NewPortAllocator(25600, 25699),
		Config{Image: "img", DefaultVersion: "1.21.11", RconPassword: "rc", CpusPerServer: 1, DataRoot: t.TempDir()}, mods)
	p.now = func() time.Time { return now }
	return p
}

// TestSpecSkipsModrinthRunOutsideUpdateWindow drives the real Spec: a wake
// (no marker) boots without MODRINTH_PROJECTS, so itzg never calls Modrinth;
// the owner's update window puts it back so unpinned projects can update.
func TestSpecSkipsModrinthRunOutsideUpdateWindow(t *testing.T) {
	now := time.Now()
	mods := &fixedMods{mods: []store.ServerMod{
		{Source: "modrinth", ProjectID: "1u6JkXh5"},
		{Source: "modrinth", ProjectID: "5kZMR4tZ"},
	}}
	p := specProv(t, mods, now)
	installedIn(t, filepath.Join(p.cfg.DataRoot, "s1"), paper12111)
	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 4096, Type: "PAPER", Version: "1.21.11"}

	spec, err := p.Spec(context.Background(), srv, 25601, false)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := spec.Env["MODRINTH_PROJECTS"]; ok {
		t.Fatalf("a wake with the list on disk must not run the modrinth install, env has MODRINTH_PROJECTS=%q", v)
	}

	fresh := now.Add(-30 * time.Second)
	srv.BuildUpdateRequestedAt = &fresh
	spec, err = p.Spec(context.Background(), srv, 25601, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.Env["MODRINTH_PROJECTS"]; got != "1u6JkXh5,5kZMR4tZ" {
		t.Fatalf("inside the owner's update window MODRINTH_PROJECTS = %q, want the full list", got)
	}

	// A project added while the server slept: the list no longer matches the
	// disk, so even a wake has to install it.
	srv.BuildUpdateRequestedAt = nil
	mods.mods = append(mods.mods, store.ServerMod{Source: "modrinth", ProjectID: "P1OZGk5p"})
	spec, err = p.Spec(context.Background(), srv, 25601, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.Env["MODRINTH_PROJECTS"]; got != "1u6JkXh5,5kZMR4tZ,P1OZGk5p" {
		t.Fatalf("a changed list must run the install, MODRINTH_PROJECTS = %q", got)
	}
}

// A version bump through the real Spec: the first boot after it must resolve
// again, and must leave a record that keeps refusing the skip until a run in
// the new version has written a manifest.
func TestSpecRunsModrinthAfterVersionChange(t *testing.T) {
	mods := &fixedMods{mods: []store.ServerMod{{Source: "modrinth", ProjectID: "1u6JkXh5"}, {Source: "modrinth", ProjectID: "5kZMR4tZ"}}}
	p := specProv(t, mods, time.Time{})
	dir := filepath.Join(p.cfg.DataRoot, "s1")
	installedIn(t, dir, paper12111)
	// The Spec after the owner's version change runs after the manifest was
	// written, as it does for real.
	now := time.Now().Add(time.Second)
	p.now = func() time.Time { return now }
	srv := store.Server{ID: "s1", Container: "mc_s1", RamMB: 4096, Type: "PAPER", Version: "1.21.4"}

	for i := 0; i < 2; i++ { // the second pass: the failed run left the manifest as it was
		spec, err := p.Spec(context.Background(), srv, 25601, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := spec.Env["MODRINTH_PROJECTS"]; !ok {
			t.Fatalf("pass %d: version changed, the 1.21.11 builds on disk must not boot on 1.21.4", i)
		}
	}
}

// The installed-jar lever rewrites TYPE to CUSTOM for Purpur; the context must
// follow the server's real type, or every Purpur boot would read as a change.
func TestModrinthContextOfIgnoresCustomRewrite(t *testing.T) {
	srv := store.Server{Type: "PURPUR"}
	a := modrinthContextOf(srv, map[string]string{"TYPE": "PURPUR"}, "1.21.11")
	b := modrinthContextOf(srv, map[string]string{"TYPE": "CUSTOM", "MODRINTH_LOADER": "purpur"}, "1.21.11")
	if !a.same(b) || a.Type != "PURPUR" || a.Level != "" {
		t.Fatalf("contexts differ across the CUSTOM rewrite: %+v vs %+v", a, b)
	}
}

// Presence of MODRINTH_PROJECTS is the signal, empty value included (review
// C1): a container booted without it must be recreated when the owner removes
// the last row, or the removed jars stay loaded.
func TestEnvDriftOnModrinthProjectsPresence(t *testing.T) {
	with := map[string]string{"TYPE": "PAPER", "MODRINTH_PROJECTS": "1u6JkXh5"}
	empty := map[string]string{"TYPE": "PAPER", "MODRINTH_PROJECTS": ""}
	without := map[string]string{"TYPE": "PAPER"}
	if !envDrift(without, with) {
		t.Fatal("desired without the variable, live container with it: must recreate")
	}
	if !envDrift(with, without) {
		t.Fatal("desired with the variable, live container without it: must recreate")
	}
	if !envDrift(empty, without) {
		t.Fatal("desired present-and-empty, live container without it: must recreate so itzg removes the jars")
	}
	if envDrift(empty, empty) {
		t.Fatal("present-and-empty on both sides is no drift")
	}
}

// The window reinstalls only a jar whose vendor the API probed first: VANILLA,
// and Paper on the configured default version, keep booting from disk inside
// it (review I1) — the window for them exists only for their Modrinth rows.
func TestInstalledForIgnoresWindowForUnprobedJar(t *testing.T) {
	now := time.Date(2026, 9, 26, 16, 0, 0, 0, time.UTC)
	p := &Provisioner{cfg: Config{DataRoot: t.TempDir(), DefaultVersion: "1.21.11"}, now: func() time.Time { return now }}
	dir := filepath.Join(p.cfg.DataRoot, "s1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeInstall(t, dir, realPaperManifest, "paper-1.21.11-132.jar")
	fresh := now.Add(-30 * time.Second)
	srv := store.Server{ID: "s1", Type: "PAPER", Version: "", BuildUpdateRequestedAt: &fresh}
	if got := p.installedFor(srv, "1.21.11"); got == nil {
		t.Fatal("Paper on the default version: the API never probed its vendor, the jar must boot from disk")
	}
	if err := os.WriteFile(filepath.Join(dir, "minecraft_server.1.21.11.jar"), []byte("jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	vanilla := store.Server{ID: "s1", Type: "VANILLA", Version: "1.21.11", BuildUpdateRequestedAt: &fresh}
	if got := p.installedFor(vanilla, "1.21.11"); got == nil {
		t.Fatal("VANILLA inside the window: its vendor is never probed, the jar must boot from disk")
	}
}

// A restore or a node move re-extracts the data dir and re-dates every file
// (review N2). The state it carries — context changed to Y, the run in Y
// failed, the manifest still X's — must keep refusing the skip however new the
// files look.
func TestModrinthOnDiskIgnoresReDatedFiles(t *testing.T) {
	dir := t.TempDir()
	writeModrinthInstall(t, dir, twoProjectManifest, twoProjectJars...)
	y := modrinthContext{Type: "PAPER", Version: "1.21.4"}
	if err := recordModrinthContext(dir, y, time.Now()); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(24 * time.Hour)
	for _, f := range []string{".modrinth-manifest.json", modrinthContextFile} {
		if err := os.Chtimes(filepath.Join(dir, f), later, later); err != nil {
			t.Fatal(err)
		}
	}
	if ModrinthOnDisk(dir, "1u6JkXh5,5kZMR4tZ", y) {
		t.Fatal("re-dated manifest from the previous context: must not skip")
	}
	// The run in Y then succeeds: itzg rewrites the manifest (fresh timestamp).
	ran := `{"@type":"me.itzg.helpers.modrinth.ModrinthManifest","timestamp":"2026-09-27T09:00:00Z","files":["plugins/ClickVillagers-paper-1.6.3.jar","plugins/worldedit-bukkit-7.3.17.jar"],"projects":["1u6JkXh5","5kZMR4tZ"]}`
	writeModrinthInstall(t, dir, ran)
	if !ModrinthOnDisk(dir, "1u6JkXh5,5kZMR4tZ", y) {
		t.Fatal("a run in this context rewrote the manifest: must skip")
	}
}

// LATEST and snapshots re-resolve the jar on every boot, so the mods must
// follow every time (review N1).
func TestModrinthOnDiskNeverSkipsNonConcreteVersion(t *testing.T) {
	for _, v := range []string{"LATEST", "25w14a", ""} {
		t.Run(v, func(t *testing.T) {
			dir := t.TempDir()
			rc := modrinthContext{Type: "PAPER", Version: v}
			installedIn(t, dir, rc)
			if ModrinthOnDisk(dir, "1u6JkXh5,5kZMR4tZ", rc) {
				t.Fatalf("version %q: must not skip", v)
			}
		})
	}
}

// Through the real Spec: a LATEST server keeps running the modrinth install on
// every wake, even with a matching record and manifest on disk.
func TestSpecRunsModrinthForLatest(t *testing.T) {
	mods := &fixedMods{mods: []store.ServerMod{{Source: "modrinth", ProjectID: "1u6JkXh5"}, {Source: "modrinth", ProjectID: "5kZMR4tZ"}}}
	p := specProv(t, mods, time.Now())
	installedIn(t, filepath.Join(p.cfg.DataRoot, "s1"), modrinthContext{Type: "PAPER", Version: "LATEST"})
	spec, err := p.Spec(context.Background(), store.Server{ID: "s1", Container: "mc_s1", RamMB: 4096, Type: "PAPER", Version: "LATEST"}, 25601, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := spec.Env["MODRINTH_PROJECTS"]; !ok {
		t.Fatal("LATEST: the jar moves with every release, the mods must be resolved again")
	}
}

// The world is part of the context only for datapacks (review N3): a plugin
// server switching worlds must not lose its offline boot over it.
func TestModrinthContextLevelOnlyForDatapacks(t *testing.T) {
	paper := store.Server{Type: "PAPER"}
	if !modrinthContextOf(paper, map[string]string{"LEVEL": "a"}, "1.21.11").same(modrinthContextOf(paper, map[string]string{"LEVEL": "b"}, "1.21.11")) {
		t.Fatal("Paper plugins do not live in the world: a world switch must not change the context")
	}
	vanilla := store.Server{Type: "VANILLA"}
	a := modrinthContextOf(vanilla, map[string]string{"LEVEL": "survival2"}, "1.21.11")
	b := modrinthContextOf(vanilla, map[string]string{}, "1.21.11")
	if a.same(b) || a.Level != "survival2" || b.Level != "world" {
		t.Fatalf("datapacks install into the world: %+v vs %+v", a, b)
	}
}
