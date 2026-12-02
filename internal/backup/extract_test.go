package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"mchost/internal/files"
)

func newExtractManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dataRoot := t.TempDir()
	m := New(dataRoot, t.TempDir(), nil, 0)
	if err := os.MkdirAll(filepath.Join(dataRoot, "s1", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	return m, dataRoot
}

// Слияние: то, что уже лежит рядом, остаётся; совпавшее имя перезаписывается.
// Это и есть отличие от ImportArchive, который сносит весь /data.
func TestExtractArchiveMergesIntoExistingFolder(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	plugins := filepath.Join(dataRoot, "s1", "plugins")
	if err := os.WriteFile(filepath.Join(plugins, "keep.jar"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugins, "config.yml"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTarGzArchive(t, filepath.Join(plugins, "a.tar.gz"), map[string]string{
		"config.yml":  "new",
		"lang/en.yml": "hello",
	})

	got, err := m.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 1<<20, 100)
	if err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	if got.Files != 2 {
		t.Errorf("Files = %d, want 2", got.Files)
	}
	// Important 4 (Task 2 review, round 2): Dirs and Bytes were never asserted
	// anywhere, though Bytes goes straight into what the customer is told was
	// extracted. lang/ has no header of its own in this archive (it is an
	// implicit ancestor of lang/en.yml), so it is the one directory expected.
	if got.Dirs != 1 {
		t.Errorf("Dirs = %d, want 1 (lang/)", got.Dirs)
	}
	if want := int64(len("new") + len("hello")); got.Bytes != want {
		t.Errorf("Bytes = %d, want %d", got.Bytes, want)
	}
	if b, _ := os.ReadFile(filepath.Join(plugins, "keep.jar")); string(b) != "keep" {
		t.Errorf("сосед снесён: keep.jar = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(plugins, "config.yml")); string(b) != "new" {
		t.Errorf("совпавшее имя не перезаписано: config.yml = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(plugins, "lang", "en.yml")); string(b) != "hello" {
		t.Errorf("вложенная запись не создана: %q", b)
	}
	// Архив остаётся на месте: повторить распаковку можно без повторной
	// заливки, и видно, что распаковывали.
	if _, err := os.Stat(filepath.Join(plugins, "a.tar.gz")); err != nil {
		t.Errorf("архив исчез: %v", err)
	}
}

// Important 3 (Task 2 review, round 2): all three cases below resolve to
// paths that do not exist, so a bare `err == nil -> fail` check would still
// be satisfied if the jail were deleted entirely — os.Stat would return
// ENOENT for the exact same reason. Assert the actual sentinel, and for one
// case put a REAL directory at the would-be escape target so a bypassed jail
// would have somewhere to land, and prove nothing did.
func TestExtractArchiveRefusesPathsOutsideTheJail(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	writeTarGzArchive(t, filepath.Join(dataRoot, "s1", "a.tar.gz"), map[string]string{"x.txt": "x"})

	// Sits exactly where "../escape" (relative to <dataRoot>/s1) would land if
	// the jail let it through.
	escapeDir := filepath.Join(dataRoot, "escape")
	if err := os.MkdirAll(escapeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, archive, dest string }{
		{"dest escapes", "a.tar.gz", "../escape"},
		{"archive escapes", "../../etc/passwd", ""},
		{"absolute dest", "a.tar.gz", "/etc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := m.ExtractArchive(context.Background(), "s1", tc.archive, tc.dest, 1<<20, 100); !errors.Is(err, files.ErrInvalidPath) {
				t.Fatalf("err = %v, want files.ErrInvalidPath", err)
			}
		})
	}

	entries, err := os.ReadDir(escapeDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("escape dir has %d entries, want 0 — the jail was bypassed: %v", len(entries), entries)
	}
}

func TestExtractArchiveRequiresAnExistingDestination(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	writeTarGzArchive(t, filepath.Join(dataRoot, "s1", "a.tar.gz"), map[string]string{"x.txt": "x"})

	_, err := m.ExtractArchive(context.Background(), "s1", "a.tar.gz", "nope", 1<<20, 100)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}

// Каждая созданная запись передаётся владельцу каталога сервера. Без этого
// файлы остаются root-owned: itzg прячет это, чиня владельца маунта на старте,
// а Pumpkin — нет (аудит 2026-08-27).
func TestExtractArchiveChownsWhatItCreated(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	writeTarGzArchive(t, filepath.Join(dataRoot, "s1", "plugins", "a.tar.gz"), map[string]string{"x.txt": "x", "d/y.txt": "y"})

	oldOwner, oldLchown, oldChown := ownerOfPath, lchownRoot, chownPath
	t.Cleanup(func() { ownerOfPath, lchownRoot, chownPath = oldOwner, oldLchown, oldChown })
	ownerOfPath = func(string) (int, int, bool) { return 2613, 2613, true }
	var chowned []string
	lchownRoot = func(_ *os.Root, name string, uid, gid int) error {
		if uid != 2613 || gid != 2613 {
			t.Errorf("chown %s to %d:%d, want 2613:2613", name, uid, gid)
		}
		chowned = append(chowned, filepath.Base(name))
		return nil
	}
	// Residual Critical, review round 3: ExtractArchive must chown through
	// the jail (root.Lchown, root-relative name) and never through chownPath
	// (os.Chown on an absolute path, which follows symlinks). If this fires,
	// the fix regressed.
	chownPath = func(p string, _, _ int) error {
		t.Errorf("chownPath called for %s — ExtractArchive must chown through lchownRoot, not the symlink-following seam", p)
		return nil
	}

	if _, err := m.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 1<<20, 100); err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	// Только созданное — не весь каталог: распаковка в корень /data иначе
	// тянула бы chown-обход всего мира.
	for _, want := range []string{"x.txt", "y.txt", "d"} {
		if !contains(chowned, want) {
			t.Errorf("%s не передан владельцу (chowned=%v)", want, chowned)
		}
	}
	if contains(chowned, "a.tar.gz") {
		t.Errorf("chown задел файл, который распаковка не создавала")
	}
}

// Self-review, Task 2 round 2: TestExtractArchiveChownsWhatItCreated only
// ever drives untargzLimited's TypeReg branch (files, whose ancestors are
// IMPLICIT — mkdirAllReporting/rootMkdirAllReporting). ExtractArchive is the
// only real caller of the jail!=nil path, and nothing in its own suite
// exercised an EXPLICIT directory header (tar.TypeDir) through that jail at
// all — so a bug specific to that branch (the ancestor fix, or the
// jail.root.Mkdir/os.IsExist tolerance) could have hidden behind green tests.
// A lone "a/b/c/" header (no "a/" or "a/b/" headers of their own) forces
// exactly that branch and its rootMkdirAllReporting ancestor walk.
func TestExtractArchiveChownsAncestorsOfAnExplicitDirEntry(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	writeTarGzArchive(t, filepath.Join(dataRoot, "s1", "plugins", "a.tar.gz"), map[string]string{"a/b/c/": ""})

	oldOwner, oldLchown := ownerOfPath, lchownRoot
	t.Cleanup(func() { ownerOfPath, lchownRoot = oldOwner, oldLchown })
	ownerOfPath = func(string) (int, int, bool) { return 2613, 2613, true }
	var chowned []string
	lchownRoot = func(_ *os.Root, name string, _, _ int) error {
		chowned = append(chowned, filepath.Base(name))
		return nil
	}

	got, err := m.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 1<<20, 100)
	if err != nil {
		t.Fatalf("ExtractArchive: %v", err)
	}
	if got.Dirs != 3 {
		t.Errorf("Dirs = %d, want 3 (a, b, c)", got.Dirs)
	}
	for _, want := range []string{"a", "b", "c"} {
		if !contains(chowned, want) {
			t.Errorf("%s не передан владельцу через jail (chowned=%v)", want, chowned)
		}
	}
	if _, err := os.Stat(filepath.Join(dataRoot, "s1", "plugins", "a", "b", "c")); err != nil {
		t.Errorf("a/b/c not created on disk: %v", err)
	}
}

