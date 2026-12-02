//go:build unix

package provision

// defaultChownSupported reports whether this OS can change file ownership at
// all: true on unix, where the prod boxes run. See owner_other.go for the
// Windows-dev-box override.
func defaultChownSupported() bool { return true }
