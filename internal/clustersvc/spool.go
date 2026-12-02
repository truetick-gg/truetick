package clustersvc

import (
	"errors"
	"fmt"
	"io"
	"os"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// errSpoolTooLarge marks a client-stream upload that exceeded the cap passed
// to spoolToTempFile. Callers map it to codes.ResourceExhausted.
var errSpoolTooLarge = errors.New("spool exceeds node-side cap")

// errExpectedDataFrame marks a client-stream frame that arrived after the
// header but wasn't shaped like a data frame (e.g. a second header, or some
// other oneof variant) — a malformed/out-of-order client stream. Callers map
// it to codes.InvalidArgument.
var errExpectedDataFrame = errors.New("expected data frame after header")

// spoolToTempFile drains r into a new temp file under tmpDir (created if
// missing) and returns its path — even when err != nil, as long as a temp
// file was actually created, so the caller can still os.Remove it (an empty
// path means no temp file exists yet). r is read up to capBytes+1 bytes: the
// extra byte lets an oversized upload be detected — via errSpoolTooLarge —
// without buffering the whole payload in memory first.
//
// Shared by ImportServerData and ImportBackup, which used to each hand-roll
// an identical Recv-loop-into-temp-file (the exact same pattern lives, as its
// own copy, in ImportWorld here and in all three client-stream methods on
// internal/cluster's localNode — deliberately NOT consolidated across those
// package boundaries; see this function's sibling in internal/cluster/node.go
// for that half). A fourth near-identical copy — this package's ImportBackup —
// is what triggered pulling the loop out (Task 3 review, node-rebalance
// 2026-07-28).
func spoolToTempFile(r io.Reader, tmpDir, pattern string, capBytes int64) (path string, err error) {
	if mkErr := os.MkdirAll(tmpDir, 0o755); mkErr != nil {
		return "", fmt.Errorf("create tmp dir: %w", mkErr)
	}
	tmp, createErr := os.CreateTemp(tmpDir, pattern)
	if createErr != nil {
		return "", fmt.Errorf("create temp file: %w", createErr)
	}
	path = tmp.Name()

	n, copyErr := io.Copy(tmp, io.LimitReader(r, capBytes+1))
	if copyErr != nil {
		_ = tmp.Close()
		return path, fmt.Errorf("recv data: %w", copyErr)
	}
	if n > capBytes {
		_ = tmp.Close()
		// Bare sentinel, no formatted text: classifySpoolErr builds the
		// definitive caller-facing message (with the RPC's own archive noun),
		// so anything appended here would just be discarded.
		return path, errSpoolTooLarge
	}
	if closeErr := tmp.Close(); closeErr != nil {
		return path, fmt.Errorf("close temp: %w", closeErr)
	}
	return path, nil
}

// streamChunkReader adapts a client-streamed gRPC upload — after its header
// frame has already been consumed by the caller — into an io.Reader, so
// ImportServerData/ImportBackup can drive spoolToTempFile exactly like a
// plain io.Reader source. F is the wire chunk type (e.g. *clusterv1.BackupChunk);
// recv fetches the next frame (typically stream.Recv); toData extracts the
// payload from a frame already confirmed to carry data, reporting ok=false
// for anything else (e.g. an out-of-order second header frame).
type streamChunkReader[F any] struct {
	recv   func() (F, error)
	toData func(F) (data []byte, ok bool)
	buf    []byte
}

func (r *streamChunkReader[F]) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		frame, err := r.recv()
		if err != nil {
			return 0, err // io.EOF propagates as-is, ending io.Copy cleanly
		}
		data, ok := r.toData(frame)
		if !ok {
			return 0, errExpectedDataFrame
		}
		r.buf = data
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// classifySpoolErr maps a spoolToTempFile error to the gRPC status the caller
// should return: errExpectedDataFrame -> InvalidArgument (malformed client
// stream), errSpoolTooLarge -> ResourceExhausted (captioned with capBytes and
// archiveNoun, e.g. "backup archive" / "data archive" — preserving each RPC's
// pre-refactor wording), anything else -> Internal (a host-side failure, not
// client-attributable). Shared by ImportServerData and ImportBackup so their
// two near-identical switch statements can't drift apart.
//
// Testable directly with a tiny capBytes and a synthetic error: the real
// nodeTransferCap is 20 GiB, and materializing that much data just to prove
// this mapping is correct is not practical in a unit test — spoolToTempFile's
// own tests (spool_test.go) already prove the cap check itself works for any
// capBytes value; this proves the status-code mapping on top of that.
func classifySpoolErr(err error, capBytes int64, archiveNoun string) error {
	switch {
	case errors.Is(err, errExpectedDataFrame):
		return status.Error(codes.InvalidArgument, "expected data frame after header")
	case errors.Is(err, errSpoolTooLarge):
		return status.Errorf(codes.ResourceExhausted, "%s exceeds %d MiB node-side cap", archiveNoun, capBytes>>20)
	default:
		return status.Errorf(codes.Internal, "%v", err)
	}
}
