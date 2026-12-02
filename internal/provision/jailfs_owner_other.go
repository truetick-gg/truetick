//go:build !unix

package provision

import "os"

// jailOpenNonblock has no O_NONBLOCK on non-unix (Windows is a dev-only target,
// the boxes are Linux); the regular-file checks in jail.readFile and
// jail.writeOwnedTrunc still reject a non-regular file there. See
// jailfs_owner_unix.go.
const jailOpenNonblock = 0

// defaultJailOwnerOf has no meaning off Unix (the boxes are Linux; Windows is a
// dev-only target), so ownership enforcement is skipped there entirely — the
// jail still confines paths, it just does not chown. Mirrors
// internal/files/owner_other.go.
func defaultJailOwnerOf(_ *os.Root, _ string) (uid, gid int, ok bool) {
	return 0, 0, false
}
