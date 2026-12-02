//go:build windows

package backup

// defaultSyncDir: Windows has no directory fsync — FlushFileBuffers on a handle
// os.Open returns for a directory fails with "Access is denied" — and NTFS
// journals the rename itself. A no-op keeps the dev box working; prod is Linux
// (see syncdir_unix.go).
func defaultSyncDir(string) error { return nil }