// Important 4 (Task 2 review, round 2): "returns the counts it accumulated
// even on error" is a headline design constraint in the doc comment and
// nothing pinned it — a regression to `return Extracted{}, err` on the error
// path would be invisible to every other test here, since they all expect
// err == nil. Fail the chown on the second entry and require the counters to
// already reflect what was written before the abort.
func TestExtractArchiveReturnsPartialCountsOnFailure(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	writeTarGzArchive(t, filepath.Join(dataRoot, "s1", "plugins", "a.tar.gz"), map[string]string{
		"one.txt": "1",
		"two.txt": "2",
	})

	oldOwner, oldLchown := ownerOfPath, lchownRoot
	t.Cleanup(func() { ownerOfPath, lchownRoot = oldOwner, oldLchown })
	ownerOfPath = func(string) (int, int, bool) { return 2613, 2613, true }
	boom := errors.New("chown refused")
	calls := 0
	lchownRoot = func(_ *os.Root, _ string, _, _ int) error {
		calls++
		if calls == 2 {
			return boom
		}
		return nil
	}

	got, err := m.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 1<<20, 100)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the chown error", err)
	}
	if got.Files < 1 {
		t.Errorf("Files = %d, want at least 1 — extraction writes in place, so a mid-way "+
			"failure must still report what was already done, not Extracted{}", got.Files)
	}
}

