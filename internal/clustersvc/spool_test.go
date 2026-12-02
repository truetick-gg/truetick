package clustersvc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestSpoolToTempFileWritesContentAndReturnsPath verifies the happy path:
// content lands in a temp file under tmpDir, and the returned path resolves.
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
// passed in — this is the exact code both ImportServerData and ImportBackup
// call with their own (now 20 GiB) nodeTransferCap; testing it with a tiny
// cap here is what makes the cap-exceeded path testable at all (materializing
// 20 GiB in a unit test is not practical).
func TestSpoolToTempFileEnforcesCap(t *testing.T) {
	dir := t.TempDir()
	path, err := spoolToTempFile(strings.NewReader("0123456789ABCDEF"), dir, "spool-test-*", 10)
	// A temp file may have been created even on error — clean it up either way.
	if path != "" {
		defer os.Remove(path)
	}
	if err == nil {
		t.Fatal("expected an error for input exceeding the cap, got nil")
	}
	if !errors.Is(err, errSpoolTooLarge) {
		t.Fatalf("got %v, want errSpoolTooLarge", err)
	}
}

// TestSpoolToTempFileUnderCapSucceeds verifies input exactly at (not over)
// the cap is accepted.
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

// TestSpoolToTempFilePropagatesReadError verifies a genuine read error from r
// (not a cap breach) surfaces as a plain (non-errSpoolTooLarge) error, and
// still returns the temp path for cleanup.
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

// ── streamChunkReader ────────────────────────────────────────────────────────

// chunkMsg is a minimal stand-in for a *clusterv1.XChunk oneof message, used
// to test streamChunkReader without depending on genpb types.
type chunkMsg struct {
	data   []byte
	isData bool // false simulates a non-data frame (e.g. a stray header)
}

func TestStreamChunkReaderConcatenatesFrames(t *testing.T) {
	frames := []chunkMsg{
		{data: []byte("ab"), isData: true},
		{data: []byte("cd"), isData: true},
		{data: []byte("ef"), isData: true},
	}
	i := 0
	r := &streamChunkReader[chunkMsg]{
		recv: func() (chunkMsg, error) {
			if i >= len(frames) {
				return chunkMsg{}, io.EOF
			}
			f := frames[i]
			i++
			return f, nil
		},
		toData: func(c chunkMsg) ([]byte, bool) { return c.data, c.isData },
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != "abcdef" {
		t.Fatalf("got %q, want abcdef", got)
	}
}

func TestStreamChunkReaderRejectsNonDataFrame(t *testing.T) {
	frames := []chunkMsg{
		{data: []byte("ab"), isData: true},
		{isData: false}, // simulates a stray header/wrong-shaped frame
	}
	i := 0
	r := &streamChunkReader[chunkMsg]{
		recv: func() (chunkMsg, error) {
			if i >= len(frames) {
				return chunkMsg{}, io.EOF
			}
			f := frames[i]
			i++
			return f, nil
		},
		toData: func(c chunkMsg) ([]byte, bool) { return c.data, c.isData },
	}
	_, err := io.ReadAll(r)
	if !errors.Is(err, errExpectedDataFrame) {
		t.Fatalf("got %v, want errExpectedDataFrame", err)
	}
}

// TestSpoolToTempFileViaStreamChunkReaderEnforcesCap wires streamChunkReader
// into spoolToTempFile end-to-end (mirroring how ImportServerData/ImportBackup
// use it) and verifies the cap still trips through the adapter, with a tiny
// cap standing in for the real 20 GiB nodeTransferCap.
func TestSpoolToTempFileViaStreamChunkReaderEnforcesCap(t *testing.T) {
	frames := [][]byte{[]byte("0123456789"), []byte("A")} // 11 bytes total, cap 10
	i := 0
	r := &streamChunkReader[[]byte]{
		recv: func() ([]byte, error) {
			if i >= len(frames) {
				return nil, io.EOF
			}
			f := frames[i]
			i++
			return f, nil
		},
		toData: func(b []byte) ([]byte, bool) { return b, true },
	}
	dir := t.TempDir()
	path, err := spoolToTempFile(r, dir, "spool-test-*", 10)
	if path != "" {
		defer os.Remove(path)
	}
	if !errors.Is(err, errSpoolTooLarge) {
		t.Fatalf("got %v, want errSpoolTooLarge", err)
	}
}

// ── classifySpoolErr ─────────────────────────────────────────────────────────
//
// The real nodeTransferCap is 20 GiB — materializing that much data just to
// drive a cap-exceeded error through the full RPC handler is not practical in
// a unit test. spoolToTempFile's own tests above already prove the cap check
// itself fires correctly for any capBytes value; these tests prove the
// separate step of mapping that error to the right gRPC status code, using a
// synthetic error and a small capBytes purely for the message text.

func TestClassifySpoolErrTooLargeMapsToResourceExhausted(t *testing.T) {
	spoolErr := fmt.Errorf("%w: 20480 MiB", errSpoolTooLarge)
	err := classifySpoolErr(spoolErr, 20480<<20, "backup archive")
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("classifySpoolErr did not return a gRPC status error: %v", err)
	}
	if st.Code() != codes.ResourceExhausted {
		t.Fatalf("code = %v, want ResourceExhausted", st.Code())
	}
	if !strings.Contains(st.Message(), "backup archive") {
		t.Fatalf("message = %q, want it to mention %q", st.Message(), "backup archive")
	}
	if !strings.Contains(st.Message(), "20480") {
		t.Fatalf("message = %q, want it to mention the 20480 MiB cap", st.Message())
	}
}

func TestClassifySpoolErrExpectedDataFrameMapsToInvalidArgument(t *testing.T) {
	err := classifySpoolErr(errExpectedDataFrame, 1<<20, "data archive")
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("classifySpoolErr did not return a gRPC status error: %v", err)
	}
	if st.Code() != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", st.Code())
	}
}

func TestClassifySpoolErrGenericErrorMapsToInternal(t *testing.T) {
	err := classifySpoolErr(errors.New("disk on fire"), 1<<20, "data archive")
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("classifySpoolErr did not return a gRPC status error: %v", err)
	}
	if st.Code() != codes.Internal {
		t.Fatalf("code = %v, want Internal", st.Code())
	}
}
