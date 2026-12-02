// Package diag translates raw Minecraft server crash/boot logs into plain-English
// cause + suggested fix. It is a pure, deterministic rule table (no external
// calls), run at read-time so improving a rule instantly re-explains old failures.
package diag

import (
	"fmt"
	"regexp"
	"strings"
)

// Context carries server attributes that sharpen a diagnosis (e.g. loader-mismatch
// only makes sense given the configured loader).
type Context struct {
	ServerType string // paper, purpur, vanilla, forge, neoforge, fabric
	Loader     string // forge/neoforge/fabric/"" (see LoaderFromType)
	MCVersion  string
	RamMb      int
	// ModNames maps a mod/plugin project id to its display name. CurseForge's
	// failure text names only the numeric project id ("36083"), which is
	// meaningless to the customer; Modrinth's names the project title already.
	ModNames map[string]string
}

// Diagnosis is the translated, user-facing explanation. All strings are English.
// A zero Diagnosis (empty Code) means "no diagnosis" (empty input).
type Diagnosis struct {
	Code       string
	Title      string
	Detail     string
	Suggestion string
}

// Summary joins Title and Detail for a one-line display/notification.
func (d Diagnosis) Summary() string {
	switch {
	case d.Detail == "":
		return d.Title
	case d.Title == "":
		return d.Detail
	default:
		return d.Title + " — " + d.Detail
	}
}

// TabName is what the panel calls the tab that installs plugins/mods on a
// server of this type. The label is derived from the server type the same
// way in web/lib/modKind.ts's modKindFor (that file names this function back,
// for the same reason: the sixth caller must not drift across the
// Go/TypeScript language boundary by re-deriving this split its own way)
// — PAPER and PURPUR say "Plugins", every other loader says "Mods" — so a
// suggestion (or, since review round 2 of the plugin-install-validity spec,
// an owner-facing alert outside this package) that hardcodes one of them is
// wrong for the other. Five rules below hardcoded "Mods" until 2026-08-23,
// which sent 39 of 53 live servers to a tab that is not on their screen, at
// the one moment their server would not start. Exported so a second caller
// never needs its own copy of this mapping — the exact duplication that
// produced that incident (and, in round 3, recurred a third time in the
// mod-verdict alert's noun — see cmd/controlplane's modVerdictAlertText —
// and a fourth time in the panel's modVerdictLabel, whose wrong_kind branch
// shipped hardcoded to "plugin" with zero test coverage until modKindFor
// unified the split on the TypeScript side too — see web/lib/modKind.ts).
func TabName(serverType string) string {
	switch strings.ToLower(strings.TrimSpace(serverType)) {
	case "paper", "purpur":
		return "Plugins"
	default:
		return "Mods"
	}
}

// tabName is the Context-carrying form every rule in this file already calls
// positionally. See TabName's doc for the actual mapping.
func tabName(ctx Context) string {
	return TabName(ctx.ServerType)
}

// LoaderFromType maps a server TYPE to its mod loader ("" for vanilla/paper-family).
func LoaderFromType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "forge":
		return "forge"
	case "neoforge":
		return "neoforge"
	case "fabric":
		return "fabric"
	default:
		return ""
	}
}

// depFabricRe extracts the dependency name from Fabric's missing-dep message.
// Example: "requires version 0.92.0 or later of fabric-api, which is missing"
var depFabricRe = regexp.MustCompile(`of ([\w.-]+), which is missing`)

// depForgeRe extracts the dependency name from Forge's mandatory-dep message.
// Example: "Mod ID: 'jei', Requested by: 'somemod', ... Actual version: '[MISSING]'"
var depForgeRe = regexp.MustCompile(`Mod ID: '([\w.-]+)'[^\n]*\[MISSING\]`)

type rule struct {
	code  string
	re    *regexp.Regexp
	build func(raw string, m []string, ctx Context) Diagnosis
}

