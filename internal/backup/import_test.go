package backup

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func newImportManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dataRoot, backupRoot := t.TempDir(), t.TempDir()
	ms := &memStore{rows: map[string]Backup{}}
	return New(dataRoot, backupRoot, ms, 5), dataRoot
}

// seedOldWorld puts pre-existing content into <dataRoot>/s1 that a successful
// import must wipe (restore semantics) — and a FAILED import must preserve
// (staging-then-swap semantics).
func seedOldWorld(t *testing.T, dataRoot string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataRoot, "s1", "old.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// assertOldWorldSurvives verifies the pre-import /data content is intact after
// a failed import, and that no staging dir was left behind.
func assertOldWorldSurvives(t *testing.T, dataRoot string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dataRoot, "s1", "old.txt"))
	if err != nil || string(got) != "old" {
		t.Fatalf("original world content lost after failed import: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1.import")); err == nil {
		t.Fatal("staging dir left behind after failed import")
	}
}

func writeTarGzArchive(t *testing.T, dest string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	// dirs first so files land under existing dirs regardless of map order
	for name := range entries {
		if strings.HasSuffix(name, "/") {
			_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755})
		}
	}
	for name, body := range entries {
		if strings.HasSuffix(name, "/") {
			continue
		}
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
}

func writeZipArchive(t *testing.T, dest string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
}

// orderedEntry is one entry for writeTarGzArchiveOrdered/writeZipArchiveOrdered.
type orderedEntry struct {
	name  string
	isDir bool
	body  string
}

// writeTarGzArchiveOrdered is writeTarGzArchive's order-preserving twin.
// writeTarGzArchive always emits directory headers before file headers
// regardless of map order — convenient for most fixtures, but it makes it
// impossible to construct an archive where a FILE entry is processed before
// a DIRECTORY header of the same name, which is exactly the shape review
// round 3's ImportArchive regression test needs (a lone map can't express
// that order either, since map iteration is unspecified). Entries land in
// the archive in exactly the given slice order.
func writeTarGzArchiveOrdered(t *testing.T, dest string, entries []orderedEntry) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if e.isDir {
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: e.name, Mode: 0o755}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
}

// writeZipArchiveOrdered is writeZipArchive's order-preserving twin — same
// rationale as writeTarGzArchiveOrdered's.
func writeZipArchiveOrdered(t *testing.T, dest string, entries []orderedEntry) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for _, e := range entries {
		name := e.name
		if e.isDir && !strings.HasSuffix(name, "/") {
			name += "/"
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if !e.isDir {
			if _, err := w.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestImportArchiveTarGzWipesAndExtracts(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "world.tar.gz")
	writeTarGzArchive(t, arch, map[string]string{
		"world/":            "",
		"world/level.dat":   "LEVEL",
		"server.properties": "motd=imported",
	})

	if err := m.ImportArchive(context.Background(), "s1", arch); err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1", "old.txt")); err == nil {
		t.Fatal("old content survived import (wipe semantics violated)")
	}
	got, err := os.ReadFile(filepath.Join(dataRoot, "s1", "world", "level.dat"))
	if err != nil || string(got) != "LEVEL" {
		t.Fatalf("world/level.dat = %q, %v", got, err)
	}
	got, _ = os.ReadFile(filepath.Join(dataRoot, "s1", "server.properties"))
	if string(got) != "motd=imported" {
		t.Fatalf("server.properties = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1.import")); err == nil {
		t.Fatal("staging dir left behind after successful import")
	}
}

func TestImportArchiveZipWipesAndExtracts(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "world.zip")
	writeZipArchive(t, arch, map[string]string{
		"world/":            "",
		"world/level.dat":   "LEVEL",
		"server.properties": "motd=imported",
	})

	if err := m.ImportArchive(context.Background(), "s1", arch); err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1", "old.txt")); err == nil {
		t.Fatal("old content survived import (wipe semantics violated)")
	}
	got, err := os.ReadFile(filepath.Join(dataRoot, "s1", "world", "level.dat"))
	if err != nil || string(got) != "LEVEL" {
		t.Fatalf("world/level.dat = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1.import")); err == nil {
		t.Fatal("staging dir left behind after successful import")
	}
}

