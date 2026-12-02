package cluster

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestSpoolToTempFileWritesContentAndReturnsPath(t *testing.T) {
	dir := t.TempDir()
	path, err := spoolToTempFile(strings.NewReader("hello-spool"), dir, "spool-test-*", 1<<20)
	if err != nil {
		t.Fatalf("spoolToTempFile: %v", err)
	}
	defer os.Remove(path)
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("ReadFile(%q): %v", path, readErr)
	}
	if string(got) != "hello-spool" {
		t.Fatalf("content = %q, want hello-spool", got)
	}
}

// TestSpoolToTempFileEnforcesCap proves the cap check works for ANY cap value
// passed in — this is the exact code ImportWorld, ImportServerData and
// ImportBackup all call (with 512 MiB / nodeTransferCap / nodeTransferCap
// respectively); testing it with a tiny cap here is what makes the
// cap-exceeded path testable at all (materializing 20 GiB in a unit test is
// not practical).
func TestSpoolToTempFileEnforcesCap(t *testing.T) {
	dir := t.TempDir()
	path, err := spoolToTempFile(strings.NewReader("0123456789ABCDEF"), dir, "spool-test-*", 10)
	if path != "" {
		defer os.Remove(path)
	}
	if !errors.Is(err, errSpoolTooLarge) {
		t.Fatalf("got %v, want errSpoolTooLarge", err)
	}
}

func TestSpoolToTempFileUnderCapSucceeds(t *testing.T) {
	dir := t.TempDir()
	payload := "0123456789" // exactly 10 bytes
	path, err := spoolToTempFile(strings.NewReader(payload), dir, "spool-test-*", 10)
	if path != "" {
		defer os.Remove(path)
	}
	if err != nil {
		t.Fatalf("spoolToTempFile at exactly the cap: %v", err)
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("ReadFile(%q): %v", path, readErr)
	}
	if string(got) != payload {
		t.Fatalf("content = %q, want %q", got, payload)
	}
}

func TestSpoolToTempFilePropagatesReadError(t *testing.T) {
	dir := t.TempDir()
	boom := errors.New("boom")
	path, err := spoolToTempFile(&erroringReader{err: boom}, dir, "spool-test-*", 1<<20)
	if path != "" {
		defer os.Remove(path)
	}
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if errors.Is(err, errSpoolTooLarge) {
		t.Fatal("a plain read error must not be classified as errSpoolTooLarge")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("got %v, want it to wrap the underlying read error", err)
	}
}

type erroringReader struct{ err error }

func (r *erroringReader) Read(_ []byte) (int, error) { return 0, r.err }
