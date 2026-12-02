package provision

import (
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/store"
)

// jackworld's real manifest, copied verbatim from prod (eu-1, 2026-07-16).
const realPaperManifest = `{"@type":"me.itzg.helpers.paper.PaperManifest","timestamp":"2026-07-16T19:02:05.017377619Z","files":["paper-1.21.11-132.jar"],"minecraftVersion":"1.21.11","project":"paper","build":132,"customDownloadUrl":null}`

func writeInstall(t *testing.T, dir, manifest, jar string) {
	t.Helper()
	if manifest != "" {
		if err := os.WriteFile(filepath.Join(dir, ".papermc-manifest.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if jar != "" {
		if err := os.WriteFile(filepath.Join(dir, jar), []byte("jar"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadInstalledPaperFromRealManifest(t *testing.T) {
	dir := t.TempDir()
	writeInstall(t, dir, realPaperManifest, "paper-1.21.11-132.jar")

	got := ReadInstalled(dir, store.Server{Type: "PAPER"}, "1.21.11")
	if got == nil {
		t.Fatal("want installed, got nil")
	}
	if got.Jar != "/data/paper-1.21.11-132.jar" {
		t.Fatalf("jar = %q", got.Jar)
	}
	if got.Build != "132" {
		t.Fatalf("build = %q", got.Build)
	}
}

// Every one of these must return nil: we may only boot from disk when we can
// PROVE the jar matches the desired version. A wrong-jar boot is worse than a
// network install.
func TestReadInstalledPaperRefusesWhenUnproven(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		jar      string
		version  string
	}{
		{"no manifest at all (never baked)", "", "", "1.21.11"},
		{"version changed since install", realPaperManifest, "paper-1.21.11-132.jar", "1.21.4"},
		{"jar file missing", realPaperManifest, "", "1.21.11"},
		{"custom download url — not ours to reason about",
			`{"files":["x.jar"],"minecraftVersion":"1.21.11","build":1,"customDownloadUrl":"https://example.com/x.jar"}`,
			"x.jar", "1.21.11"},
		{"corrupt json", `{not json`, "paper-1.21.11-132.jar", "1.21.11"},
		{"empty version", realPaperManifest, "paper-1.21.11-132.jar", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeInstall(t, dir, tc.manifest, tc.jar)
			if got := ReadInstalled(dir, store.Server{Type: "PAPER"}, tc.version); got != nil {
				t.Fatalf("want nil, got %+v", got)
			}
		})
	}
}

func TestReadInstalledSkipsModpacks(t *testing.T) {
	dir := t.TempDir()
	writeInstall(t, dir, realPaperManifest, "paper-1.21.11-132.jar")
	srv := store.Server{Type: "PAPER", ModpackPlatform: "MODRINTH"}
	if got := ReadInstalled(dir, srv, "1.21.11"); got != nil {
		t.Fatalf("want nil for modpack, got %+v", got)
	}
}

// realPurpurManifest mirrors realPaperManifest's shape; Purpur's build id is a
// string ("2401") rather than a number.
const realPurpurManifest = `{"@type":"me.itzg.helpers.purpur.PurpurManifest","files":["purpur-1.21.11-2401.jar"],"minecraftVersion":"1.21.11","build":"2401","customDownloadUrl":null}`

func writePurpurInstall(t *testing.T, dir, manifest, jar string) {
	t.Helper()
	if manifest != "" {
		if err := os.WriteFile(filepath.Join(dir, ".purpur-manifest.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if jar != "" {
		if err := os.WriteFile(filepath.Join(dir, jar), []byte("jar"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Port of TestReadInstalledPaperRefusesWhenUnproven: readPurpurInstalled
// mirrors readPaperInstalled's refusal logic line for line, but until now that
// was proven only by eyeballing. Every one of these must return nil — we may
// only boot from disk when we can PROVE the jar matches the desired version.
func TestReadInstalledPurpurRefusesWhenUnproven(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		jar      string
		version  string
	}{
		{"no manifest at all (never baked)", "", "", "1.21.11"},
		{"version changed since install", realPurpurManifest, "purpur-1.21.11-2401.jar", "1.21.4"},
		{"jar file missing", realPurpurManifest, "", "1.21.11"},
		{"custom download url — not ours to reason about",
			`{"files":["x.jar"],"minecraftVersion":"1.21.11","build":"1","customDownloadUrl":"https://example.com/x.jar"}`,
			"x.jar", "1.21.11"},
		{"corrupt json", `{not json`, "purpur-1.21.11-2401.jar", "1.21.11"},
		{"empty version", realPurpurManifest, "purpur-1.21.11-2401.jar", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writePurpurInstall(t, dir, tc.manifest, tc.jar)
			if got := ReadInstalled(dir, store.Server{Type: "PURPUR"}, tc.version); got != nil {
				t.Fatalf("want nil, got %+v", got)
			}
		})
	}
}

func TestReadInstalledPurpur(t *testing.T) {
	dir := t.TempDir()
	m := `{"@type":"me.itzg.helpers.purpur.PurpurManifest","files":["purpur-1.21.11-2401.jar"],"minecraftVersion":"1.21.11","build":"2401","customDownloadUrl":null}`
	if err := os.WriteFile(filepath.Join(dir, ".purpur-manifest.json"), []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "purpur-1.21.11-2401.jar"), []byte("jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := ReadInstalled(dir, store.Server{Type: "PURPUR"}, "1.21.11")
	if got == nil || got.Jar != "/data/purpur-1.21.11-2401.jar" || got.Build != "2401" {
		t.Fatalf("got %+v", got)
	}
}

func TestReadInstalledVanilla(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "minecraft_server.1.21.11.jar"), []byte("jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := ReadInstalled(dir, store.Server{Type: "VANILLA"}, "1.21.11")
	if got == nil || got.Jar != "/data/minecraft_server.1.21.11.jar" {
		t.Fatalf("got %+v", got)
	}
	if got.Build != "" {
		t.Fatalf("vanilla has no build concept, got %q", got.Build)
	}
}

// Vanilla resolves "LATEST" against Mojang at boot; a jar pinned from disk would
// silently stop tracking it. Only concrete releases may boot from disk.
func TestReadInstalledVanillaRefusesLatestSentinel(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "minecraft_server.LATEST.jar"), []byte("jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ReadInstalled(dir, store.Server{Type: "VANILLA"}, "LATEST"); got != nil {
		t.Fatalf("want nil, got %+v", got)
	}
}

// Minecraft's versioning jumped from "1.21.x" straight to "26.x" (see
// javaTagForVersion in image.go). A Vanilla server pinned to a concrete
// release in the new scheme must still be allowed to boot from disk — this is
// exactly the newest version line new servers are most likely to be on, so
// refusing it would quietly narrow "protects future servers" down to "protects
// future servers on the legacy 1.x scheme only".
func TestReadInstalledVanillaNewVersionScheme(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "minecraft_server.26.1.jar"), []byte("jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := ReadInstalled(dir, store.Server{Type: "VANILLA"}, "26.1")
	if got == nil || got.Jar != "/data/minecraft_server.26.1.jar" {
		t.Fatalf("got %+v", got)
	}
}

// isNewSchemeRelease/parseRelease (image.go) both tolerate junk after the last
// numeric segment they check (parseRelease ignores the patch Atoi error on
// purpose, "tolerate odd suffixes"), so isConcreteRelease can return true for a
// version string that is not actually a bare release — e.g.
// "1.21.11/../../../../etc/passwd" parses as feature=21 by parseRelease. Both
// srv.Version (owner-controlled via UpdateServerVersion, which only checks
// != "") and a manifest's Files[0] (owner-writable via file manager/SFTP/
// custom-jar upload) reach os.Stat through ReadInstalled's three construction
// sites. Every one of them must refuse to build a path outside dataDir instead
// of proving anything with a crafted name — being wrong here costs one
// networked install, same as every other "can't prove it" case in this file.
func TestReadInstalledRefusesPathTraversalInVersion(t *testing.T) {
	dir := t.TempDir()
	// A real jar OUTSIDE dataDir, at the path the traversal resolves to:
	// readVanillaInstalled builds "minecraft_server.<version>.jar" and joins it
	// onto dataDir, so the first ".." in version cancels the "minecraft_server.X"
	// segment the code itself introduces — a second ".." is what actually climbs
	// out of dataDir.
	outside := filepath.Join(filepath.Dir(dir), "escaped-vanilla.jar")
	if err := os.WriteFile(outside, []byte("not a jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outside)

	version := "1.21.11/../../escaped-vanilla"
	if got := isConcreteRelease(version); !got {
		t.Fatalf("test premise broken: isConcreteRelease(%q) = false, want true (parseRelease tolerates the suffix)", version)
	}
	if got := ReadInstalled(dir, store.Server{Type: "VANILLA"}, version); got != nil {
		t.Fatalf("want nil (crafted version must not reach os.Stat outside dataDir), got %+v", got)
	}
}

func TestReadInstalledRefusesPathTraversalInPaperManifestJar(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(filepath.Dir(dir), "escaped-paper.jar")
	if err := os.WriteFile(outside, []byte("not a jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outside)

	m := `{"files":["../escaped-paper.jar"],"minecraftVersion":"1.21.11","build":132,"customDownloadUrl":null}`
	writeInstall(t, dir, m, "")
	if got := ReadInstalled(dir, store.Server{Type: "PAPER"}, "1.21.11"); got != nil {
		t.Fatalf("want nil for a manifest jar name with a path separator, got %+v", got)
	}
}

func TestReadInstalledRefusesPathTraversalInPurpurManifestJar(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(filepath.Dir(dir), "escaped-purpur.jar")
	if err := os.WriteFile(outside, []byte("not a jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outside)

	m := `{"files":["../escaped-purpur.jar"],"minecraftVersion":"1.21.11","build":"2401","customDownloadUrl":null}`
	writePurpurInstall(t, dir, m, "")
	if got := ReadInstalled(dir, store.Server{Type: "PURPUR"}, "1.21.11"); got != nil {
		t.Fatalf("want nil for a manifest jar name with a path separator, got %+v", got)
	}
}

// isConcreteRelease gates readVanillaInstalled: being wrong in the permissive
// direction risks booting the wrong jar, so pre-release/snapshot strings must
// stay refused even under the new "NN.x[.y]" scheme.
func TestIsConcreteRelease(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"1.21.11", true},
		{"1.7.10", true},
		{"26.1", true}, // new year-based scheme (image.go javaTagForVersion major>=26)
		{"26.2", true},
		{"26.2.1", true},
		{"27.0", true}, // future new-scheme majors
		{"LATEST", false},
		{"", false},
		{"23w45a", false},    // legacy week-based snapshot
		{"26.1-pre1", false}, // new-scheme pre-release must not pass as concrete
		{"garbage", false},
	}
	for _, tc := range cases {
		t.Run(tc.version, func(t *testing.T) {
			if got := isConcreteRelease(tc.version); got != tc.want {
				t.Fatalf("isConcreteRelease(%q) = %v, want %v", tc.version, got, tc.want)
			}
		})
	}
}
