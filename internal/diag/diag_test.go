package diag

import (
	"strings"
	"testing"
)

func TestDiagnoseEmptyIsZero(t *testing.T) {
	if d := Diagnose("   \n", Context{}); d.Code != "" {
		t.Fatalf("empty tail should yield zero Diagnosis, got code %q", d.Code)
	}
}

// TabName is exported (review round 2, Imp-3 on the plugin-install-validity
// spec) so a second caller (cmd/controlplane's mod-verdict alert copy) can
// name the right tab without keeping its own copy of this mapping — the
// exact duplication that sent five suggestions here to a "Mods tab" that
// does not exist on PAPER/PURPUR until 2026-08-23.
func TestTabName(t *testing.T) {
	cases := []struct{ serverType, want string }{
		{"PAPER", "Plugins"},
		{"PURPUR", "Plugins"},
		{"FABRIC", "Mods"},
		{"FORGE", "Mods"},
		{"NEOFORGE", "Mods"},
		{"VANILLA", "Mods"},
		{"", "Mods"},
		{"paper", "Plugins"}, // case-insensitive, matches tabName(ctx Context)'s existing behavior
	}
	for _, c := range cases {
		t.Run(c.serverType, func(t *testing.T) {
			if got := TabName(c.serverType); got != c.want {
				t.Errorf("TabName(%q) = %q, want %q", c.serverType, got, c.want)
			}
		})
	}
}

func TestDiagnoseSignatures(t *testing.T) {
	cases := []struct {
		name, log, wantCode string
	}{
		{"fabric missing dep", "Incompatible mods found!\nMod 'Some Mod' (somemod) 1.0 requires version 0.92.0 or later of fabric-api, which is missing!", "missing_dependency"},
		{"forge missing dep", "Missing or unsupported mandatory dependencies:\n\tMod ID: 'jei', Requested by: 'somemod', Expected range: '[1.0,)', Actual version: '[MISSING]'", "missing_dependency"},
		{"mc version", "Mod somemod requires minecraft 1.20.1 or above, but the server is running 1.21", "mc_version_mismatch"},
		{"loader mismatch", "The file mymod.jar is not a Fabric mod, ignoring", "loader_mismatch"},
		{"oom", "java.lang.OutOfMemoryError: Java heap space", "out_of_memory"},
		{"eula", "You need to agree to the EULA in order to run the server. Go to eula.txt for more info.", "eula"},
		{"port", "**** FAILED TO BIND TO PORT!\njava.net.BindException: Address already in use", "port_in_use"},
		{"world", "java.lang.RuntimeException: Failed to load level data", "world_corruption"},
		{"java version", "java.lang.UnsupportedClassVersionError: foo/Bar has been compiled by a more recent version of the Java Runtime (class file version 65.0)", "java_version"},
		{"duplicate", "Found a duplicate mod somemod with version 1.0", "duplicate_mod"},
		{"vendor download failed", "[init] Downloading Paper 1.21.11...\n[init] ERROR: Failed to download paper\n", "vendor_download_failed"},
		{"unknown", "some totally unrecognized stack trace\nat foo.bar.Baz", "unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Diagnose(c.log, Context{ServerType: "fabric"})
			if d.Code != c.wantCode {
				t.Fatalf("code = %q, want %q", d.Code, c.wantCode)
			}
			if d.Title == "" || d.Suggestion == "" {
				t.Fatalf("title/suggestion must be non-empty for code %q", d.Code)
			}
		})
	}
}

func TestDiagnoseExtractsDependencyName(t *testing.T) {
	d := Diagnose("Mod 'Some Mod' (somemod) 1.0 requires version 0.92.0 or later of fabric-api, which is missing!", Context{})
	if !strings.Contains(d.Detail, "fabric-api") {
		t.Fatalf("detail %q should mention fabric-api", d.Detail)
	}
}

func TestDiagnoseExtractsForgeDependencyName(t *testing.T) {
	in := "Missing or unsupported mandatory dependencies:\n\tMod ID: 'jei', Requested by: 'somemod', Expected range: '[1.0,)', Actual version: '[MISSING]'"
	d := Diagnose(in, Context{})
	if d.Code != "missing_dependency" {
		t.Fatalf("code = %q", d.Code)
	}
	if !strings.Contains(d.Detail, "jei") {
		t.Fatalf("Forge detail %q should name the missing dep 'jei'", d.Detail)
	}
}

