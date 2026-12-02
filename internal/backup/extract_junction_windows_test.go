//go:build windows

package backup

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Split from extract_test.go (tamper: a runtime skip call on non-Windows is
// invisible in a green run). The escape this pins is the same one
// TestExtractArchiveRefusesToWriteThroughAPreexistingSymlink pins in
// extract_symlink_unix_test.go: each platform can only CREATE the link shape
// it supports (a junction here, an os.Symlink there), so between the two
// build-tagged files both platforms assert a refusal instead of one of them
// silently skipping.

// Gap identified in review round 3: this pins the underlying os.Root
// guarantee directly against a real NTFS junction, independent of
// ExtractArchive's own plumbing, and — unlike the os.Symlink-based tests
// above — runs unconditionally on Windows (no privilege needed for a
// junction), so the merge gate, which runs on this exact machine, actually
// gates on it instead of relying on Linux CI to be the only place a
// refusal is ever exercised.
func TestOSRootRefusesAWindowsJunctionEscape(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "sentinel.txt"), []byte("untouched"), 0o644); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(base, "evil")
	cmd := exec.Command("cmd", "/c", "mklink", "/J", junction, outside)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}

	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if _, err := root.Stat("evil"); err == nil {
		t.Error("root.Stat followed the junction instead of refusing it")
	}
	if f, err := root.OpenFile("evil/pwned.txt", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644); err == nil {
		_ = f.Close()
		t.Error("root.OpenFile wrote through the junction instead of refusing it")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned.txt")); err == nil {
		t.Error("a file landed outside the root through the junction")
	}
}
