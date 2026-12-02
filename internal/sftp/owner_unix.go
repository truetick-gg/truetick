//go:build unix

package sftp

import (
	"os"
	"syscall"
)

// statOwnerInfo reports the uid/gid embedded in fi's platform-specific Sys()
// value. ok is false when the platform does not expose Unix ownership.
func statOwnerInfo(fi os.FileInfo) (uid, gid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}