// Review round 3, Important: round 2 replaced this branch's
// os.MkdirAll(target, 0o755) — which Stats first and refuses when a
// NON-directory already occupies the name — with a bare os.Mkdir plus a
// blanket os.IsExist tolerance, which cannot tell "exists as a directory"
// (benign merge) from "exists as a FILE" (a self-contradictory archive):
// os.Mkdir's EEXIST means exactly the same thing for both. That let this
// exact archive shape — a file and a directory sharing one name — start
// succeeding (and swap into /data) where it used to fail before extraction
// ever finished. writeTarGzArchive/writeZipArchive both force directory
// headers before file headers regardless of map order, so this needs the
// order-preserving writers to put the FILE first, matching the mechanism
// review round 3 described.
func TestImportArchiveRejectsAFileThenADirectoryAtTheSamePath(t *testing.T) {
	cases := []struct {
		name  string
		write func(t *testing.T, dest string, entries []orderedEntry)
	}{
		{"tar.gz", writeTarGzArchiveOrdered},
		{"zip", writeZipArchiveOrdered},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, dataRoot := newImportManager(t)
			seedOldWorld(t, dataRoot)
			arch := filepath.Join(t.TempDir(), "bad-archive")
			// A tar/zip writer can legally put a regular file entry named "a"
			// BEFORE a directory entry also named "a/" — the archive format
			// does not forbid the contradiction; only the extractor can catch it.
			tc.write(t, arch, []orderedEntry{
				{name: "a", body: "file"},
				{name: "a/", isDir: true},
			})

			err := m.ImportArchive(context.Background(), "s1", arch)
			if err == nil {
				t.Fatal("want an error — \"a\" cannot be both a file and a directory")
			}
			assertOldWorldSurvives(t, dataRoot)
		})
	}
}

func TestImportArchiveRejectsZipSlip(t *testing.T) {
	cases := []struct {
		name  string
		write func(t *testing.T, dest string, entries map[string]string)
	}{
		{"tar.gz", writeTarGzArchive},
		{"zip", writeZipArchive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, dataRoot := newImportManager(t)
			seedOldWorld(t, dataRoot)
			arch := filepath.Join(t.TempDir(), "evil-archive")
			tc.write(t, arch, map[string]string{"../escape.txt": "pwned"})

			err := m.ImportArchive(context.Background(), "s1", arch)
			if err == nil {
				t.Fatal("expected zip-slip entry to be rejected")
			}
			if !errors.Is(err, ErrBadArchive) {
				t.Fatalf("got %v, want ErrBadArchive", err)
			}
			// "../escape.txt" would land in dataRoot — with staging the jail base
			// is <dataRoot>/s1.import, so the escape would land in dataRoot too.
			if _, statErr := os.Stat(filepath.Join(dataRoot, "escape.txt")); statErr == nil {
				t.Fatal("zip-slip escaped the data dir!")
			}
			assertOldWorldSurvives(t, dataRoot)
		})
	}
}

func TestImportArchiveRejectsSymlinkTarEntry(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "symlink.tar.gz")
	writeSymlinkTar(t, arch) // helper from backup_test.go: entry "link" -> /etc/passwd

	err := m.ImportArchive(context.Background(), "s1", arch)
	if err == nil {
		t.Fatal("expected symlink tar entry to be rejected")
	}
	if !errors.Is(err, ErrBadArchive) {
		t.Fatalf("got %v, want ErrBadArchive", err)
	}
	if _, statErr := os.Lstat(filepath.Join(dataRoot, "s1", "link")); statErr == nil {
		t.Fatal("symlink entry was materialized in the data dir!")
	}
	assertOldWorldSurvives(t, dataRoot)
}

func TestImportArchiveRejectsSymlinkZipEntry(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "symlink.zip")
	f, err := os.Create(arch)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	fh := &zip.FileHeader{Name: "link"}
	fh.SetMode(os.ModeSymlink | 0o777)
	w, err := zw.CreateHeader(fh)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("/etc/passwd"))
	_ = zw.Close()
	_ = f.Close()

	err = m.ImportArchive(context.Background(), "s1", arch)
	if err == nil {
		t.Fatal("expected symlink zip entry to be rejected")
	}
	if !errors.Is(err, ErrBadArchive) {
		t.Fatalf("got %v, want ErrBadArchive", err)
	}
	if _, statErr := os.Lstat(filepath.Join(dataRoot, "s1", "link")); statErr == nil {
		t.Fatal("symlink entry was materialized in the data dir!")
	}
	assertOldWorldSurvives(t, dataRoot)
}

