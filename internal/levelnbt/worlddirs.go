package levelnbt

import "strings"

// dimensionSuffixes are the directory suffixes the server appends to
// level-name for the two non-overworld dimensions.
var dimensionSuffixes = []string{"_nether", "_the_end"}

// WorldDirs returns every directory that makes up the world named level:
// the overworld plus its nether and end. Returns nil for an empty name —
// callers default level-name to "world" before calling, and a bare "_nether"
// would name a directory nobody asked for.
//
// This is the single source of truth for "which directories are this world".
// It exists because open-coding the set produced two data-loss bugs (audit
// 2026-08-27): ResetWorld hardcoded the "world" family and so wiped an
// unrelated directory while leaving the active world alone, and
// DeleteServerWorld removed only the base name, leaving the dimensions to
// reappear as separate worlds that still consumed quota.
func WorldDirs(level string) []string {
	if level == "" {
		return nil
	}
	out := make([]string, 0, len(dimensionSuffixes)+1)
	out = append(out, level)
	for _, s := range dimensionSuffixes {
		out = append(out, level+s)
	}
	return out
}

// DimensionBase reports the world a dimension directory belongs to:
// "smp_nether" → ("smp", true). The overworld itself returns ("", false), and
// so does a bare suffix, which has no base.
func DimensionBase(name string) (string, bool) {
	for _, suffix := range dimensionSuffixes {
		if base, ok := strings.CutSuffix(name, suffix); ok && base != "" {
			return base, true
		}
	}
	return "", false
}
