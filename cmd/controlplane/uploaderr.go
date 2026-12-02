package main

import (
	"errors"
	"fmt"
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/files"
)

const (
	// fileUploadCap is the per-file limit of the file manager's upload, and
	// modUploadCap the smaller one the mods/plugins route applies. Both are
	// passed to the router (so the owning node — local or remote — enforces the
	// same number) AND used to word the refusal, so the limit the owner is told
	// about cannot drift from the limit that actually ran.
	fileUploadCap = 512 << 20
	modUploadCap  = 100 << 20
)

// uploadErrorResponse maps an upload failure to the HTTP status and the message
// the owner sees. capBytes is the cap that was enforced for THIS upload, so
// "too large" can name a real number.
//
// Client-attributable refusals (over the cap, bad path, truncated body, node
// down) say what happened; everything else stays an opaque 500 with no internal
// detail. The ResourceExhausted case is the one that went wrong in prod on
// 2026-09-06: an agent node refused an over-cap file, the status was lost in
// transit (internal/cluster/remote.go), and eleven retries of the same archive
// all reached the panel as "internal error". Callers log the failure either
// way — that log line is what made this diagnosable at all.
func uploadErrorResponse(err error, capBytes int64) (code int, msg string) {
	var tooBig *http.MaxBytesError
	switch {
	// A body that outgrows MaxBytesReader surfaces as a read error, which used
	// to land in the opaque 500 below — and on a remote node it races the
	// agent's own ResourceExhausted, so the very same file could be refused
	// with either answer depending on which limit noticed first.
	case errors.Is(err, files.ErrTooLarge), errors.As(err, &tooBig), status.Code(err) == codes.ResourceExhausted:
		return http.StatusRequestEntityTooLarge,
			fmt.Sprintf("file is too large — this upload accepts up to %d MB", capBytes>>20)
	case errors.Is(err, files.ErrInvalidPath):
		return http.StatusBadRequest, "invalid path"
	case errors.Is(err, files.ErrIncompleteUpload), status.Code(err) == codes.DataLoss:
		return http.StatusBadRequest, "upload incomplete — fewer bytes arrived than declared; please retry"
	case status.Code(err) == codes.Unavailable:
		return http.StatusServiceUnavailable, "node unavailable"
	default:
		return http.StatusInternalServerError, "internal error"
	}
}