func TestImportArchiveEnforcesDecompressionCap(t *testing.T) {
	big := strings.Repeat("A", 100) // 100 bytes decompressed > 8-byte cap
	cases := []struct {
		name  string
		write func(t *testing.T, dest string, entries map[string]string)
	}{
		{"tar.gz", writeTarGzArchive},
		{"zip", writeZipArchive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, dataRoot := newImportManager(t)
			m.extractCap = 8 // injectable tiny cap
			seedOldWorld(t, dataRoot)
			arch := filepath.Join(t.TempDir(), "bomb-archive")
			tc.write(t, arch, map[string]string{"big.bin": big})

			err := m.ImportArchive(context.Background(), "s1", arch)
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("got %v, want ErrTooLarge", err)
			}
			assertOldWorldSurvives(t, dataRoot)
		})
	}
}

// TestImportArchiveEnforcesEntryCap: an archive may stay under the byte cap yet
// carry millions of tiny/empty entries — an inode-exhaustion bomb on the shared
// data volume (cross-tenant). The entry-count cap rejects it (M-9).
func TestImportArchiveEnforcesEntryCap(t *testing.T) {
	cases := []struct {
		name  string
		write func(t *testing.T, dest string, entries map[string]string)
	}{
		{"tar.gz", writeTarGzArchive},
		{"zip", writeZipArchive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, dataRoot := newImportManager(t)
			m.maxEntries = 2 // injectable tiny cap
			seedOldWorld(t, dataRoot)
			arch := filepath.Join(t.TempDir(), "many-entries")
			tc.write(t, arch, map[string]string{"a.txt": "x", "b.txt": "y", "c.txt": "z"}) // 3 > 2
			err := m.ImportArchive(context.Background(), "s1", arch)
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("got %v, want ErrTooLarge (entry cap)", err)
			}
			assertOldWorldSurvives(t, dataRoot)
		})
	}
}

