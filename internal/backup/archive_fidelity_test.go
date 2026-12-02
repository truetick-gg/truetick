package backup

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// The round-trip tests above only run on Linux (CI), so the DECISION itself is
// pinned separately here — this part runs everywhere, including the local
// merge-gate on Windows. A test that always skips protects nothing.
func TestArchivableAcceptsOnlyWhatExtractionCanRestore(t *testing.T) {
	cases := []struct {
		name string
		mode os.FileMode
		want bool
	}{
		{"regular file", 0o644, true},
		{"executable file", 0o755, true},
		{"directory", os.ModeDir | 0o755, true},
		// Everything below is rejected by untargzLimited's `default:` branch, so
		// writing it produces an archive that fails to restore in its entirety.
		{"symlink", os.ModeSymlink | 0o777, false},
		{"socket", os.ModeSocket | 0o600, false},
		{"fifo", os.ModeNamedPipe | 0o600, false},
		{"device", os.ModeDevice | 0o600, false},
		{"char device", os.ModeDevice | os.ModeCharDevice | 0o600, false},
		{"irregular", os.ModeIrregular, false},
	}
	for _, c := range cases {
		if got := archivable(c.mode); got != c.want {
			t.Errorf("archivable(%s) = %v, want %v", c.name, got, c.want)
		}
	}
}

// Extraction and archiving must agree: anything the writer emits, the reader
// must accept. This is the invariant whose absence produced unrestorable
// archives — the two halves were written against different rules.
func TestWriterAndExtractorAgreeOnAcceptedTypes(t *testing.T) {
	for _, m := range []os.FileMode{0o644, 0o755, os.ModeDir | 0o755} {
		if !archivable(m) {
			t.Errorf("mode %v is extractable but not archivable", m)
		}
	}
	for _, m := range []os.FileMode{os.ModeSymlink, os.ModeSocket, os.ModeNamedPipe, os.ModeDevice} {
		if archivable(m) {
			t.Errorf("mode %v is archivable but extraction rejects it — unrestorable archive", m)
		}
	}
}

// The quiescer is best-effort, so tar regularly walks a LIVE world. A file that
// shrinks between the stat and the read gets padded with NUL bytes to the size
// the header promised; one that grew is truncated. gzip's CRC does not catch it
// — the zeros are written before the checksum is computed — so the archive
// verifies, restores "successfully", and hands back a corrupt region file or a
// corrupt plugin database with no indication anywhere (audit 2026-08-27).
//
// The padding itself has to stay: tar is a stream, and a short entry would
// desync every entry after it. What was missing is that anyone was told.
func TestShortReadIsCountedNotSilent(t *testing.T) {
	var buf writeCounter
	src := shortReader{data: []byte("abc")} // header promised 10 bytes

	torn := 0
	if err := copyExactlyCounted(&buf, src, 10, &torn); err != nil {
		t.Fatalf("copyExactly: %v", err)
	}
	if buf.n != 10 {
		t.Fatalf("wrote %d bytes, want 10 — the stream would desync", buf.n)
	}
	if torn != 1 {
		t.Errorf("torn entries counted = %d, want 1 — a padded file must not be silent", torn)
	}
}

func TestExactReadIsNotCountedAsTorn(t *testing.T) {
	var buf writeCounter
	torn := 0
	if err := copyExactlyCounted(&buf, shortReader{data: []byte("abcdefghij")}, 10, &torn); err != nil {
		t.Fatalf("copyExactly: %v", err)
	}
	if torn != 0 {
		t.Errorf("a complete read was counted as torn (%d)", torn)
	}
}

type writeCounter struct{ n int }

func (w *writeCounter) Write(p []byte) (int, error) { w.n += len(p); return len(p), nil }

type shortReader struct {
	data []byte
	off  int
}

func (r shortReader) Read(p []byte) (int, error) {
	if r.off >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.off:])
	r.off += n
	if r.off >= len(r.data) {
		return n, io.EOF
	}
	return n, nil
}
