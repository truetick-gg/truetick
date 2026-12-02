package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Колбэк — единственный способ узнать, ЧТО именно распаковка создала: она
// нужна и для владельца (файлы, созданные root-процессом, иначе недоступны
// на запись Pumpkin-серверу), и для честного отчёта «Extracted N files».
func TestUntargzLimitedReportsEachEntry(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.tar.gz")
	writeTarGzArchive(t, src, map[string]string{
		"cfg/config.yml":  "a: 1\n",
		"cfg/lang/en.yml": "hello\n",
	})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	var seen []ExtractedEntry
	err := untargzLimited(context.Background(), src, dst, 1<<20, 100, func(e ExtractedEntry) error {
		seen = append(seen, e)
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("untargzLimited: %v", err)
	}

	files, dirs, bytes := 0, 0, int64(0)
	for _, e := range seen {
		if e.IsDir {
			dirs++
			continue
		}
		files++
		bytes += e.Size
	}
	if files != 2 {
		t.Errorf("files = %d, want 2 (%v)", files, seen)
	}
	if dirs < 1 {
		t.Errorf("dirs = %d, want at least cfg/ and cfg/lang/", dirs)
	}
	// Байты — фактически записанные, а не заявленные в заголовке: отчёт
	// клиенту должен совпадать с тем, что на диске.
	if want := int64(len("a: 1\n") + len("hello\n")); bytes != want {
		t.Errorf("bytes = %d, want %d", bytes, want)
	}
}

// Колбэк — не наблюдатель: его ошибка обязана уронить распаковку. Она
// возвращается, когда файл не удалось передать владельцу, а молча оставить
// такой файл значит отдать клиенту сервер, который не может писать в свой
// конфиг.
func TestUntargzLimitedFailsWhenOnEntryFails(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.tar.gz")
	writeTarGzArchive(t, src, map[string]string{"x.txt": "x"})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("chown refused")
	err := untargzLimited(context.Background(), src, dst, 1<<20, 100, func(ExtractedEntry) error { return boom }, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the callback error", err)
	}
}

// Task 1 review, finding 2: the abort contract binds every onEntry call, not
// just the file branch — TestUntargzLimitedFailsWhenOnEntryFails only ever
// feeds it a flat file inside a pre-existing dst, so it can never exercise a
// directory branch that silently swallowed the callback's error. Here the
// archive's only entry IS a directory (an explicit tar.TypeDir header), so
// the sole onEntry call is the one right after the directory is created.
func TestUntargzLimitedFailsWhenOnEntryFailsForDirEntry(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.tar.gz")
	writeTarGzArchive(t, src, map[string]string{"world/": ""})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("chown refused")
	err := untargzLimited(context.Background(), src, dst, 1<<20, 100, func(e ExtractedEntry) error {
		if !e.IsDir {
			t.Fatalf("unexpected file entry: %+v", e)
		}
		return boom
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the callback error", err)
	}
}

// Task 1 review, finding 2: mkdirAllReporting is the newest code in the
// diff and had no negative test at all. It runs only when a file entry's
// parent directory is NOT already on disk and was never declared by an
// explicit archive header — the case TestUntargzLimitedReportsEachEntry's
// "cfg/lang/en.yml" exercises on the happy path. An archive with nothing
// but a nested file drives exactly that path, and its onEntry call for the
// directory happens BEFORE the file is even opened, so a callback error
// here must abort before "d/y.txt" is ever written.
func TestUntargzLimitedFailsWhenOnEntryFailsForImplicitDir(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.tar.gz")
	writeTarGzArchive(t, src, map[string]string{"d/y.txt": "y"})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("chown refused")
	err := untargzLimited(context.Background(), src, dst, 1<<20, 100, func(e ExtractedEntry) error {
		if !e.IsDir {
			t.Fatalf("unexpected file entry: %+v", e)
		}
		return boom
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the callback error", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "d", "y.txt")); err == nil {
		t.Error("y.txt was written even though its directory's callback aborted extraction first")
	}
}

// Task 2 review, round 2 ("two more, small" fix): an explicit directory
// header whose OWN ancestors were never separately declared (a lone "a/b/c/"
// header, no "a/" or "a/b/" headers of their own — legal per the tar format,
// and exactly what writeTarGzArchive produces for a single nested key) must
// still hand those ancestors to onEntry. They are real directories THIS call
// created; without a report they never reach ExtractArchive's chown pass and
// stay owned by this (root) process forever.
func TestUntargzLimitedReportsAncestorsOfAnExplicitDirEntry(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.tar.gz")
	writeTarGzArchive(t, src, map[string]string{"a/b/c/": ""})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	var seen []string
	err := untargzLimited(context.Background(), src, dst, 1<<20, 100, func(e ExtractedEntry) error {
		if !e.IsDir {
			t.Fatalf("unexpected file entry: %+v", e)
		}
		seen = append(seen, filepath.Base(e.Path))
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("untargzLimited: %v", err)
	}
	for _, want := range []string{"a", "b", "c"} {
		if !contains(seen, want) {
			t.Errorf("%s never reported (seen=%v) — its ancestor was created but never handed to onEntry", want, seen)
		}
	}
}

// Task 1 review, finding 1: unzipLimited's new parameter was exercised only
// by symmetry with the tar path — every real call site passes nil, so a
// "simplification" that swapped the Size delta for zf.UncompressedSize64
// (the archive's own claim, which Size is explicitly NOT supposed to be)
// would have passed the whole suite. Mirrors
// TestUntargzLimitedReportsEachEntry, same fixture shape, on the zip path.
func TestUnzipLimitedReportsEachEntry(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.zip")
	writeZipArchive(t, src, map[string]string{
		"cfg/config.yml":  "a: 1\n",
		"cfg/lang/en.yml": "hello\n",
	})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	var seen []ExtractedEntry
	err := unzipLimited(src, dst, 1<<20, 100, func(e ExtractedEntry) error {
		seen = append(seen, e)
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("unzipLimited: %v", err)
	}

	files, dirs, bytes := 0, 0, int64(0)
	for _, e := range seen {
		if e.IsDir {
			dirs++
			continue
		}
		files++
		bytes += e.Size
	}
	if files != 2 {
		t.Errorf("files = %d, want 2 (%v)", files, seen)
	}
	if dirs < 1 {
		t.Errorf("dirs = %d, want at least cfg/ and cfg/lang/", dirs)
	}
	// Same rationale as the tar test: bytes actually written, not the zip
	// entry's own declared size.
	if want := int64(len("a: 1\n") + len("hello\n")); bytes != want {
		t.Errorf("bytes = %d, want %d", bytes, want)
	}
}

// Task 1 review, finding 1: zip-path counterpart of
// TestUntargzLimitedFailsWhenOnEntryFails.
func TestUnzipLimitedFailsWhenOnEntryFails(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.zip")
	writeZipArchive(t, src, map[string]string{"x.txt": "x"})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("chown refused")
	err := unzipLimited(src, dst, 1<<20, 100, func(ExtractedEntry) error { return boom }, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the callback error", err)
	}
}

// Task 1 review, finding 2: zip-path counterpart of
// TestUntargzLimitedFailsWhenOnEntryFailsForDirEntry — the archive's only
// entry is an explicit zip directory entry (name ending in "/"), so the
// sole onEntry call is the one right after the directory is created in
// unzipLimited's mode.IsDir() branch.
func TestUnzipLimitedFailsWhenOnEntryFailsForDirEntry(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.zip")
	writeZipArchive(t, src, map[string]string{"world/": ""})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("chown refused")
	err := unzipLimited(src, dst, 1<<20, 100, func(e ExtractedEntry) error {
		if !e.IsDir {
			t.Fatalf("unexpected file entry: %+v", e)
		}
		return boom
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the callback error", err)
	}
}

// Task 1 review, finding 2: zip-path counterpart of
// TestUntargzLimitedFailsWhenOnEntryFailsForImplicitDir — drives
// mkdirAllReporting from unzipLimited's mode.IsRegular() branch via a
// nested entry with no directory header of its own.
func TestUnzipLimitedFailsWhenOnEntryFailsForImplicitDir(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.zip")
	writeZipArchive(t, src, map[string]string{"d/y.txt": "y"})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("chown refused")
	err := unzipLimited(src, dst, 1<<20, 100, func(e ExtractedEntry) error {
		if !e.IsDir {
			t.Fatalf("unexpected file entry: %+v", e)
		}
		return boom
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the callback error", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "d", "y.txt")); err == nil {
		t.Error("y.txt was written even though its directory's callback aborted extraction first")
	}
}

// Task 2 review, round 2: zip-path counterpart of
// TestUntargzLimitedReportsAncestorsOfAnExplicitDirEntry.
func TestUnzipLimitedReportsAncestorsOfAnExplicitDirEntry(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.zip")
	writeZipArchive(t, src, map[string]string{"a/b/c/": ""})
	dst := filepath.Join(dir, "out")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	var seen []string
	err := unzipLimited(src, dst, 1<<20, 100, func(e ExtractedEntry) error {
		if !e.IsDir {
			t.Fatalf("unexpected file entry: %+v", e)
		}
		seen = append(seen, filepath.Base(e.Path))
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("unzipLimited: %v", err)
	}
	for _, want := range []string{"a", "b", "c"} {
		if !contains(seen, want) {
			t.Errorf("%s never reported (seen=%v) — its ancestor was created but never handed to onEntry", want, seen)
		}
	}
}
