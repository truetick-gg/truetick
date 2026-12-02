//go:build unix

package files

import (
	"errors"
	"syscall"
)

// isRenameDestinationCollisionErr reports whether err is one of rename(2)'s
// own signals that the destination is a real, pre-existing conflict our
// Stat-based pre-check in Rename didn't already catch — every one of these
// means "something is genuinely at toRel that this call must not replace,"
// never some unrelated failure (permission, I/O, jail):
//
//   - ENOTEMPTY or EEXIST: the destination is a non-empty directory. Linux's
//     own rename(2) man page documents BOTH as legal for this exact
//     condition ("the actual error code used varies depending on the
//     filesystem and platform") — checking only ENOTEMPTY left a
//     filesystem-dependent gap where an EEXIST-reporting filesystem still
//     leaked the raw OS error through as Internal.
//   - ENOTDIR or EISDIR: Rename's pre-check Stats the destination, which
//     FOLLOWS symlinks — so a destination that is a SYMLINK pointing at a
//     directory reports IsDir()=true there, matching a directory source and
//     passing the type-mismatch pre-check with nothing refused. rename(2)
//     itself is not fooled: it checks the destination path's own type (the
//     symlink itself), not what it points to, when the source is a
//     directory — and fails ENOTDIR. The mirror case (EISDIR) is included
//     for the same reason the symmetric type-mismatch pre-check above is:
//     nothing about a raw OS type-mismatch error here can mean anything
//     other than "the destination pre-check's Stat and rename(2)'s own view
//     of toRel's type disagreed" (a symlink, or a race), never a return
//     this function's caller should treat as anything but a real,
//     unresolvable collision at toRel.
func isRenameDestinationCollisionErr(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) ||
		errors.Is(err, syscall.EEXIST) ||
		errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.EISDIR)
}