// rules are evaluated in order; first match wins.
// Ordering notes:
//   - mc_version_mismatch precedes loader_mismatch intentionally: the two phrases
//     are mutually exclusive in practice, and "requires minecraft X" must not be
//     shadowed by a broader loader pattern.
//   - missing_dependency is first so dependency errors aren't mis-classified as
//     loader or version mismatches.
var rules = []rule{
	{
		code: "missing_dependency",
		re:   regexp.MustCompile(`(?i)(?:requires version [^ ]+ (?:or later )?of [\w.-]+, which is missing|Missing or unsupported mandatory dependencies|Mod ID: '[\w.-]+',[^\n]*\[MISSING\])`),
		build: func(raw string, _ []string, _ Context) Diagnosis {
			// RE2 returns the leftmost match, so we cannot rely on capture groups
			// inside a single alternation to name the dep. Search the whole raw
			// tail explicitly, trying Fabric form first then Forge form.
			dep := ""
			if fm := depFabricRe.FindStringSubmatch(raw); fm != nil {
				dep = fm[1]
			} else if gm := depForgeRe.FindStringSubmatch(raw); gm != nil {
				dep = gm[1]
			}
			detail := "A required mod/dependency is missing."
			if dep != "" {
				detail = fmt.Sprintf("A mod requires %q, which isn't installed.", dep)
			}
			return Diagnosis{"missing_dependency", "Missing mod dependency", detail,
				"Install the missing dependency, or remove the mod that needs it, then retry."}
		},
	},
	{
		code: "mc_version_mismatch",
		re:   regexp.MustCompile(`(?i)requires minecraft[ ]?(?:version)?[ ]?([\w.]+)`),
		build: func(_ string, m []string, ctx Context) Diagnosis {
			need := m[1]
			detail := "A mod was built for a different Minecraft version than this server."
			if need != "" && ctx.MCVersion != "" {
				detail = fmt.Sprintf("A mod needs Minecraft %s; this server runs %s.", need, ctx.MCVersion)
			} else if need != "" {
				detail = fmt.Sprintf("A mod needs Minecraft %s.", need)
			}
			return Diagnosis{"mc_version_mismatch", "Minecraft version mismatch", detail,
				"Change the server version to match the mod, or use a mod build for your version."}
		},
	},
	{
		code: "loader_mismatch",
		re:   regexp.MustCompile(`(?i)(is not a (?:fabric|forge|quilt|neoforge) mod|requires the (?:forge|fabric|neoforge) (?:mod )?loader)`),
		build: func(_ string, _ []string, _ Context) Diagnosis {
			return Diagnosis{"loader_mismatch", "Wrong mod loader",
				"A jar is for a different loader than this server (e.g. a Forge mod on a Fabric server).",
				"Use mods built for your server's loader, or switch the server type to match."}
		},
	},
	{
		code: "out_of_memory",
		re:   regexp.MustCompile(`(?i)(OutOfMemoryError|Could not reserve enough space|insufficient memory for the Java Runtime)`),
		build: func(_ string, _ []string, _ Context) Diagnosis {
			return Diagnosis{"out_of_memory", "Out of memory",
				"The server ran out of RAM during startup.",
				"Increase the server's RAM tier, then retry."}
		},
	},
	{
		code: "eula",
		re:   regexp.MustCompile(`(?i)agree to the EULA`),
		build: func(_ string, _ []string, _ Context) Diagnosis {
			return Diagnosis{"eula", "EULA not accepted",
				"The Minecraft EULA was not accepted.",
				"This is unusual on our platform — please contact support."}
		},
	},
	{
		code: "port_in_use",
		re:   regexp.MustCompile(`(?i)(FAILED TO BIND TO PORT|Address already in use)`),
		build: func(_ string, _ []string, _ Context) Diagnosis {
			return Diagnosis{"port_in_use", "Port already in use",
				"The server couldn't claim its network port.",
				"This is an internal issue — please contact support."}
		},
	},
	{
		code: "world_corruption",
		re:   regexp.MustCompile(`(?i)(Failed to load (?:level|world)|ChunkLoadingException|Exception generating new chunk)`),
		build: func(_ string, _ []string, _ Context) Diagnosis {
			return Diagnosis{"world_corruption", "World data error",
				"The world data could not be loaded and may be damaged.",
				"Restore a recent backup from the Backups tab, then retry."}
		},
	},
	{
		code: "java_version",
		re:   regexp.MustCompile(`(?i)(UnsupportedClassVersionError|compiled by a more recent version of the Java Runtime)`),
		build: func(_ string, _ []string, _ Context) Diagnosis {
			return Diagnosis{"java_version", "Java version too old",
				"A mod needs a newer Java version than this server runs.",
				"Please contact support so we can match the Java runtime."}
		},
	},
	{
		code: "duplicate_mod",
		re:   regexp.MustCompile(`(?i)(Found a duplicate mod|Duplicate mods|Duplicate mandatory mod)`),
		build: func(_ string, _ []string, ctx Context) Diagnosis {
			return Diagnosis{"duplicate_mod", "Duplicate mod installed",
				"The same mod is installed twice.",
				fmt.Sprintf("Remove the duplicate in the %s tab, then retry.", tabName(ctx))}
		},
	},
	// Provenance for the trigger string (verified against itzg's source, not
	// guessed): docker-minecraft-server's scripts/start-deployPaper:53 does
	// `logError "Failed to download $PAPER_PROJECT"`, and line 8 defaults
	// PAPER_PROJECT:=paper. logError colours the whole line through
	// getErrorColoredLogString ("${red}$errorLogTag $* ${normal}"), so the
	// substring stays contiguous in the log. We never set PAPER_PROJECT, so
	// it is always "paper". This match would stop firing if itzg renames the
	// log string, changes the default project, or we start setting
	// PAPER_PROJECT for a fork build.
	//
	// The boot dies here before install-paper hands off to the server jar,
	// which is before any plugin loads — that ordering is what lets the
	// copy below rule out the customer's own setup. It stops short of
	// blaming PaperMC outright: the same line would appear if our own node
	// had a DNS/egress problem reaching them, so we only claim what the log
	// actually proves ("we could not reach it"), not why.
	{
		code: "vendor_download_failed",
		re:   regexp.MustCompile(`(?i)Failed to download paper`),
		build: func(_ string, _ []string, _ Context) Diagnosis {
			return Diagnosis{"vendor_download_failed", "Could not reach PaperMC's download service",
				"The server couldn't download the Paper server software, so it never started. " +
					"This happened before any of your plugins loaded, so it isn't caused by your setup.",
				"This usually clears up on its own — try starting the server again in a few minutes."}
		},
	},
	// Install-phase failures from itzg's mc-image-helper. These die BEFORE the
	// server jar is launched, so calling them a crash is factually wrong — that
	// fallback copy is what shipped to a paying customer on 2026-07-21.
	//
	// Provenance for the trigger strings (read from mc-image-helper's source,
	// not guessed):
	//   NoFilesAvailableException.java:17     "No files are available for the project '%s' for loader %s and Minecraft version %s"
	//   NoApplicableVersionsException.java:20 "No candidate versions of '%s' [%s] matched versionType=%s"
	//   ModFileRefResolver.java:132           "Unable to find match in latest files for " + ref
	//   UnknownModException.java:11           "Unknown mod '" + slug + "':"
	// These stop matching if itzg rewords them; the fallback then reappears,
	// which TestInstallFailuresAreNeverCalledACrash is there to catch.
	{
		code: "plugin_no_build_for_version",
		re:   regexp.MustCompile(`No files are available for the project '([^']+)' for loader ([\w-]+) and Minecraft version ([\w.+-]+)`),
		build: func(_ string, m []string, ctx Context) Diagnosis {
			return Diagnosis{"plugin_no_build_for_version", "Plugin has no build for this Minecraft version",
				fmt.Sprintf("%s publishes no %s build for Minecraft %s, so the install stopped before the server started.", m[1], m[2], m[3]),
				fmt.Sprintf("Remove it in the %s tab, or run a Minecraft version it supports, then retry.", tabName(ctx))}
		},
	},
	{
		code: "plugin_prerelease_only",
		re:   regexp.MustCompile(`No candidate versions of '([^']+)' \[[^\]]*\] matched versionType=(\w+)`),
		build: func(_ string, m []string, ctx Context) Diagnosis {
			return Diagnosis{"plugin_prerelease_only", "Plugin has no stable build for this Minecraft version",
				fmt.Sprintf("%s only publishes pre-release builds for this Minecraft version; the install asked for a %s build.", m[1], m[2]),
				fmt.Sprintf("Remove it in the %s tab, or run a Minecraft version it has a stable build for, then retry.", tabName(ctx))}
		},
	},
	{
		code: "plugin_file_not_found",
		re:   regexp.MustCompile(`Unable to find match in latest files for (\S+)`),
		build: func(_ string, m []string, ctx Context) Diagnosis {
			who := ctx.ModNames[m[1]]
			if who == "" {
				who = "CurseForge project " + m[1]
			}
			detail := fmt.Sprintf("%s has no CurseForge file for this server", who)
			if ctx.MCVersion != "" {
				detail += fmt.Sprintf(" (Minecraft %s)", ctx.MCVersion)
			}
			detail += ", so the install stopped before the server started."
			return Diagnosis{"plugin_file_not_found", "Plugin has no build for this Minecraft version", detail,
				fmt.Sprintf("Remove it in the %s tab, or run a Minecraft version it supports, then retry.", tabName(ctx))}
		},
	},
	{
		code: "plugin_unknown",
		re:   regexp.MustCompile(`Unknown mod '([^']+)'`),
		build: func(_ string, m []string, ctx Context) Diagnosis {
			return Diagnosis{"plugin_unknown", "Plugin not found",
				fmt.Sprintf("CurseForge no longer has a project called %q.", m[1]),
				fmt.Sprintf("Remove it in the %s tab, then retry.", tabName(ctx))}
		},
	},
}

// Diagnose returns the first matching diagnosis for rawTail, or an "unknown"
// diagnosis if nothing matches. Empty input yields a zero Diagnosis.
func Diagnose(rawTail string, ctx Context) Diagnosis {
	if strings.TrimSpace(rawTail) == "" {
		return Diagnosis{}
	}
	for _, r := range rules {
		if m := r.re.FindStringSubmatch(rawTail); m != nil {
			return r.build(rawTail, m, ctx)
		}
	}
	return Diagnosis{"unknown", "Server crashed on startup", "",
		"Check the log below. If the cause isn't clear, contact support."}
}