func TestImportArchiveRejectsUnknownFormat(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	arch := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(arch, []byte("this is not an archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := m.ImportArchive(context.Background(), "s1", arch)
	if err == nil || !strings.Contains(err.Error(), "unsupported archive format") {
		t.Fatalf("got %v, want unsupported-format error", err)
	}
	if !errors.Is(err, ErrBadArchive) {
		t.Fatalf("got %v, want ErrBadArchive", err)
	}
	assertOldWorldSurvives(t, dataRoot)
}

// TestImportArchiveTruncatedTarGzPreservesData: a tar.gz cut off mid-stream
// (the upload-interrupted case) must fail without touching the live world.
func TestImportArchiveTruncatedTarGzPreservesData(t *testing.T) {
	m, dataRoot := newImportManager(t)
	seedOldWorld(t, dataRoot)
	full := filepath.Join(t.TempDir(), "world.tar.gz")
	writeTarGzArchive(t, full, map[string]string{"world/": "", "world/level.dat": strings.Repeat("L", 4096)})
	raw, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(t.TempDir(), "truncated.tar.gz")
	if err := os.WriteFile(arch, raw[:len(raw)/2], 0o644); err != nil {
		t.Fatal(err)
	}

	impErr := m.ImportArchive(context.Background(), "s1", arch)
	if impErr == nil {
		t.Fatal("expected truncated archive to fail")
	}
	if !errors.Is(impErr, ErrBadArchive) {
		t.Fatalf("got %v, want ErrBadArchive (truncated stream is client-attributable)", impErr)
	}
	assertOldWorldSurvives(t, dataRoot)
}

// TestImportBackupArchivePlacesArchiveAtCanonicalPath verifies the node-move
// path (ImportBackupArchive) places the streamed-in archive at exactly the
// path resolvePath already uses for CreateFile-written backups
// (<backupRoot>/<serverID>/<backupID>.tar.gz), and removes the spool source —
// otherwise a moved server's backups DB rows (which carry that same path
// convention) would have nothing on the new node's disk to restore from.
func TestImportBackupArchivePlacesArchiveAtCanonicalPath(t *testing.T) {
	m, _ := newImportManager(t)
	src := filepath.Join(t.TempDir(), "spool.tar.gz")
	if err := os.WriteFile(src, []byte("archive-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.ImportBackupArchive(context.Background(), "s1", "bk1", src); err != nil {
		t.Fatalf("ImportBackupArchive: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(m.backupRoot, "s1", "bk1.tar.gz"))
	if err != nil {
		t.Fatalf("archive not placed at canonical path: %v", err)
	}
	if string(got) != "archive-bytes" {
		t.Fatalf("content = %q, want archive-bytes", got)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("spool src should have been moved away, stat err = %v", err)
	}
}

// TestImportBackupArchiveFallsBackToCopyOnCrossDeviceRename covers moveFile's
// fallback: the spool dir (n.tmpDir, under dataRoot) and backupRoot are
// independently configured (config.prod.example.yaml) and are not guaranteed
// to share a filesystem, so a plain os.Rename can fail with EXDEV. This forces
// that failure deterministically via the Manager.rename injection point (a
// per-instance field, like removeAll — NOT a package var, so this test is
// safe under t.Parallel() and doesn't leak state to other tests) — a real
// cross-volume rename is hard to trigger portably in a test environment — and
// asserts the archive still lands intact via the copy+same-dir-rename fallback.
func TestImportBackupArchiveFallsBackToCopyOnCrossDeviceRename(t *testing.T) {
	m, _ := newImportManager(t)
	src := filepath.Join(t.TempDir(), "spool.tar.gz")
	want := "cross-device-archive-bytes"
	if err := os.WriteFile(src, []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}

	directRenameCalls := 0
	m.rename = func(oldpath, newpath string) error {
		if oldpath == src {
			directRenameCalls++
			// Simulate the direct src->dest rename crossing a filesystem
			// boundary; a real cross-volume os.Rename would fail the same way.
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EXDEV}
		}
		// The fallback's own same-directory rename (sibling temp -> dest)
		// still goes through the real thing.
		return os.Rename(oldpath, newpath)
	}

	if err := m.ImportBackupArchive(context.Background(), "s1", "bk1", src); err != nil {
		t.Fatalf("ImportBackupArchive: %v", err)
	}
	if directRenameCalls == 0 {
		t.Fatal("m.rename was never called for src->dest — test isn't exercising the fallback")
	}
	got, err := os.ReadFile(filepath.Join(m.backupRoot, "s1", "bk1.tar.gz"))
	if err != nil {
		t.Fatalf("archive not placed at canonical path: %v", err)
	}
	if string(got) != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("spool src should have been removed after the copy fallback, stat err = %v", err)
	}
}

// TestImportBackupArchiveRejectsPathTraversalServerID verifies ImportBackupArchive
// refuses a serverID that would escape backupRoot when joined into a path —
// e.g. a compromised or buggy peer node sending "../../etc" as the serverID on
// an ImportBackup stream. This is a WRITE path (unlike Open/Restore/Delete,
// which trust an already-scoped serverID from the api layer), so the check
// lives here rather than upstream only.
func TestImportBackupArchiveRejectsPathTraversalServerID(t *testing.T) {
	m, _ := newImportManager(t)
	src := filepath.Join(t.TempDir(), "spool.tar.gz")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name             string
		serverID, backup string
	}{
		{"dotdot serverID", "../escaped", "bk1"},
		{"dotdot backupID", "s1", "../escaped"},
		{"forward slash serverID", "a/b", "bk1"},
		{"backslash serverID", `a\b`, "bk1"},
		{"absolute serverID", string(filepath.Separator) + "etc", "bk1"},
		{"bare dotdot serverID", "..", "bk1"},
		{"bare dot serverID", ".", "bk1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := m.ImportBackupArchive(context.Background(), tc.serverID, tc.backup, src)
			if err == nil {
				t.Fatalf("ImportBackupArchive(%q, %q): expected error, got nil", tc.serverID, tc.backup)
			}
			if !errors.Is(err, ErrInvalidID) {
				t.Fatalf("ImportBackupArchive(%q, %q): got %v, want ErrInvalidID", tc.serverID, tc.backup, err)
			}
		})
	}
	// The spool source must still exist — a rejected ID must not consume it,
	// and nothing must have been written under backupRoot.
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("spool src should survive a rejected import, stat err = %v", err)
	}
	entries, err := os.ReadDir(m.backupRoot)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir(backupRoot): %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("backupRoot should be empty after only rejected imports, got %d entries", len(entries))
	}
}

