//go:build windows

package backup

// defaultOwnerOfPath: Windows does not model unix ownership. Reporting
// "unknown" makes reownTree a no-op, which is the correct behaviour on a dev
// box — prod is Linux.
func defaultOwnerOfPath(string) (uid, gid int, ok bool) { return 0, 0, false }
