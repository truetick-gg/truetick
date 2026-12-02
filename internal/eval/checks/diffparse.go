package checks

import "strings"

// FileDiff is one file's change extracted from a unified git diff.
type FileDiff struct {
	Path    string
	Deleted bool
	Added   []string // added content lines, without the leading '+'
	Removed []string // removed content lines, without the leading '-'
}

// ParseUnifiedDiff parses `git diff` output into per-file added/removed lines.
// It is line-oriented and tolerant: headers are skipped, hunk bodies collected.
func ParseUnifiedDiff(diff string) []FileDiff {
	var out []FileDiff
	var cur *FileDiff
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flush()
			cur = &FileDiff{}
			// b-side path: "diff --git a/<p> b/<p>"
			if i := strings.Index(line, " b/"); i >= 0 {
				cur.Path = line[i+3:]
			}
		case cur == nil:
			// preamble before first file; ignore
		case strings.HasPrefix(line, "deleted file mode"):
			cur.Deleted = true
		case strings.HasPrefix(line, "+++ /dev/null"):
			cur.Deleted = true
		case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "),
			strings.HasPrefix(line, "index "), strings.HasPrefix(line, "@@"),
			strings.HasPrefix(line, "new file mode"), strings.HasPrefix(line, "rename "),
			strings.HasPrefix(line, "similarity "), strings.HasPrefix(line, "old mode"),
			strings.HasPrefix(line, "new mode"):
			// metadata, skip
		case strings.HasPrefix(line, "+"):
			cur.Added = append(cur.Added, line[1:])
		case strings.HasPrefix(line, "-"):
			cur.Removed = append(cur.Removed, line[1:])
		default:
			// context line (" ...") or blank; ignore
		}
	}
	flush()
	return out
}