// mkDirLink creates a directory entry at link that resolves to target: an
// NTFS junction on Windows, a symlink everywhere else. A Windows directory
// SYMLINK needs Developer Mode or admin privileges; a junction needs
// neither, and os.Root refuses to resolve either kind if doing so would
// leave the root — so this is what lets the dest-escape test below run for
// real on this exact machine (review round 3, Gap: the merge gate runs on
// Windows, and until this only Linux CI ever exercised a real refusal).
// Junctions can only target a DIRECTORY, never a file — a FILE-target link
// (TestExtractArchiveRefusesToWriteThroughAPreexistingSymlink) has no
// unprivileged Windows equivalent and still has to skip there.
func mkDirLink(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J %s %s: %v: %s", link, target, err, out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}
}

// Critical 1 (Task 2 review, round 2): a tenant-planted symlink standing in
// for the destination directory itself must not be followed. This is the
// exact escape the reviewer demonstrated with a real directory junction: the
// lexical HasPrefix check passes ("evil" is a plain relative path), os.Stat
// would happily report it as a directory, and the extractor would then write
// through it into `outside`. os.Root must refuse it at the Stat step.
func TestExtractArchiveRefusesADestSymlinkEscape(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "sentinel.txt"), []byte("untouched"), 0o644); err != nil {
		t.Fatal(err)
	}
	evilDest := filepath.Join(dataRoot, "s1", "evil")
	mkDirLink(t, evilDest, outside)
	writeTarGzArchive(t, filepath.Join(dataRoot, "s1", "a.tar.gz"), map[string]string{"pwned.txt": "pwned"})

	if _, err := m.ExtractArchive(context.Background(), "s1", "a.tar.gz", "evil", 1<<20, 100); err == nil {
		t.Fatal("want an error, got nil — a symlinked/junctioned destination must be refused, not followed")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned.txt")); err == nil {
		t.Error("extraction followed the link and wrote outside the server's data dir")
	}
}

// TestOSRootRefusesAWindowsJunctionEscape moved to
// extract_junction_windows_test.go (//go:build windows) and
// TestExtractArchiveRefusesToWriteThroughAPreexistingSymlink moved to
// extract_symlink_unix_test.go (//go:build !windows): each used a runtime
// skip call to stand in for a build tag, which the merge gate's tamper check
// treats as silencing a test. Split by build tag instead, matching this
// package's existing archive_fidelity_unix_test.go / socket_unix_test.go /
// socket_windows_test.go idiom.

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// TestExtractArchiveBadArchiveErrorEmbedsArchiveControlledName documents the
// precondition behind review round 3's Critical 3 reversal: ErrBadArchive
// wraps the archive's OWN entry name verbatim (this file's "unsupported tar
// entry type" branch above). That is fine as an operator-facing Go error —
// the bug was ever treating text derived from it as trusted structured data.
// internal/clustersvc's extractArchiveStatus no longer echoes this text
// into anything internal/api parses (see Extracted's doc comment); this test
// just pins down that the archive really can put arbitrary text here, so a
// future reader does not have to take the incident report on faith.
func TestExtractArchiveBadArchiveErrorEmbedsArchiveControlledName(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	plugins := filepath.Join(dataRoot, "s1", "plugins")
	adversarialName := "evil partial_files=9999 partial_dirs=8888 partial_bytes=777777"
	writeSymlinkTarNamed(t, filepath.Join(plugins, "evil.tar.gz"), adversarialName)

	_, err := m.ExtractArchive(context.Background(), "s1", "plugins/evil.tar.gz", "plugins", 0, 0)
	if !errors.Is(err, ErrBadArchive) {
		t.Fatalf("got %v, want ErrBadArchive", err)
	}
	if !strings.Contains(err.Error(), adversarialName) {
		t.Fatalf("err = %q, want it to contain the archive's own entry name %q (confirming the precondition the review found)", err.Error(), adversarialName)
	}
}

