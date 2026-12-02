package api

import (
	"testing"

	"mchost/internal/store"
)

// The panel had no way to tell an owner which Java their server runs on, so a
// customer asking "how do I change the Java version?" got three different
// wrong answers in Discord and then silence. java_runtime is that answer.
//
// It is computed here rather than stored: provision.JavaRuntimeForVersion is
// the SAME function that picks the container's image tag, so the field cannot
// state a JRE that provisioning did not choose. Deriving it in the panel
// instead would put a second copy of the version→JRE rule in TypeScript, and
// that rule changes with every Minecraft release.
func TestToPBJavaRuntime(t *testing.T) {
	svc := &Service{}
	for _, c := range []struct {
		name, typ, version, want string
	}{
		{"paper on a current release", "PAPER", "1.21.11", "25"},
		{"neoforge in the range that used to inherit the config tag", "NEOFORGE", "1.21.1", "21"},
		{"old forge that needs java 8", "FORGE", "1.16.5", "8"},
		{"fabric mid-range", "FABRIC", "1.20.4", "17"},
		{"vanilla", "VANILLA", "1.21.4", "21"},
		// A modpack with no resolved game version still boots on the same
		// image the tag picks, so it gets the same answer rather than a blank.
		{"unknown version", "PAPER", "", "21"},
	} {
		got := svc.toPB(t.Context(), store.Server{ID: "s1", Type: c.typ, Version: c.version}).JavaRuntime
		if got != c.want {
			t.Errorf("%s: JavaRuntime = %q, want %q", c.name, got, c.want)
		}
	}
}

// Two server types do not run an itzg Minecraft image at all: VELOCITY runs
// itzg/mc-proxy (whose JRE this mapping says nothing about) and PUMPKIN is a
// Rust server with no JVM in it. Naming a Java version for either would be an
// invented number on a screen the owner is meant to trust — the empty string
// is the honest answer, and the panel renders nothing for it.
func TestToPBJavaRuntimeEmptyForNonItzgImages(t *testing.T) {
	svc := &Service{}
	for _, typ := range []string{"VELOCITY", "PUMPKIN"} {
		if got := svc.toPB(t.Context(), store.Server{ID: "s1", Type: typ, Version: "1.21.11"}).JavaRuntime; got != "" {
			t.Errorf("%s: JavaRuntime = %q, want empty (not a JVM Minecraft image)", typ, got)
		}
	}
}
