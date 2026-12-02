//go:build !unix

package sftp

import "os"

// statOwnerInfo has no meaning off Unix (the boxes are Linux; Windows is a
// dev-only target), so ownership enforcement is skipped there entirely.
func statOwnerInfo(fi os.FileInfo) (uid, gid int, ok bool) {
	return 0, 0, false
}
