package provision

import (
	"io/fs"
	"os"
	"path/filepath"
)

// DirSizeMB sums the apparent size of all regular files under path (recursive),
// in MB. Cross-platform via WalkDir. Used by the disk-quota sweep — runs on a
// slow ticker (minutes), so the per-file walk cost is acceptable.
//
// exists reports whether path itself is there. A missing path yields
// (0, false, nil): not an error, but NOT a measurement either. The caller must
// never record a !exists result as usage — before 2026-07-26 this returned a
// bare (0, nil), indistinguishable from a genuinely empty data dir, so the
// control-node sweep recorded a fabricated 0 for every server whose data lives
// on another node (17 of 23 in prod).
func DirSizeMB(path string) (int64, bool, error) {
	// Check if path exists; if not, report "no measurement" immediately.
	_, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		// Some other I/O error (permission denied, etc.) — propagate.
		return 0, false, err
	}

	var total int64
	err = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			// Entry vanished mid-walk or other single-entry I/O error — skip.
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			// Entry vanished mid-walk — skip.
			return nil
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return total / (1024 * 1024), true, nil
}
