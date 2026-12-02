//go:build !windows

package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestExtractArchiveRefusesToWriteThroughAPreexistingSymlink
// (extract_symlink_unix_test.go), for a plain tar: the untarLimitedFromReader
// branch must open entries through the same os.Root, so a pre-existing
// "config.yml -> /etc/shadow" is refused rather than truncated as root.
func TestExtractArchiveRefusesToWriteThroughAPreexistingSymlinkForAPlainTar(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	plugins := filepath.Join(dataRoot, "s1", "plugins")
	secret := filepath.Join(t.TempDir(), "shadow")
	if err := os.WriteFile(secret, []byte("root:x:0:0"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(plugins, "config.yml")); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
	writePlainTarMap(t, filepath.Join(plugins, "a.tar"), map[string]string{"config.yml": "new"})

	if _, err := m.ExtractArchive(context.Background(), "s1", "plugins/a.tar", "plugins", 1<<20, 100); err == nil {
		t.Fatal("want an error, got nil — writing through the symlink must be refused, not followed")
	}
	if b, _ := os.ReadFile(secret); string(b) != "root:x:0:0" {
		t.Errorf("the symlink target outside the server's data dir was overwritten: %q", b)
	}
}
