package provision

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirSizeMB(t *testing.T) {
	tmpDir := t.TempDir()

	// Test 1: Empty directory should return 0 MB, and report as existing.
	mb, exists, err := DirSizeMB(tmpDir)
	if err != nil {
		t.Fatalf("DirSizeMB on empty dir failed: %v", err)
	}
	if mb != 0 {
		t.Fatalf("empty dir: got %d MB, want 0", mb)
	}
	if !exists {
		t.Fatal("empty dir: exists=false, want true (an empty dir is a real 0-byte measurement)")
	}

	// Test 2: Create a file >= 1 MB and check it's counted.
	file1 := filepath.Join(tmpDir, "file1.dat")
	if err := os.WriteFile(file1, make([]byte, 1024*1024), 0o644); err != nil {
		t.Fatalf("failed to create 1 MB file: %v", err)
	}

	mb, exists, err = DirSizeMB(tmpDir)
	if err != nil {
		t.Fatalf("DirSizeMB after 1 MB file failed: %v", err)
	}
	if mb < 1 {
		t.Fatalf("1 MB file: got %d MB, want >= 1", mb)
	}
	if !exists {
		t.Fatal("1 MB file: exists=false, want true")
	}

	// Test 3: Add a subdirectory with another 1 MB file.
	subDir := filepath.Join(tmpDir, "subdir")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatalf("failed to create subdir: %v", err)
	}

	file2 := filepath.Join(subDir, "file2.dat")
	if err := os.WriteFile(file2, make([]byte, 1024*1024), 0o644); err != nil {
		t.Fatalf("failed to create 1 MB file in subdir: %v", err)
	}

	mb, _, err = DirSizeMB(tmpDir)
	if err != nil {
		t.Fatalf("DirSizeMB after adding subdir file failed: %v", err)
	}
	if mb < 2 {
		t.Fatalf("2 MB total: got %d MB, want >= 2", mb)
	}

	// Test 4: Nonexistent path is NOT a measurement — 0 MB with exists=false.
	// The old contract returned a bare (0, nil) here, which the disk-quota sweep
	// could not tell apart from a genuinely empty server, and so wrote as a real
	// usage figure for every server living on another node (2026-07-26).
	mb, exists, err = DirSizeMB(filepath.Join(tmpDir, "nonexistent"))
	if err != nil {
		t.Fatalf("DirSizeMB on nonexistent path returned error: %v, want nil", err)
	}
	if mb != 0 {
		t.Fatalf("nonexistent path: got %d MB, want 0", mb)
	}
	if exists {
		t.Fatal("nonexistent path: exists=true, want false")
	}
}

func TestDirSizeMBNonexistentRoot(t *testing.T) {
	// A completely nonexistent root returns (0, false, nil): no error to log,
	// but no measurement to record either.
	mb, exists, err := DirSizeMB(filepath.Join(t.TempDir(), "nonexistent", "path", "xyz"))
	if err != nil {
		t.Fatalf("DirSizeMB on nonexistent root: got error %v, want nil", err)
	}
	if mb != 0 {
		t.Fatalf("DirSizeMB on nonexistent root: got %d MB, want 0", mb)
	}
	if exists {
		t.Fatal("DirSizeMB on nonexistent root: exists=true, want false")
	}
}
