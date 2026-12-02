package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrUnchanged is CreateFileOfKind's answer for an automatic backup of a
// server none of whose files has changed since its newest automatic backup
// (ADR-0107): the archive would be a copy of that one. Before, a sleeping
// server got a full archive of the same files every day — on 2026-10-16 about
// 600 GB of the fleet's backups were such copies.
var ErrUnchanged = errors.New("the server's files have not changed since its newest automatic backup")

// autoFingerprintFile, in a server's backup directory, names the newest
// automatic archive, its size, and the fingerprint of the files it was taken
// of: "<fingerprint> <backup id> <size>\n". The scanners that list archives
// match *.tar.gz only, so it is never mistaken for one.
const autoFingerprintFile = ".auto-fingerprint"

// treeFingerprint is a digest of every entry under root — its path and type,
// and for a file its size, modification time and (on Linux) change time. Any
// write, create, delete, rename, chmod or chown under root changes it, and so
// does a file rewritten with its old size and mtime: nothing in userspace sets
// ctime back. Reading does not change it. Only stats, no reads. An entry it
// cannot stat fails it: a fingerprint that may have missed a change must not
// skip a backup.
func treeFingerprint(root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		// WalkDir visits in lexical order, so the digest does not depend on
		// the order the filesystem lists a directory in. A directory's own
		// size and times are left out: what changes them — an entry created,
		// removed or renamed in it — changes the paths listed here anyway, and
		// NTFS updates a directory's time lazily, after its child is written.
		if d.IsDir() {
			fmt.Fprintf(h, "%s\x00%d\n", filepath.ToSlash(rel), info.Mode())
			return nil
		}
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00%d\x00%d\n", filepath.ToSlash(rel), info.Mode(), info.Size(), info.ModTime().UnixNano(), changeTime(info))
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sameAsLastAuto reports whether fp is the fingerprint recorded with the
// newest automatic archive in dir, and that archive is still there at the size
// it was written. An archive deleted since (by hand, or by retention) means the
// files are no longer backed up as they are, whatever the fingerprint says;
// one of another size — truncated, replaced — is not a copy to rely on. Since
// a skip leaves that archive as the only local copy of the files (ADR-0107),
// this is what keeps a broken one from standing in for a backup.
func sameAsLastAuto(dir, fp string) bool {
	b, err := os.ReadFile(filepath.Join(dir, autoFingerprintFile))
	if err != nil {
		return false
	}
	f := strings.Fields(string(b))
	if len(f) != 3 || f[0] != fp || !validPathComponent(f[1]) {
		return false
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, f[1]+".tar.gz"))
	return err == nil && info.Mode().IsRegular() && info.Size() == size
}

// recordAuto records fp as the fingerprint of the automatic archive id, of
// size bytes, in dir. It replaces the previous record by rename, so a reader
// sees one whole record or the other; without an fsync, a crash right after
// can leave a short or empty file instead — which matches no fingerprint, so
// the next automatic backup is simply taken.
func recordAuto(dir, fp, id string, size int64) error {
	tmp := filepath.Join(dir, autoFingerprintFile+".tmp")
	if err := os.WriteFile(tmp, []byte(fmt.Sprintf("%s %s %d\n", fp, id, size)), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, autoFingerprintFile))
}
