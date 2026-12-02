//go:build linux

package provision

import "golang.org/x/sys/unix"

// FreeDiskMB returns available space (MB) on the filesystem holding path.
func FreeDiskMB(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize) / (1024 * 1024), nil
}

// TotalDiskMB is the total size (MB) of the filesystem holding path.
func TotalDiskMB(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Blocks) * int64(st.Bsize) / (1024 * 1024), nil
}
