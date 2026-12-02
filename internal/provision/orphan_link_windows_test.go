//go:build windows

package provision

import (
	"os/exec"
	"testing"
)

// makeDirLink plants a directory link at link pointing at target: an NTFS
// junction here (os.Symlink needs Developer Mode or admin on Windows, a
// junction does not). See orphan_link_unix_test.go for the symlink twin.
func makeDirLink(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s %s: %v: %s", link, target, err, out)
	}
}
