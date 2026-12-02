package provision

import (
	"errors"
	"strings"
)

// ErrBadUploadName is returned when an uploaded filename isn't a safe single
// path component.
var ErrBadUploadName = errors.New("invalid upload filename")

// SanitizeUploadName validates name as a single path component of ANY type
// (no extension requirement, unlike SanitizeJarName) with no separators,
// traversal, or NUL, and a bounded length. The returned name is safe to join
// onto the browser's current folder; files.WriteStream re-validates the full
// path under the OS jail as defense-in-depth.
func SanitizeUploadName(name string) (string, error) {
	if name == "" || len(name) > 255 {
		return "", ErrBadUploadName
	}
	if strings.ContainsAny(name, `/\`+"\x00") {
		return "", ErrBadUploadName
	}
	if name == "." || name == ".." {
		return "", ErrBadUploadName
	}
	return name, nil
}