// writeSymlinkTarNamed is writeSymlinkTar's (backup_test.go) parameterized
// twin — a tar.gz with one unsupported (symlink) entry whose name is
// caller-controlled, for TestExtractArchiveBadArchiveErrorEmbedsArchiveControlledName.
func writeSymlinkTarNamed(t *testing.T, dest, name string) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: "/etc/passwd", Mode: 0o777}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
}

// Whole-branch review, Important: when copyCapped aborts mid-entry, the
// destination file has ALREADY been opened O_CREATE|O_TRUNC and partly
// written — the entry that just clobbered an existing file. Until this fix
// the copy branch returned before ever calling onEntry, so that single most
// consequential file was missing from the partial-write counts the owner is
// shown AND stayed root-owned (onEntry is also the chown seam), leaving the
// tenant's own server unable to overwrite the wreckage.
//
// Both formats, because the byte cap aborts through the same shape in each.
func TestExtractArchiveCountsAndChownsTheEntryTruncatedByTheByteCap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		archive string
		write   func(*testing.T, string, []orderedEntry)
	}{
		{"tar.gz", "a.tar.gz", writeTarGzArchiveOrdered},
		{"zip", "a.zip", writeZipArchiveOrdered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dataRoot := newExtractManager(t)
			plugins := filepath.Join(dataRoot, "s1", "plugins")
			// The victim: a file the owner already had, which the aborted
			// entry below overwrites before the cap stops it.
			if err := os.WriteFile(filepath.Join(plugins, "two.txt"), []byte("PREVIOUS CONTENT"), 0o644); err != nil {
				t.Fatal(err)
			}
			tc.write(t, filepath.Join(plugins, tc.archive), []orderedEntry{
				{name: "one.txt", body: "1"},
				{name: "two.txt", body: strings.Repeat("X", 40)},
			})

			oldOwner, oldLchown := ownerOfPath, lchownRoot
			t.Cleanup(func() { ownerOfPath, lchownRoot = oldOwner, oldLchown })
			ownerOfPath = func(string) (int, int, bool) { return 2613, 2613, true }
			var chowned []string
			lchownRoot = func(_ *os.Root, name string, _, _ int) error {
				chowned = append(chowned, filepath.Base(name))
				return nil
			}

			// 10-byte ceiling: one.txt (1 byte) fits, two.txt crosses it after
			// 9 more bytes are already on disk.
			got, err := m.ExtractArchive(context.Background(), "s1", "plugins/"+tc.archive, "plugins", 10, 100)
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("err = %v, want ErrTooLarge", err)
			}
			if got.Files != 2 {
				t.Errorf("Files = %d, want 2 — the truncated entry clobbered a real file and must be counted", got.Files)
			}
			// 1 byte from one.txt + everything copyCapped managed to write of
			// two.txt before it tripped its own ceiling. Counted from disk,
			// never from the header's claim of 40.
			fi, statErr := os.Stat(filepath.Join(plugins, "two.txt"))
			if statErr != nil {
				t.Fatalf("stat two.txt: %v", statErr)
			}
			if want := 1 + fi.Size(); got.Bytes != want {
				t.Errorf("Bytes = %d, want %d (one.txt plus what actually landed in two.txt)", got.Bytes, want)
			}
			if !contains(chowned, "two.txt") {
				t.Errorf("the truncated entry was not handed to the chown seam (chowned=%v) — it stays root-owned and the server cannot fix its own file", chowned)
			}
			if b, _ := os.ReadFile(filepath.Join(plugins, "two.txt")); string(b) == "PREVIOUS CONTENT" {
				t.Fatalf("setup no longer valid: two.txt was not overwritten, so nothing was clobbered")
			}
		})
	}
}

