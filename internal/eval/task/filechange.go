// Package task models the change under verification (the Candidate) and the
// git plumbing that materializes it into an isolated worktree.
package task

import "strings"

// FileChange is one entry from `git diff --name-status`.
type FileChange struct {
	Path   string
	Status string // A, M, D, R, C
}

// ParseNameStatus parses `git diff --name-status` output. For renames/copies
// (R100, C75) it keeps the destination path and normalizes the status to the
// first letter (R or C).
func ParseNameStatus(out string) []FileChange {
	var changes []FileChange
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 2 || fields[0] == "" {
			continue
		}
		status := fields[0][:1] // R100 -> R, C75 -> C
		path := fields[len(fields)-1]
		changes = append(changes, FileChange{Path: path, Status: status})
	}
	return changes
}