// TestImportArchiveRejectsPathTraversalServerID (Task 3b) verifies
// ImportArchive validates serverID the same way ImportBackupArchive already
// does, BEFORE it ever computes dst/staging or calls os.RemoveAll. serverID
// arrives off the wire via NodeServer.ImportServerData, checked upstream only
// for non-emptiness — a serverID like "../victim" resolves
// filepath.Join(dataRoot, serverID) OUTSIDE dataRoot entirely, and the
// unvalidated version of this function calls os.RemoveAll(dst+".import") on
// exactly that computed path, deleting whatever real directory happens to
// sit there.
//
// The archive itself is a REAL valid tar.gz (not a missing/garbage file): the
// vulnerable code path only reaches os.RemoveAll after the archive
// open+magic-byte check succeeds, so a fake path would let the test pass for
// the wrong reason (archive-not-found) without proving anything about the
// serverID validation gap.
func TestImportArchiveRejectsPathTraversalServerID(t *testing.T) {
	dir := t.TempDir()
	dataRoot := filepath.Join(dir, "data")
	backupRoot := filepath.Join(dir, "backups")
	ms := &memStore{rows: map[string]Backup{}}
	m := New(dataRoot, backupRoot, ms, 5)
	if err := os.MkdirAll(dataRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// victim sits exactly where filepath.Join(dataRoot, "../victim") resolves
	// to: dataRoot's parent, i.e. dir/victim.
	victim := filepath.Join(dir, "victim")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	victimFile := filepath.Join(victim, "important.txt")
	if err := os.WriteFile(victimFile, []byte("do not delete"), 0o644); err != nil {
		t.Fatal(err)
	}

	arch := filepath.Join(t.TempDir(), "world.tar.gz")
	writeTarGzArchive(t, arch, map[string]string{"world/": "", "world/level.dat": "x"})

	cases := []struct {
		name     string
		serverID string
	}{
		{"dotdot escapes to victim", "../victim"},
		{"forward slash", "a/b"},
		{"backslash", `a\b`},
		{"absolute", string(filepath.Separator) + "etc"},
		{"bare dotdot", ".."},
		{"bare dot", "."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := m.ImportArchive(context.Background(), tc.serverID, arch)
			if err == nil {
				t.Fatalf("ImportArchive(%q): expected error, got nil", tc.serverID)
			}
			if !errors.Is(err, ErrInvalidID) {
				t.Fatalf("ImportArchive(%q): got %v, want ErrInvalidID", tc.serverID, err)
			}
		})
	}

	// The critical assertion: nothing outside dataRoot was touched, even
	// though every case above named exactly the path leading to it.
	got, err := os.ReadFile(victimFile)
	if err != nil {
		t.Fatalf("victim file should survive untouched, read err = %v", err)
	}
	if string(got) != "do not delete" {
		t.Fatalf("victim file content changed: got %q", got)
	}
}

