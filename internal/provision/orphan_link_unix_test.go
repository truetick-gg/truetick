//go:build !windows

package provision

import (
	"os"
	"testing"
)

// makeDirLink plants a directory link at link pointing at target: an
// os.Symlink here. Its Windows twin (orphan_link_windows_test.go) plants a
// junction, the link shape an unprivileged Windows process can create — so the
// refusal test runs on both platforms instead of skipping on one.
func makeDirLink(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("os.Symlink %s -> %s: %v", link, target, err)
	}
}