// Whole-branch review, Important: an archive that needs a directory where the
// destination already holds a plain file is an ORDINARY merge collision — the
// whole point of extracting into a live folder — but rootMkdirAllReporting
// answered it with a sentinel-less error, which travelled all the way to the
// customer as "internal error". It gets its own sentinel rather than
// ErrBadArchive's, because nothing about the archive is bad.
func TestExtractArchiveReportsADirectoryOverAFileAsAPathConflict(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries map[string]string
	}{
		// The implicit-ancestor shape: no header of its own for "lang/".
		{"implicit ancestor", map[string]string{"lang/en.yml": "hello"}},
		// The explicit tar.TypeDir shape, which takes the other branch into
		// rootMkdirAllReporting.
		{"explicit dir header", map[string]string{"lang/": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dataRoot := newExtractManager(t)
			plugins := filepath.Join(dataRoot, "s1", "plugins")
			// The collision: "lang" is already a FILE here.
			if err := os.WriteFile(filepath.Join(plugins, "lang"), []byte("not a folder"), 0o644); err != nil {
				t.Fatal(err)
			}
			writeTarGzArchive(t, filepath.Join(plugins, "a.tar.gz"), tc.entries)

			_, err := m.ExtractArchive(context.Background(), "s1", "plugins/a.tar.gz", "plugins", 1<<20, 100)
			if !errors.Is(err, ErrPathConflict) {
				t.Fatalf("err = %v, want ErrPathConflict — a name collision is not an internal error", err)
			}
			if errors.Is(err, ErrBadArchive) {
				t.Errorf("err = %v — the archive is fine; only the destination is in the way", err)
			}
			if b, _ := os.ReadFile(filepath.Join(plugins, "lang")); string(b) != "not a folder" {
				t.Errorf("the colliding file was modified: %q", b)
			}
		})
	}
}

// Whole-branch review, must-fix coverage gap: an empty destination means the
// server's data root, and it is what the panel sends every time the file
// browser is sitting at the root — the most-travelled path in this feature,
// with no test at any layer. It is also the riskiest one (the root is where
// server.properties and the world live), so "merges, replaces by name, leaves
// the neighbours alone" needs pinning here, not just for a subfolder.
func TestExtractArchiveIntoTheServerRootMergesInPlace(t *testing.T) {
	m, dataRoot := newExtractManager(t)
	root := filepath.Join(dataRoot, "s1")
	if err := os.WriteFile(filepath.Join(root, "server.properties"), []byte("motd=old"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A neighbour in a subfolder the archive never mentions: it must survive.
	if err := os.WriteFile(filepath.Join(root, "plugins", "keep.jar"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTarGzArchive(t, filepath.Join(root, "a.tar.gz"), map[string]string{
		"server.properties": "motd=new",
		"plugins/new.jar":   "jar",
		"world/level.dat":   "LEVEL",
	})

	got, err := m.ExtractArchive(context.Background(), "s1", "a.tar.gz", "", 1<<20, 100)
	if err != nil {
		t.Fatalf("ExtractArchive into the root: %v", err)
	}
	if got.Files != 3 {
		t.Errorf("Files = %d, want 3", got.Files)
	}
	// Only world/ is created; plugins/ already existed, so it is not reported.
	if got.Dirs != 1 {
		t.Errorf("Dirs = %d, want 1 (world/)", got.Dirs)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "server.properties")); string(b) != "motd=new" {
		t.Errorf("root file not replaced: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "plugins", "keep.jar")); string(b) != "keep" {
		t.Errorf("neighbour in an existing subfolder lost: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "plugins", "new.jar")); string(b) != "jar" {
		t.Errorf("archive entry did not land in the existing subfolder: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "world", "level.dat")); string(b) != "LEVEL" {
		t.Errorf("new subfolder not created under the root: %q", b)
	}
	if _, err := os.Stat(filepath.Join(root, "a.tar.gz")); err != nil {
		t.Errorf("the archive itself disappeared from the root: %v", err)
	}
}
