//go:build !windows

package backup

import "os"

// defaultSyncDir fsyncs dir, so that a rename inside it — CreateFile promoting
// <id>.tar.gz.part to <id>.tar.gz — is on disk and not only in the journal's
// memory. The fsync of the file itself makes its bytes durable; only this makes
// its new name durable.
func defaultSyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
