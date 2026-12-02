package servericon

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("fixture %s: %v (run: go run ./internal/servericon/testdata/gen.go)", name, err)
	}
	return b
}

func encPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		b       []byte
		wantErr bool
		not64   bool
	}{
		{"ok-64.png", fixture(t, "ok-64.png"), false, false},
		{"png-128.png", fixture(t, "png-128.png"), true, true},
		{"32x32", encPNG(t, 32, 32), true, true},
		{"webp-as-png.png", fixture(t, "webp-as-png.png"), true, false},
		{"jpeg-as-png.png", fixture(t, "jpeg-as-png.png"), true, false},
		{"empty", []byte{}, true, false},
		{"truncated magic", []byte{0x89, 'P', 'N', 'G'}, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Validate(c.b)
			if (err != nil) != c.wantErr {
				t.Fatalf("Validate err = %v, wantErr %v", err, c.wantErr)
			}
			if c.not64 && !errors.Is(err, ErrNot64) {
				t.Fatalf("want ErrNot64, got %v", err)
			}
		})
	}
}

// newTestLoader counts disk reads and captures log lines.
func newTestLoader() (*Loader, *int, *[]string) {
	l := NewLoader()
	reads := 0
	var logs []string
	l.readFile = func(p string) ([]byte, error) { reads++; return os.ReadFile(p) }
	l.logf = func(f string, a ...any) { logs = append(logs, f) }
	return l, &reads, &logs
}

func putIcon(t *testing.T, root, id string, b []byte) string {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, FileName)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoaderMissingFile(t *testing.T) {
	l, _, _ := newTestLoader()
	if b, ok := l.Load(t.TempDir(), "s1"); ok || b != nil {
		t.Fatalf("missing file: got (%d bytes, %v), want (nil, false)", len(b), ok)
	}
}

func TestLoaderValidIconAndCache(t *testing.T) {
	root := t.TempDir()
	want := fixture(t, "ok-64.png")
	p := putIcon(t, root, "s1", want)
	l, reads, _ := newTestLoader()

	b, ok := l.Load(root, "s1")
	if !ok || !bytes.Equal(b, want) {
		t.Fatalf("first load: ok=%v equal=%v", ok, bytes.Equal(b, want))
	}
	if _, ok := l.Load(root, "s1"); !ok || *reads != 1 {
		t.Fatalf("unchanged file must come from cache: ok=%v reads=%d", ok, *reads)
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Load(root, "s1"); !ok || *reads != 2 {
		t.Fatalf("new mtime must re-read: ok=%v reads=%d", ok, *reads)
	}
}

// TestLoaderDoesNotCacheTransientReadError proves a failed os.ReadFile (e.g.
// a concurrent writer, an EBUSY on Windows) is not cached as "unusable": the
// next Load for the same (mtime, size) must retry the read rather than
// return the stale failure forever.
func TestLoaderDoesNotCacheTransientReadError(t *testing.T) {
	root := t.TempDir()
	want := fixture(t, "ok-64.png")
	putIcon(t, root, "s1", want)
	l := NewLoader()
	var logs []string
	l.logf = func(f string, a ...any) { logs = append(logs, f) }
	failNext := true
	l.readFile = func(p string) ([]byte, error) {
		if failNext {
			failNext = false
			return nil, errors.New("transient read error")
		}
		return os.ReadFile(p)
	}

	if b, ok := l.Load(root, "s1"); ok || b != nil {
		t.Fatalf("transient read error: got (%d bytes, %v), want (nil, false)", len(b), ok)
	}
	b, ok := l.Load(root, "s1")
	if !ok || !bytes.Equal(b, want) {
		t.Fatalf("retry after transient error: ok=%v equal=%v", ok, bytes.Equal(b, want))
	}
	if len(logs) != 0 {
		t.Fatalf("transient read error must not be logged as unusable, got %q", logs)
	}
}

func TestLoaderRejectsWebPAndLogsOnce(t *testing.T) {
	root := t.TempDir()
	putIcon(t, root, "s1", fixture(t, "webp-as-png.png"))
	l, _, logs := newTestLoader()
	for i := 0; i < 3; i++ {
		if b, ok := l.Load(root, "s1"); ok || b != nil {
			t.Fatalf("WebP renamed to .png must be unusable, got ok=%v", ok)
		}
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "unusable") {
		t.Fatalf("want exactly one log line, got %q", *logs)
	}
}

func TestLoaderRejectsWrongSize(t *testing.T) {
	root := t.TempDir()
	putIcon(t, root, "s1", fixture(t, "png-128.png"))
	l, _, _ := newTestLoader()
	if _, ok := l.Load(root, "s1"); ok {
		t.Fatal("128x128 PNG must be unusable")
	}
}

func TestLoaderRejectsOversizeWithoutReading(t *testing.T) {
	root := t.TempDir()
	big := append(append([]byte{}, fixture(t, "ok-64.png")...), make([]byte, MaxBytes)...)
	putIcon(t, root, "s1", big)
	l, reads, _ := newTestLoader()
	if _, ok := l.Load(root, "s1"); ok || *reads != 0 {
		t.Fatalf("oversize file: ok=%v reads=%d, want false/0", ok, *reads)
	}
}

// TestLoaderIgnoresNonRegularFile asserts the same rule that stops a
// symlink planted over SFTP from being followed — Load only serves a
// regular file, per os.Lstat + fi.Mode().IsRegular() — using a case that
// works on every OS and never skips: a directory named server-icon.png
// fails IsRegular exactly like a symlink would.
func TestLoaderIgnoresNonRegularFile(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "s1", FileName), 0o755); err != nil {
		t.Fatal(err)
	}
	l, _, _ := newTestLoader()
	if b, ok := l.Load(root, "s1"); ok || b != nil {
		t.Fatalf("a non-regular server-icon.png (directory) must not be served: got (%d bytes, %v), want (nil, false)", len(b), ok)
	}
}
