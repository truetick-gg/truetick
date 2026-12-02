package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func TestStreamTransferPipesSourceToTarget(t *testing.T) {
	payload := []byte("world-archive-bytes")
	var got bytes.Buffer
	err := streamTransfer(context.Background(), "srv1", "node-b",
		func(_ context.Context, id string) (string, error) {
			if id != "srv1" {
				t.Fatalf("backup id = %q", id)
			}
			return "bak1", nil
		},
		func(_ context.Context, id, backupID string, w io.Writer) error {
			if id != "srv1" || backupID != "bak1" {
				t.Fatalf("download(%q,%q)", id, backupID)
			}
			_, werr := w.Write(payload)
			return werr
		},
		func(_ context.Context, nodeID, id string, r io.Reader) error {
			if nodeID != "node-b" || id != "srv1" {
				t.Fatalf("import(%q,%q)", nodeID, id)
			}
			_, rerr := io.Copy(&got, r)
			return rerr
		},
	)
	if err != nil {
		t.Fatalf("streamTransfer: %v", err)
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatalf("target got %q, want %q", got.Bytes(), payload)
	}
}

func TestStreamTransferPropagatesDownloadError(t *testing.T) {
	boom := errors.New("download boom")
	err := streamTransfer(context.Background(), "srv1", "node-b",
		func(_ context.Context, _ string) (string, error) { return "bak1", nil },
		func(_ context.Context, _, _ string, _ io.Writer) error { return boom },
		func(_ context.Context, _, _ string, r io.Reader) error {
			_, _ = io.Copy(io.Discard, r) // drain so the pipe doesn't deadlock
			return nil
		},
	)
	if err == nil {
		t.Fatal("expected download error to propagate")
	}
}

func TestStreamTransferBackupErrorShortCircuits(t *testing.T) {
	boom := errors.New("backup boom")
	err := streamTransfer(context.Background(), "srv1", "node-b",
		func(_ context.Context, _ string) (string, error) { return "", boom },
		func(_ context.Context, _, _ string, _ io.Writer) error {
			t.Fatal("download should not run")
			return nil
		},
		func(_ context.Context, _, _ string, _ io.Reader) error { t.Fatal("import should not run"); return nil },
	)
	if err == nil {
		t.Fatal("expected backup error")
	}
}