// The 2026-07-16 fill.papermc.io outage taught us this matters: a customer
// opened a ticket blaming their own plugin, when the boot died inside
// install-paper — before plugins load at all. The summary/suggestion must
// name the real cause and rule out the customer's setup, without overclaiming
// that the vendor is definitely at fault (a local DNS/egress problem would
// produce the same log line).
func TestDiagnoseVendorDownloadFailed(t *testing.T) {
	tail := "[init] Downloading Paper 1.21.11...\n[init] ERROR: Failed to download paper\n"
	d := Diagnose(tail, Context{ServerType: "paper"})
	if d.Code != "vendor_download_failed" {
		t.Fatalf("code = %q, want vendor_download_failed", d.Code)
	}
	if !strings.Contains(d.Summary(), "PaperMC") {
		t.Fatalf("summary %q should name PaperMC", d.Summary())
	}
	if !strings.Contains(d.Detail, "plugins") {
		t.Fatalf("detail %q should rule out the customer's plugins", d.Detail)
	}
	if strings.Contains(d.Detail, "their side") || strings.Contains(d.Detail, "outage on their") {
		t.Fatalf("detail %q overclaims vendor fault; a local DNS/egress problem would look identical", d.Detail)
	}
}

// A mention of "Downloading Paper" alone — without itzg's specific failure
// line — must not trigger the vendor diagnosis, and an unrelated crash must
// still fall through to the generic "unknown" diagnosis.
func TestDiagnoseVendorDownloadDoesNotOvermatch(t *testing.T) {
	d := Diagnose("[init] Downloading Paper 1.21.11...\n[init] Done, 1234ms\n", Context{})
	if d.Code == "vendor_download_failed" {
		t.Fatalf("a successful download log line must not be classified as vendor_download_failed")
	}
}

func TestDiagnosePluginNoBuildForVersion(t *testing.T) {
	raw := "[mc-image-helper] 12:41:19.624 ERROR : Invalid parameter provided for 'modrinth' command: No files are available for the project 'Floodgate' for loader paper and Minecraft version 26.2"
	d := Diagnose(raw, Context{ServerType: "PAPER", MCVersion: "26.2"})
	if d.Code != "plugin_no_build_for_version" {
		t.Fatalf("code = %q, want plugin_no_build_for_version", d.Code)
	}
	if !strings.Contains(d.Detail, "Floodgate") || !strings.Contains(d.Detail, "26.2") {
		t.Fatalf("detail must name the plugin and the version, got %q", d.Detail)
	}
}

func TestDiagnosePluginPrereleaseOnly(t *testing.T) {
	raw := "[mc-image-helper] 12:45:09.732 ERROR : Invalid parameter provided for 'modrinth' command: No candidate versions of 'Geyser' [2.11.0-b1200-beta, 2.11.0-b1199-beta] matched versionType=release"
	d := Diagnose(raw, Context{ServerType: "PAPER", MCVersion: "26.2"})
	if d.Code != "plugin_prerelease_only" {
		t.Fatalf("code = %q, want plugin_prerelease_only", d.Code)
	}
	if !strings.Contains(d.Detail, "Geyser") {
		t.Fatalf("detail must name the plugin, got %q", d.Detail)
	}
}

// The CurseForge failure names only the numeric project id, so the diagnosis
// has to resolve it through ModNames or the customer sees "36083".
func TestDiagnoseCurseForgeFileNotFoundNamesThePlugin(t *testing.T) {
	raw := "[mc-image-helper] 13:05:32.637 ERROR : Invalid parameter provided for 'curseforge-files' command: Unable to find match in latest files for 36083"
	d := Diagnose(raw, Context{ServerType: "PAPER", MCVersion: "26.2", ModNames: map[string]string{"36083": "AuthMe Reloaded"}})
	if d.Code != "plugin_file_not_found" {
		t.Fatalf("code = %q, want plugin_file_not_found", d.Code)
	}
	if !strings.Contains(d.Detail, "AuthMe Reloaded") {
		t.Fatalf("detail must name the plugin, got %q", d.Detail)
	}
}

