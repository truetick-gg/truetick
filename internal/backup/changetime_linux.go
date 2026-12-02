//go:build linux

package backup

import (
	"io/fs"
	"syscall"
)

// changeTime is the entry's ctime in nanoseconds: the kernel sets it on every
// write, chmod, chown, rename and `cp -p`, and nothing in userspace can set it
// back — so a file rewritten with its old mtime and size still changes the
// fingerprint (ADR-0107). 0 when the platform's stat does not carry it.
func changeTime(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctim.Sec*1e9 + st.Ctim.Nsec
	}
	return 0
}
