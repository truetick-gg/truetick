//go:build !windows

package backup

import (
	"os"
	"syscall"
)

// defaultOwnerOfPath reads a path's uid/gid. Returns ok=false when the owner is
// root (0:0): that means the directory is our own leftover rather than a
// container-owned mount, and re-applying it would be a no-op that hides the
// real problem.
func defaultOwnerOfPath(path string) (uid, gid int, ok bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, 0, false
	}
	st, okCast := fi.Sys().(*syscall.Stat_t)
	if !okCast {
		return 0, 0, false
	}
	u, g := int(st.Uid), int(st.Gid)
	if u == 0 && g == 0 {
		return 0, 0, false
	}
	return u, g, true
}
