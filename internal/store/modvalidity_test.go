package store

import "testing"

func TestInstallableMods(t *testing.T) {
	cases := []struct {
		name string
		mod  ServerMod
		keep bool
	}{
		// Fail-open: an unchecked row behaves exactly as it did before this
		// feature existed. 539 rows are in this state right after the migration.
		{"never checked", ServerMod{Source: "modrinth", ProjectID: "a"}, true},
		{"ok", ServerMod{Source: "modrinth", ProjectID: "b", InstallState: ModStateOK}, true},
		{"prerelease only", ServerMod{Source: "modrinth", ProjectID: "c", InstallState: ModStatePrereleaseOnly}, false},
		{"no build", ServerMod{Source: "modrinth", ProjectID: "d", InstallState: ModStateNoBuild}, false},
		{"wrong kind", ServerMod{Source: "modrinth", ProjectID: "e", InstallState: ModStateWrongKind}, false},
		{"not found", ServerMod{Source: "curseforge", ProjectID: "f", InstallState: ModStateNotFound}, false},
		// An upload is a file already on the volume; itzg never resolves it, so
		// it cannot abort the install and must never be filtered — whatever a
		// stale verdict says.
		{"upload with a fatal verdict", ServerMod{Source: "upload", ProjectID: "plugins/x.jar", InstallState: ModStateNoBuild}, true},
		// An unknown code is not a licence to drop a customer's plugin.
		{"unknown code", ServerMod{Source: "modrinth", ProjectID: "g", InstallState: "banana"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			keep, skipped := InstallableMods([]ServerMod{c.mod})
			if c.keep && (len(keep) != 1 || len(skipped) != 0) {
				t.Fatalf("want kept, got keep=%d skipped=%d", len(keep), len(skipped))
			}
			if !c.keep && (len(keep) != 0 || len(skipped) != 1) {
				t.Fatalf("want skipped, got keep=%d skipped=%d", len(keep), len(skipped))
			}
		})
	}
}

func TestInstallableModsPreservesOrderAndDoesNotAlias(t *testing.T) {
	in := []ServerMod{
		{Source: "modrinth", ProjectID: "a"},
		{Source: "modrinth", ProjectID: "b", InstallState: ModStatePrereleaseOnly},
		{Source: "modrinth", ProjectID: "c", InstallState: ModStateOK},
	}
	keep, skipped := InstallableMods(in)
	if len(keep) != 2 || keep[0].ProjectID != "a" || keep[1].ProjectID != "c" {
		t.Fatalf("keep = %+v", keep)
	}
	if len(skipped) != 1 || skipped[0].ProjectID != "b" {
		t.Fatalf("skipped = %+v", skipped)
	}
	// MODRINTH_PROJECTS is built from this slice; appending to a shared backing
	// array would let one server's spec mutate another's.
	if len(in) != 3 || in[1].ProjectID != "b" {
		t.Fatalf("input mutated: %+v", in)
	}
}

func TestInstallableModsNilInput(t *testing.T) {
	keep, skipped := InstallableMods(nil)
	if len(keep) != 0 || len(skipped) != 0 {
		t.Fatalf("keep=%v skipped=%v", keep, skipped)
	}
}

// IsFatalModState must be the one allowlist InstallableMods and any other
// caller (internal/modcheck's alert/audit routing) agree on. Before this,
// modcheck's own package decided "fatal" by negation (not "" and not ok) —
// disagreeing with this allowlist the moment a new advisory, non-fatal code
// was added here without modcheck's negation being updated too (review
// round 1, I2).
func TestIsFatalModState(t *testing.T) {
	cases := []struct {
		state string
		fatal bool
	}{
		{"", false},
		{ModStateOK, false},
		{ModStatePrereleaseOnly, true},
		{ModStateNoBuild, true},
		{ModStateWrongKind, true},
		{ModStateNotFound, true},
		{"banana", false}, // unrecognised code: fail open, same as InstallableMods
	}
	for _, c := range cases {
		t.Run(c.state, func(t *testing.T) {
			if got := IsFatalModState(c.state); got != c.fatal {
				t.Errorf("IsFatalModState(%q) = %v, want %v", c.state, got, c.fatal)
			}
		})
	}
}
