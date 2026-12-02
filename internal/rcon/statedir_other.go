//go:build !unix

package rcon

import "os"

// notPrivate has nothing to check off Unix: file ownership and mode bits are
// not Windows concepts, and the boxes are Linux (Windows is a dev-only target).
// The symlink, directory and marker checks still apply.
func notPrivate(os.FileInfo) string { return "" }
