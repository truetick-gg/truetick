//go:build unix

package files

import (
	"os"
	"syscall"
)

// defaultOwnerOf reports the owning uid/gid of a jailed path. ok is false when
// the path cannot be stat'ed or the platform does not expose Unix ownership.
func defaultOwnerOf(root *os.Root, name string) (uid, gid int, ok bool) {
	fi, err := root.Stat(name)
	if err != nil {
		return 0, 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}
