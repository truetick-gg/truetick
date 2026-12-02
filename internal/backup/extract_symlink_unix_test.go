//go:build !windows

package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Split from extract_test.go (tamper: a runtime skip call on Windows is
// invisible in a green run). The escape this pins is the same one
// TestOSRootRefusesAWindowsJunctionEscape pins in
// extract_junction_windows_test.go: each platform can only CREATE the link
// shape it supports (an os.Symlink here, a junction there — a Windows
// directory symlink needs Developer Mode/admin, but a FILE-target link like
// this one has no unprivileged Windows equivalent at all), so between the
// two build-tagged files both platforms assert a refusal instead of one of
// them silently skipping.

// Critical 2 (Task 2 review, round 2): a pre-existing entry in the LIVE
// destination that is actually a symlink to a host file outside the server's
// data dir — the exact shape named in review ("config.yml -> /etc/shadow")
// — must not be opened with O_TRUNC through the link. os.Root must refuse it
// at the OpenFile step.
func TestExtractArchiveRefusesToWriteThroughAPreexistingSymlink(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	plugins := filepath.Join(dataRoot, "s1", "plugins")
	outside := t.TempDir()
	secret := filepath.Join(outside, "shadow")
	if err := os.WriteFile(secret, []byte("root:x:0:0"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(plugins, "config.yml")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
	writeTarGzArchive(t, filepath.Join(plugins, "a.tar.gz"), map[string]string{"config.yml": "new"})

	if _, err := m.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 1<<20, 100); err == nil {
		t.Fatal("want an error, got nil — writing through the symlink must be refused, not followed")
	}
	if b, _ := os.ReadFile(secret); string(b) != "root:x:0:0" {
		t.Errorf("the symlink target outside the server's data dir was overwritten: %q", b)
	}
}
