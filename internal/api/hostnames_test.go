package api

import "testing"

func TestPrimaryHostname(t *testing.T) {
	if got := PrimaryHostname("mybest", "truetick.gg"); got != "mybest.truetick.gg" {
		t.Fatalf("got %q", got)
	}
	if got := PrimaryHostname("mybest", ""); got != "mybest" {
		t.Fatalf("bare-label dev: got %q", got)
	}
}

func TestLegacyHostname(t *testing.T) {
	if got := legacyHostname("mybest", "eu.truetick.gg"); got != "mybest.eu.truetick.gg" {
		t.Fatalf("got %q", got)
	}
	if got := legacyHostname("mybest", ""); got != "" {
		t.Fatalf("no public_host -> empty, got %q", got)
	}
}

func TestReservedLabels(t *testing.T) {
	// cluster: na-1 keeps its cluster certificates in <dataRoot>/cluster, so
	// files.ValidateServerID refuses the id; reserved here too so the answer
	// says "reserved", not "invalid" (2026-09-23 review of B08, M4).
	for _, r := range []string{"www", "app", "api", "docs", "mc", "na", "eu", "admin", "cluster"} {
		if !IsReservedLabel(r) {
			t.Fatalf("%q should be reserved", r)
		}
	}
	if IsReservedLabel("mybest") {
		t.Fatal("mybest should not be reserved")
	}
	if !IsReservedLabel("WWW") { // case-insensitive
		t.Fatal("reserved check must be case-insensitive")
	}
}
