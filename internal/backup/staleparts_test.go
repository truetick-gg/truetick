package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeAged creates path (and its directory) holding a few bytes, last written
// age before now.
func writeAged(t *testing.T, path string, now time.Time, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("tar bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// A process that dies mid-tar (a deploy recreating the control container, an
// agent OOM) leaves <backupRoot>/<server>/<id>.tar.gz.part behind: CreateFile
// removes it only on an orderly error. Nothing else ever deletes it, and it
// can be several GB. RemoveStaleParts deletes exactly those leftovers: a
// .tar.gz.part one level under backupRoot that nothing has written to for
// olderThan. A tar in progress keeps writing, so its .part is never that old.
func TestRemoveStalePartsDeletesOnlyDeadPartials(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	dead := filepath.Join(root, "s1", "dead.tar.gz.part")
	deadToo := filepath.Join(root, "s2", "dead.tar.gz.part")
	writeAged(t, dead, now, 2*time.Hour)
	writeAged(t, deadToo, now, 30*time.Hour)
	keep := map[string]string{
		"a tar still being written":          filepath.Join(root, "s1", "live.tar.gz.part"),
		"a finished archive":                 filepath.Join(root, "s1", "done.tar.gz"),
		"moveFile's sibling temp":            filepath.Join(root, "s1", "done.tar.gz.copy-123"),
		"a .part outside any server dir":     filepath.Join(root, "stray.tar.gz.part"),
		"a .part below a server dir's level": filepath.Join(root, "s1", "nested", "deep.tar.gz.part"),
	}
	for what, path := range keep {
		age := 2 * time.Hour
		if what == "a tar still being written" {
			age = time.Minute
		}
		writeAged(t, path, now, age)
	}
	// A directory that happens to carry the suffix is not a partial archive.
	dirWithSuffix := filepath.Join(root, "s2", "odd.tar.gz.part")
	if err := os.MkdirAll(dirWithSuffix, 0o755); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(dirWithSuffix, old, old); err != nil {
		t.Fatal(err)
	}

	n, err := RemoveStaleParts(root, time.Hour, now)
	if err != nil {
		t.Fatalf("RemoveStaleParts: %v", err)
	}
	if n != 2 {
		t.Errorf("removed %d files, want 2", n)
	}
	for _, path := range []string{dead, deadToo} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s survived (stat err %v): a partial archive nothing has written to for over an hour is dead", path, err)
		}
	}
	for what, path := range keep {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s (%s) was touched: %v", what, path, err)
		}
	}
	if fi, err := os.Stat(dirWithSuffix); err != nil || !fi.IsDir() {
		t.Errorf("the directory named like a partial archive was touched: %v", err)
	}
}

// A node that has never taken a backup has no backupRoot yet. That is not an
// error.
func TestRemoveStalePartsMissingRoot(t *testing.T) {
	n, err := RemoveStaleParts(filepath.Join(t.TempDir(), "never-created"), time.Hour, time.Now())
	if err != nil || n != 0 {
		t.Fatalf("RemoveStaleParts on a missing root = %d, %v; want 0, nil", n, err)
	}
}
