package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/files"
)

// The upload handlers' error mapping, pulled out of main.go so it can be
// exercised. The case that matters most here is ResourceExhausted: a node
// refusing an over-cap upload is a client-attributable refusal, and for eleven
// consecutive attempts in prod (2026-09-06) it reached the owner as
// "internal error" instead — first because remoteNode swallowed the status
// (fixed in internal/cluster/remote.go), and then because nothing here mapped
// the code even when it did arrive.
func TestUploadErrorResponse(t *testing.T) {
	const cap = 512 << 20
	tests := []struct {
		name     string
		err      error
		wantCode int
		wantMsg  string
	}{
		{
			name:     "node refused an over-cap upload",
			err:      status.Error(codes.ResourceExhausted, "upload exceeds 512 MiB cap"),
			wantCode: http.StatusRequestEntityTooLarge,
			wantMsg:  "512 MB",
		},
		{
			// The body outgrew MaxBytesReader before either end could refuse it
			// on its own — same refusal, so it must not race the node's answer
			// into a different one.
			name:     "request body outgrew the reader",
			err:      &http.MaxBytesError{Limit: cap},
			wantCode: http.StatusRequestEntityTooLarge,
			wantMsg:  "512 MB",
		},
		{
			name:     "local write hit the same cap",
			err:      files.ErrTooLarge,
			wantCode: http.StatusRequestEntityTooLarge,
			wantMsg:  "512 MB",
		},
		{
			name:     "path escaped the jail",
			err:      files.ErrInvalidPath,
			wantCode: http.StatusBadRequest,
			wantMsg:  "invalid path",
		},
		{
			name:     "fewer bytes arrived than declared",
			err:      files.ErrIncompleteUpload,
			wantCode: http.StatusBadRequest,
			wantMsg:  "upload incomplete",
		},
		{
			name:     "truncation reported by the node",
			err:      status.Error(codes.DataLoss, "incomplete upload"),
			wantCode: http.StatusBadRequest,
			wantMsg:  "upload incomplete",
		},
		{
			name:     "node is down",
			err:      status.Error(codes.Unavailable, "connection refused"),
			wantCode: http.StatusServiceUnavailable,
			wantMsg:  "node unavailable",
		},
		{
			name:     "anything else stays opaque and gets logged",
			err:      errors.New("boom"),
			wantCode: http.StatusInternalServerError,
			wantMsg:  "internal error",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, msg := uploadErrorResponse(tc.err, cap)
			if code != tc.wantCode {
				t.Errorf("code = %d, want %d (msg %q)", code, tc.wantCode, msg)
			}
			if !strings.Contains(msg, tc.wantMsg) {
				t.Errorf("msg = %q, want it to contain %q", msg, tc.wantMsg)
			}
		})
	}
}

// The mods route enforces a smaller cap than the file manager, and the number
// the owner is told has to be the one that actually applied — not a constant
// baked into the sentence.
func TestUploadErrorResponseNamesTheCapThatApplied(t *testing.T) {
	_, msg := uploadErrorResponse(files.ErrTooLarge, modUploadCap)
	if !strings.Contains(msg, "100 MB") {
		t.Errorf("msg = %q, want it to name the 100 MB mod cap", msg)
	}
}
