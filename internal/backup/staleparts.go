package backup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// partSuffix is the name CreateFile tars to before it promotes the archive by
// rename: <backupRoot>/<serverID>/<id>.tar.gz.part.
const partSuffix = ".tar.gz.part"

// RemoveStaleParts deletes the partial archives that a process which died
// mid-tar left under backupRoot. It returns how many it removed.
//
// CreateFile removes its .part itself on every orderly failure. It cannot
// when the process dies: a deploy recreating the control container, an agent
// restart or OOM. The file then stays at its size of the moment, possibly
// several GB, and nothing else ever deletes it. Both disk scanners and
// AdoptOrphanBackups match only .tar.gz, so it never shows up anywhere.
//
// A file counts as such a leftover when it sits exactly one level below
// backupRoot (where CreateFile writes), is a regular file named *.tar.gz.part,
// and nothing has written to it for olderThan. A tar in progress keeps
// writing to its .part, so its modification time stays within seconds of
// now. Everything else, finished archives and moveFile's .copy-* temps
// included, is left alone. A missing backupRoot is not an error: a node that
// has never taken a backup has none. It keeps going past a file or directory
// it cannot handle and returns the first such error.
func RemoveStaleParts(backupRoot string, olderThan time.Duration, now time.Time) (int, error) {
	servers, err := os.ReadDir(backupRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	var firstErr error
	keep := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	for _, s := range servers {
		if !s.IsDir() {
			continue
		}
		dir := filepath.Join(backupRoot, s.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			keep(err)
			continue
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), partSuffix) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) { // promoted or cleaned up meanwhile
					keep(err)
				}
				continue
			}
			if now.Sub(info.ModTime()) < olderThan {
				continue
			}
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					keep(err)
				}
				continue
			}
			removed++
		}
	}
	return removed, firstErr
}
