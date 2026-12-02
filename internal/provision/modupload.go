package provision

import (
	"errors"
	"strings"
)

// ErrBadJarName is returned when an uploaded filename isn't a safe single-
// component .jar name.
var ErrBadJarName = errors.New("invalid jar filename")

// ModUploadDir maps a server TYPE to the data-dir subfolder a user jar belongs
// in: plugins/ for servers that load plugins from the plugins/ directory
// (Paper, Purpur, Velocity), mods/ for the mod loaders.
// ok=false means the type can't load a user jar (Vanilla, unknown) — the caller
// rejects the upload with an honest message.
func ModUploadDir(serverType string) (string, bool) {
	switch strings.ToUpper(serverType) {
	case "PAPER", "PURPUR", "VELOCITY":
		return "plugins", true
	case "FABRIC", "FORGE", "NEOFORGE":
		return "mods", true
	default:
		return "", false
	}
}

// SanitizeJarName validates name as a single path component ending in .jar
// (case-insensitive) with no separators, traversal, or NUL, and a bounded
// length. The returned name is safe to join onto a fixed dir; files.WriteStream
// re-validates the full path under the OS jail as defense-in-depth.
func SanitizeJarName(name string) (string, error) {
	if name == "" || len(name) > 200 {
		return "", ErrBadJarName
	}
	if strings.ContainsAny(name, `/\`+"\x00") {
		return "", ErrBadJarName
	}
	if name == "." || name == ".." {
		return "", ErrBadJarName
	}
	if !strings.HasSuffix(strings.ToLower(name), ".jar") {
		return "", ErrBadJarName
	}
	return name, nil
}
