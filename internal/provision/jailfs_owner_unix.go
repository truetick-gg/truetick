//go:build unix

package provision

import (
	"os"
	"syscall"
)

// jailOpenNonblock is OR'd into the open flags in jail.readFile and
// jail.writeOwnedTrunc so opening a tenant-planted FIFO returns immediately
// instead of blocking until the other end opens. On unix that is O_NONBLOCK;
// jailfs_owner_other.go uses 0.
const jailOpenNonblock = syscall.O_NONBLOCK

// defaultJailOwnerOf reports the owning uid/gid of a jailed name. ok is false
// when the name cannot be stat'ed or the platform does not expose Unix
// ownership. Mirrors internal/files/owner_unix.go's defaultOwnerOf.
func defaultJailOwnerOf(root *os.Root, name string) (uid, gid int, ok bool) {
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
