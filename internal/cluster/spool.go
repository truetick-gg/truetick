package cluster

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// errSpoolTooLarge marks a spool that exceeded the cap passed to
// spoolToTempFile. Callers wrap it with their own RPC-specific message (e.g.
// "cluster: ImportWorld: archive exceeds %d MiB cap") — the exact wording is
// deliberately NOT baked into this shared helper, so ImportServerData and
// ImportBackup keep saying "archive", not a copy-pasted "world archive" (the
// class of bug this refactor's own review flagged).
var errSpoolTooLarge = errors.New("spool exceeds cap")

// spoolToTempFile drains r into a new temp file under tmpDir (created if
// missing) and returns its path — even when err != nil, as long as a temp
// file was actually created, so the caller can still os.Remove it (an empty
// path means no temp file exists yet). r is read up to capBytes+1 bytes: the
// extra byte lets an oversized upload be detected — via errSpoolTooLarge —
// without buffering the whole payload in memory first.
//
// localNode.ImportWorld, ImportServerData, and ImportBackup used to each
// hand-roll an identical version of this loop; a fourth near-identical copy
// (ImportBackup) is what triggered pulling it out (Task 3 review,
// node-rebalance 2026-07-28). internal/clustersvc has its own copy of this
// same helper (not imported from here — no cross-package dependency for it).
func spoolToTempFile(r io.Reader, tmpDir, pattern string, capBytes int64) (path string, err error) {
	if mkErr := os.MkdirAll(tmpDir, 0o755); mkErr != nil {
		return "", fmt.Errorf("mkdir %s: %w", tmpDir, mkErr)
	}
	tmp, createErr := os.CreateTemp(tmpDir, pattern)
	if createErr != nil {
		return "", fmt.Errorf("create temp: %w", createErr)
	}
	path = tmp.Name()

	n, copyErr := io.Copy(tmp, io.LimitReader(r, capBytes+1))
	if copyErr != nil {
		_ = tmp.Close()
		return path, fmt.Errorf("spool: %w", copyErr)
	}
	if n > capBytes {
		_ = tmp.Close()
		return path, errSpoolTooLarge
	}
	if closeErr := tmp.Close(); closeErr != nil {
		return path, fmt.Errorf("close temp: %w", closeErr)
	}
	return path, nil
}
