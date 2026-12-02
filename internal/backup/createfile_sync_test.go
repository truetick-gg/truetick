package backup

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// seedWorld gives CreateFile something real to tar under dataRoot/s1.
func seedWorld(t *testing.T, dataRoot string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "world", "level.dat"), []byte("seed"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readWholeGzip decompresses path to EOF. It fails on a stream whose gzip
// trailer has not been written yet.
func readWholeGzip(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return err
	}
	return zr.Close()
}

// TestCreateFileSyncsBeforeRename is the fsync half of bak-14 (best-hosting
// review, 2026-09-22). CreateFile — the path every backup takes, manual,
// scheduled and nightly — tarred to <id>.tar.gz.part and promoted it by rename
// with no fsync anywhere. A rename is metadata and the journal makes it
// durable quickly; the archive's bytes sit in the page cache until writeback.
// A host crash or power loss right after the promotion can therefore leave a
// zero-length or truncated file under the final name of a backup whose row
// the control plane has already written: a restore point that cannot restore.
// moveFile's copy fallback closed the same window long ago
// (TestMoveFileFsyncsBeforeRename); CreateFile never did.
//
// fsync cannot be observed from a test, so the steps are asserted through the
// Manager's injection points, in order: the complete archive is fsynced while
// it is still the .part, then it is renamed, then the directory is fsynced so
// the new name itself is on disk.
func TestCreateFileSyncsBeforeRename(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	seedWorld(t, dataRoot)
	m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 0)

	var steps []string
	m.syncFile = func(f *os.File) error {
		steps = append(steps, "fsync "+filepath.Base(f.Name()))
		// What is fsynced must be the WHOLE archive: a sync that ran before the
		// gzip trailer was written would make durable a file that still fails
		// to decompress.
		if err := readWholeGzip(f.Name()); err != nil {
			t.Errorf("fsync ran on an incomplete archive: %v", err)
		}
		return f.Sync()
	}
	m.rename = func(oldpath, newpath string) error {
		steps = append(steps, "rename "+filepath.Base(oldpath)+" -> "+filepath.Base(newpath))
		return os.Rename(oldpath, newpath)
	}
	m.syncDir = func(dir string) error {
		steps = append(steps, "fsync dir "+dir)
		return nil
	}

	b, err := m.CreateFile(context.Background(), "s1")
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	final := filepath.Base(b.Path)
	want := []string{
		"fsync " + final + ".part",
		"rename " + final + ".part -> " + final,
		"fsync dir " + filepath.Dir(b.Path),
	}
	if !slices.Equal(steps, want) {
		t.Fatalf("durability steps = %q\nwant %q\n— the archive's bytes must be on disk before it takes its final name, and the directory entry right after", steps, want)
	}
}

// A failed fsync means the bytes may never reach the disk. That is a failed
// backup, not a successful one with a caveat: CreateFile must say so and leave
// nothing behind under either name — a .tar.gz there would be adopted into the
// owner's restore list (AdoptOrphanBackups) as if it were whole.
func TestCreateFileFailsWhenArchiveFsyncFails(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	seedWorld(t, dataRoot)
	m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 0)
	eio := errors.New("input/output error")
	m.syncFile = func(*os.File) error { return eio }

	if _, err := m.CreateFile(context.Background(), "s1"); !errors.Is(err, eio) {
		t.Fatalf("CreateFile err = %v, want the fsync failure (%v)", err, eio)
	}
	entries, err := os.ReadDir(filepath.Join(backupRoot, "s1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("backup dir = %v, want empty — an archive whose fsync failed must not survive under any name", names)
	}
}

// The directory fsync only makes the NEW NAME durable; by then the archive is
// complete, fsynced and in place. Failing the backup there would throw away a
// good archive (and leave it on disk as an orphan) over a filesystem that
// cannot fsync a directory, so it is logged and the backup stands.
func TestCreateFileKeepsArchiveWhenDirFsyncFails(t *testing.T) {
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	seedWorld(t, dataRoot)
	m := New(dataRoot, backupRoot, &memStore{rows: map[string]Backup{}}, 0)
	m.syncDir = func(string) error { return errors.New("invalid argument") }

	b, err := m.CreateFile(context.Background(), "s1")
	if err != nil {
		t.Fatalf("CreateFile: %v, want success — the archive itself is complete and fsynced", err)
	}
	if err := readWholeGzip(b.Path); err != nil {
		t.Fatalf("archive at %s is not a complete gzip stream: %v", b.Path, err)
	}
}
