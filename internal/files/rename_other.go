//go:build !unix

package files

// isRenameDestinationCollisionErr has no reliable answer off POSIX.
// Windows' own rename path (os.Root.Rename, which goes through
// SetFileInformationByHandleEx rather than plain MoveFileEx) reports a
// non-empty destination directory as a bare ERROR_ACCESS_DENIED —
// indistinguishable from a real permission failure — so mapping it to
// ErrDestinationExists here would misreport a genuine access problem as
// "choose a different name" for no benefit: the boxes this ships to are
// Linux, Windows is a dev-only target (see owner_other.go). Always false, so
// the raw OS error surfaces unmapped (Internal) there, same as before this
// guard existed for this shape.
func isRenameDestinationCollisionErr(_ error) bool {
	return false
}