// TestMoveFileFsyncsBeforeRename is the whole-branch review's MINOR fsync
// finding. moveFile's cross-device fallback copies the archive into a sibling
// temp file and renames it into place. Without an fsync between the two, a
// crash (or host power loss) after the rename can leave a ZERO-LENGTH file at
// the canonical path of a real customer backup — the rename is durable, the
// data is not — while the central backups row still lists it. That is the
// same "a row whose bytes are gone" shape this codebase has already had once.
//
// fsync is not observable from a unit test, so the durability step is asserted
// through the same per-instance injection point convention m.rename/m.removeAll
// already use: it must run, and it must run BEFORE the sibling rename.
func TestMoveFileFsyncsBeforeRename(t *testing.T) {
	m, _ := newImportManager(t)
	src := filepath.Join(t.TempDir(), "spool.tar.gz")
	want := "durable-archive-bytes"
	if err := os.WriteFile(src, []byte(want), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(m.backupRoot, "s1", "bk1.tar.gz")

	synced := 0
	m.syncFile = func(f *os.File) error {
		synced++
		// Ordering, asserted against the filesystem rather than a call log:
		// the sibling rename into place is a real os.Rename (deliberately not
		// m.rename — it never crosses the boundary that made the first one
		// fail), so "dest does not exist yet" is what "before the rename"
		// means here.
		if _, err := os.Stat(dest); err == nil {
			t.Error("fsync ran AFTER the archive was renamed into place — the crash window this closes is still open")
		}
		if !strings.Contains(filepath.Base(f.Name()), ".copy-") {
			t.Errorf("fsync must target the sibling temp copy, got %q", f.Name())
		}
		return f.Sync()
	}
	m.rename = func(oldpath, newpath string) error {
		if oldpath == src {
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EXDEV}
		}
		return os.Rename(oldpath, newpath)
	}

	if err := m.ImportBackupArchive(context.Background(), "s1", "bk1", src); err != nil {
		t.Fatalf("ImportBackupArchive: %v", err)
	}
	if synced != 1 {
		t.Fatalf("the copy must be fsynced exactly once before the rename, got %d calls", synced)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != want {
		t.Fatalf("archive content = %q (err %v), want %q", got, err, want)
	}
}

// TestImportNodeArchiveIsExemptFromTheUserUploadCaps pins the split the
// 2026-09-20 migration failure exposed: ImportArchive's byte/entry caps are a
// zip-bomb defence for an UNTRUSTED customer upload, but a server move streams
// an archive one of OUR OWN nodes just made from a live /data, and it went
// through the same capped path. A 4.8 GB server therefore could not move at
// all — the node-side spool was widened to 20 GiB for exactly this transfer
// (clustersvc.nodeTransferCap) while the extraction underneath stayed at the
// 2 GiB upload cap, so the widened spool was dead above 2 GiB.
//
// The archive here breaks BOTH user caps at once (100 bytes > 8-byte cap, 3
// entries > 2-entry cap), and the assertions run in pairs: the user path must
// still refuse it, the node path must take it. Dropping either half would let
// a "fix" that simply raised the upload cap pass.
func TestImportNodeArchiveIsExemptFromTheUserUploadCaps(t *testing.T) {
	big := strings.Repeat("A", 100)
	cases := []struct {
		name  string
		write func(t *testing.T, dest string, entries map[string]string)
	}{
		{"tar.gz", writeTarGzArchive},
		{"zip", writeZipArchive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			arch := filepath.Join(t.TempDir(), "move-archive")
			tc.write(t, arch, map[string]string{"big.bin": big, "b.txt": "y", "c.txt": "z"})

			// User path: still capped.
			mUser, userRoot := newImportManager(t)
			mUser.extractCap, mUser.maxEntries = 8, 2
			seedOldWorld(t, userRoot)
			if err := mUser.ImportArchive(context.Background(), "s1", arch); !errors.Is(err, ErrTooLarge) {
				t.Fatalf("ImportArchive: got %v, want ErrTooLarge — the upload cap must stay", err)
			}
			assertOldWorldSurvives(t, userRoot)

			// Node path: exempt from those same caps.
			mNode, nodeRoot := newImportManager(t)
			mNode.extractCap, mNode.maxEntries = 8, 2
			seedOldWorld(t, nodeRoot)
			if err := mNode.ImportNodeArchive(context.Background(), "s1", arch); err != nil {
				t.Fatalf("ImportNodeArchive: %v", err)
			}
			got, err := os.ReadFile(filepath.Join(nodeRoot, "s1", "big.bin"))
			if err != nil {
				t.Fatalf("read imported file: %v", err)
			}
			if string(got) != big {
				t.Fatalf("imported %d bytes, want %d", len(got), len(big))
			}
			if _, err := os.Stat(filepath.Join(nodeRoot, "s1", "old.txt")); !os.IsNotExist(err) {
				t.Fatalf("old world survived a SUCCESSFUL import: %v", err)
			}
		})
	}
}
