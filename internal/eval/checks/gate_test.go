package checks

import "testing"

func TestDefaultGateIncludesTamperAndInvariant(t *testing.T) {
	set := DefaultGate(GateConfig{TestDBURL: "", TrustedRef: "main"})
	names := map[string]bool{}
	for _, c := range set {
		names[c.Name()] = true
	}
	for _, want := range []string{"go-build", "go-test", "go-vet", "gofmt", "web-typecheck", "tamper", "invariant-pack", "migration-lint", "panel-secrets"} {
		if !names[want] {
			t.Errorf("DefaultGate missing %q (got %v)", want, names)
		}
	}
}

func TestDefaultGateDefaultsTrustedRef(t *testing.T) {
	// Empty TrustedRef must not panic and must still include invariant-pack.
	set := DefaultGate(GateConfig{})
	found := false
	for _, c := range set {
		if c.Name() == "invariant-pack" {
			found = true
		}
	}
	if !found {
		t.Fatal("invariant-pack missing when TrustedRef empty")
	}
}
