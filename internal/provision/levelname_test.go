package provision

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadLevelNameReadsFreshFromDisk: the diagnose probe (Task 8b) MUST read
// level-name off THIS box's actual server.properties, not a possibly-stale
// spec copy — same requirement ResetWorld already follows (provision.go:513)
// and the same file transfers.go/hardcore.go read for their own reasons.
func TestReadLevelNameReadsFreshFromDisk(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "s1")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	props := "#Minecraft server properties\nmotd=hi\nlevel-name=smp\nonline-mode=false\n"
	if err := os.WriteFile(filepath.Join(dataDir, "server.properties"), []byte(props), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := ReadLevelName(dataDir)
	if err != nil {
		t.Fatalf("ReadLevelName: %v", err)
	}
	if got != "smp" {
		t.Fatalf("ReadLevelName = %q, want %q", got, "smp")
	}
}

// TestReadLevelNameMissingFileReturnsEmpty: no server.properties on this box
// (e.g. never started here) must come back as "" with a nil error — NOT an
// error, and NEVER a guessed default like "world". The caller (diagnose's
// ContentProbe) treats "" as its own honest refusal to guess a target.
func TestReadLevelNameMissingFileReturnsEmpty(t *testing.T) {
	dir := t.TempDir()
	got, err := ReadLevelName(filepath.Join(dir, "s1"))
	if err != nil {
		t.Fatalf("ReadLevelName: %v", err)
	}
	if got != "" {
		t.Fatalf("ReadLevelName = %q, want \"\" for a missing file", got)
	}
}

// TestReadLevelNameNoKeyReturnsEmpty: a server.properties that exists but
// carries no level-name line (stripped, corrupted, or a core that never
// writes one) must also come back as "" — not a guessed "world", and not an
// error either, since the file itself was readable.
func TestReadLevelNameNoKeyReturnsEmpty(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "s1")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "server.properties"), []byte("motd=hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := ReadLevelName(dataDir)
	if err != nil {
		t.Fatalf("ReadLevelName: %v", err)
	}
	if got != "" {
		t.Fatalf("ReadLevelName = %q, want \"\" when no level-name line is present", got)
	}
}

// TestReadLevelNameIgnoresLeadingWhitespace: real server.properties lines
// are never indented, but a defensive TrimSpace keeps this parser aligned
// with writePropertiesKey's own tolerance (networkconfig.go) rather than
// silently missing a key some other writer indented.
func TestReadLevelNameIgnoresLeadingWhitespace(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "s1")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	props := "motd=hi\n  level-name=summer_spawn\n"
	if err := os.WriteFile(filepath.Join(dataDir, "server.properties"), []byte(props), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := ReadLevelName(dataDir)
	if err != nil {
		t.Fatalf("ReadLevelName: %v", err)
	}
	if got != "summer_spawn" {
		t.Fatalf("ReadLevelName = %q, want %q", got, "summer_spawn")
	}
}
