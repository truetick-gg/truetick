package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mchost/internal/api"
	"mchost/internal/cluster"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// The world-import route caps the upload with http.MaxBytesReader (512 MB),
// and that is the cap an oversized upload hits: the agent's own cap on the
// spool (ResourceExhausted) and this node's (errSpoolTooLarge) are the same
// 512 MiB, so neither ever sees more. The route's own refusal came back as the
// *http.MaxBytesError itself — raw from the remote node's read, wrapped by
// the local spool — which the answer did not know, so an owner uploading
// 600 MB was told "internal error" (DELTA review 2026-09-23,
// world-import-over-cap).
func TestWorldImportErrorAnswersTheUploadCap(t *testing.T) {
	cap := &http.MaxBytesError{Limit: 512 << 20}
	for name, err := range map[string]error{
		// cluster remoteNode.StageWorldImport returns its read error as is.
		"remote node: the read error as is": cap,
		// cluster localNode.StageWorldImport wraps spoolToTempFile's "spool: %w".
		"this node: wrapped by the spool": fmt.Errorf("cluster: StageWorldImport: %w", fmt.Errorf("spool: %w", cap)),
	} {
		t.Run(name, func(t *testing.T) {
			code, msg := worldImportError(err)
			if code != http.StatusRequestEntityTooLarge || msg != "invalid archive: archive too large (max 512 MB)" {
				t.Fatalf("answer = %d %q, want 413 %q", code, msg, "invalid archive: archive too large (max 512 MB)")
			}
		})
	}
}

// zeros is an endless stream of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// The route end to end: one byte over the cap, to a server on an agent node.
func TestWorldImportRouteAnswersAnOversizedUploadWith413(t *testing.T) {
	router := cluster.NewRouter(
		func(string) (string, bool) { return "n1", true },
		func(string) (store.Server, bool) { return store.Server{ID: "s1"}, true },
		map[string]cluster.NodeClient{"n1": cluster.NewRemoteNode(agentImportClient{})},
	)
	committed := false
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/servers/{id}/world-import", worldImportHandler(worldImportDeps{
		apiKey: "k",
		server: func(context.Context, string) (store.Server, bool) {
			return store.Server{ID: "s1", AccountID: "acct", State: "hibernated"}, true
		},
		limiter:   provision.NewImportLimiter(4),
		tryOp:     func(string) (func(), bool) { return func() {}, true }, // the server is free
		preflight: func(context.Context, store.Server) error { return nil },
		stage:     router.StageWorldImport,
		discard:   router.DiscardWorldImport,
		commit: func(_ context.Context, release func(), _ store.Server, _ string) (api.ImportedWorlds, error) {
			committed = true
			release()
			return api.ImportedWorlds{}, nil
		},
	}))

	req := httptest.NewRequest(http.MethodPost, "/v1/servers/s1/world-import", io.LimitReader(zeros{}, worldImportMaxBytes+1))
	req.Header.Set("x-api-key", "k")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d %q, want 413", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	if got := strings.TrimSpace(rec.Body.String()); got != "invalid archive: archive too large (max 512 MB)" {
		t.Fatalf("body = %q, want the cap named", got)
	}
	if committed {
		t.Fatal("an upload refused at the cap went on to replace the server's files")
	}
}

// Exactly at the cap is not over it: the whole archive reaches the node.
func TestWorldImportRouteTakesAnUploadExactlyAtTheCap(t *testing.T) {
	var got int64
	node := sizeRecordingNode{got: &got}
	router := cluster.NewRouter(
		func(string) (string, bool) { return "n1", true },
		func(string) (store.Server, bool) { return store.Server{ID: "s1"}, true },
		map[string]cluster.NodeClient{"n1": node},
	)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/servers/{id}/world-import", worldImportHandler(worldImportDeps{
		apiKey: "k",
		server: func(context.Context, string) (store.Server, bool) {
			return store.Server{ID: "s1", AccountID: "acct", State: "hibernated"}, true
		},
		limiter:   provision.NewImportLimiter(4),
		tryOp:     func(string) (func(), bool) { return func() {}, true }, // the server is free
		preflight: func(context.Context, store.Server) error { return nil },
		stage:     router.StageWorldImport,
		discard:   router.DiscardWorldImport,
		commit: func(_ context.Context, release func(), _ store.Server, _ string) (api.ImportedWorlds, error) {
			release()
			return api.ImportedWorlds{Active: "world"}, nil
		},
	}))

	req := httptest.NewRequest(http.MethodPost, "/v1/servers/s1/world-import", io.LimitReader(zeros{}, worldImportMaxBytes))
	req.Header.Set("x-api-key", "k")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	if got != worldImportMaxBytes {
		t.Fatalf("the node received %d bytes, want all %d", got, int64(worldImportMaxBytes))
	}
}

// sizeRecordingNode is a node that takes the whole archive and counts it.
type sizeRecordingNode struct {
	cluster.NodeClient
	got *int64
}

func (n sizeRecordingNode) StageWorldImport(_ context.Context, _ string, r io.Reader) error {
	c, err := io.Copy(io.Discard, r)
	*n.got = c
	return err
}
