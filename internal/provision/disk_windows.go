//go:build windows

package provision

// FreeDiskMB is a dev stub on Windows (prod is Linux). Returns a large value so
// the disk-admission gate never fires locally.
func FreeDiskMB(_ string) (int64, error) {
	return 1 << 40, nil // ~1 PB
}

// TotalDiskMB is a dev stub on Windows (prod is Linux). Returns a large value.
func TotalDiskMB(_ string) (int64, error) {
	return 1 << 40, nil // ~1 PB
}
