//go:build unix

package rcon

import (
	"fmt"
	"os"
	"syscall"
)

// notPrivate says why the state directory fi is not private to this process's
// user — owned by another uid, or open to group or others — or "" when it is.
func notPrivate(fi os.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "has an owner that cannot be read"
	}
	if euid := os.Geteuid(); int(st.Uid) != euid {
		return fmt.Sprintf("is owned by uid %d, not by this process's uid %d", st.Uid, euid)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Sprintf("has mode %#o, want 0700", perm)
	}
	return ""
}
