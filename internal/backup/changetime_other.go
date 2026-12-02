//go:build !linux

package backup

import "io/fs"

// changeTime is 0 off Linux: the fingerprint falls back to size and mtime
// (dev boxes only — every node runs Linux).
func changeTime(fs.FileInfo) int64 { return 0 }