func TestDiagnoseCurseForgeFileNotFoundWithoutModNames(t *testing.T) {
	raw := "ERROR : Invalid parameter provided for 'curseforge-files' command: Unable to find match in latest files for 36083"
	d := Diagnose(raw, Context{ServerType: "PAPER", MCVersion: "26.2"})
	if d.Code != "plugin_file_not_found" || !strings.Contains(d.Detail, "36083") {
		t.Fatalf("must fall back to the raw id, got code=%q detail=%q", d.Code, d.Detail)
	}
}

func TestDiagnoseUnknownMod(t *testing.T) {
	d := Diagnose("ERROR : Unknown mod 'nosuchplugin':", Context{ServerType: "PAPER"})
	if d.Code != "plugin_unknown" {
		t.Fatalf("code = %q, want plugin_unknown", d.Code)
	}
}

// Guard against the fallback silently reclaiming these logs if a rule regex is
// broken later: the customer-facing lie we are removing is exactly this string.
func TestInstallFailuresAreNeverCalledACrash(t *testing.T) {
	for _, raw := range []string{
		"ERROR : Invalid parameter provided for 'modrinth' command: No files are available for the project 'Floodgate' for loader paper and Minecraft version 26.2",
		"ERROR : Invalid parameter provided for 'curseforge-files' command: Unable to find match in latest files for 36083",
	} {
		if d := Diagnose(raw, Context{}); d.Title == "Server crashed on startup" {
			t.Fatalf("install failure fell back to the crash copy: %q", raw)
		}
	}
}

func TestLoaderFromType(t *testing.T) {
	for in, want := range map[string]string{"PAPER": "", "paper": "", "FORGE": "forge", "neoforge": "neoforge", "FABRIC": "fabric", "VANILLA": ""} {
		if got := LoaderFromType(in); got != want {
			t.Fatalf("LoaderFromType(%q) = %q, want %q", in, got, want)
		}
	}
}

// The panel names that tab from the server type: "Plugins" on PAPER/PURPUR,
// "Mods" everywhere else (web/app/dashboard/servers/[id]/page.tsx). Five
// suggestions here said "Mods tab" unconditionally, so 39 of 53 live servers
// were told to open a tab that is not on their screen — and they were told it
// at the one moment their server would not start. Found on slatesmp, 2026-08-23,
// when the customer answered "I don't see a Mods tab".
func TestSuggestionsNameTheTabThisServerActuallyHas(t *testing.T) {
	// One raw log per rule that points at the tab.
	raws := map[string]string{
		"duplicate_mod":               "[12:00:00] Found a duplicate mod",
		"plugin_no_build_for_version": "[mc-image-helper] ERROR : No files are available for the project 'spark' for loader paper and Minecraft version 1.21.11",
		"plugin_prerelease_only":      "[mc-image-helper] ERROR : No candidate versions of 'Emotecraft' [3.2.0-b163=beta] matched versionType=release",
		"plugin_file_not_found":       "[mc-image-helper] ERROR : Unable to find match in latest files for 36083",
		"plugin_unknown":              "[mc-image-helper] ERROR : Unknown mod 'nope':",
	}
	for code, raw := range raws {
		for _, typ := range []string{"PAPER", "PURPUR"} {
			d := Diagnose(raw, Context{ServerType: typ, MCVersion: "1.21.11"})
			if d.Code != code {
				t.Fatalf("%s/%s: code = %q", code, typ, d.Code)
			}
			if !strings.Contains(d.Suggestion, "Plugins tab") {
				t.Errorf("%s/%s: suggestion should name the Plugins tab, got %q", code, typ, d.Suggestion)
			}
			if strings.Contains(d.Suggestion, "Mods tab") {
				t.Errorf("%s/%s: suggestion names a tab this server does not have: %q", code, typ, d.Suggestion)
			}
		}
		// Modded loaders keep "Mods" — that IS their tab.
		d := Diagnose(raw, Context{ServerType: "FABRIC", MCVersion: "1.21.11"})
		if !strings.Contains(d.Suggestion, "Mods tab") {
			t.Errorf("%s/FABRIC: suggestion should name the Mods tab, got %q", code, d.Suggestion)
		}
	}
}
