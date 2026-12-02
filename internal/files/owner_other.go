//go:build !unix

package files

import "os"

// defaultOwnerOf has no meaning off Unix (the boxes are Linux; Windows is a
// dev-only target), so ownership enforcement is skipped there entirely: ok=false
// makes every adopt/repair a no-op, and the write paths behave as they did
// before ownership enforcement existed.
func defaultOwnerOf(_ *os.Root, _ string) (uid, gid int, ok bool) {
	return 0, 0, false
}
