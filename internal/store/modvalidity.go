package store

// Verdict codes for ServerMod.InstallState. They mirror the sentinel errors in
// internal/catalog one-for-one, so a new refusal reason there gets a code here
// rather than being flattened into "bad".
const (
	ModStateOK             = "ok"
	ModStatePrereleaseOnly = "prerelease_only"
	ModStateNoBuild        = "no_build"
	ModStateWrongKind      = "wrong_kind"
	ModStateNotFound       = "not_found"
	// ModStatePinMismatch: the project installs here, but its PINNED build is
	// not published for the server's loader and current Minecraft version —
	// typically a pin that outlived a version change. ADVISORY, not fatal: a
	// pin by id is installed without itzg's compatibility check, and a build
	// for a neighbouring version may well run, so dropping the entry from the
	// install (what a fatal state does) would take away a jar that works. The
	// owner is told and picks another build.
	ModStatePinMismatch = "pin_mismatch"
)

// fatalModStates are the verdicts that make itzg abort container init before
// Java starts. Anything not listed here — including "" and any code this build
// does not recognise — is installed as before: a verdict we cannot read is not
// permission to drop a paying customer's plugin.
var fatalModStates = map[string]struct{}{
	ModStatePrereleaseOnly: {},
	ModStateNoBuild:        {},
	ModStateWrongKind:      {},
	ModStateNotFound:       {},
}

// IsFatalModState reports whether state is one of the install-blocking
// verdicts. This is the one allowlist every caller must agree on — before
// this was exported, internal/modcheck's alert/audit routing decided "fatal"
// by negation (not "" and not ok), which silently disagrees with this
// allowlist the moment a new non-fatal advisory code is added here without
// that negation being updated too (review round 1, I2).
func IsFatalModState(state string) bool {
	_, fatal := fatalModStates[state]
	return fatal
}

// InstallableMods splits mods into the ones that go into the container env and
// the ones that would kill the install. Order is preserved in both halves.
//
// An "upload" row is never skipped: its ProjectID is a path to a jar already on
// the data volume, which itzg does not resolve and cannot fail on.
func InstallableMods(mods []ServerMod) (keep, skipped []ServerMod) {
	for _, m := range mods {
		if m.Source == "upload" {
			keep = append(keep, m)
			continue
		}
		if IsFatalModState(m.InstallState) {
			skipped = append(skipped, m)
			continue
		}
		keep = append(keep, m)
	}
	return keep, skipped
}
