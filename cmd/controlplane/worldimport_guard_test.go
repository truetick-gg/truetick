package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"mchost/internal/api"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// A world import replaces the whole /data, so it takes the server's guard
// like the other world changes (R-N4 B2, ADR-0102): a snapshot or a
// restore of the server in flight is not overwritten under it. The busy
// answer comes before the up-to-512 MB body is read. Since B7b the import runs
// in two phases — the upload is staged on the node, then the api service
// snapshots the server and swaps the staged files in — and the guard is held
// from before the upload until that second phase ends.

// importRun records what a world-import request did.
type importRun struct {
	staged, discarded, committed bool
	// commitHeld: the guard was still held when the commit took it over.
	commitHeld bool
	released   bool
	// discardedOn and committedOn are the nodes the discard and the commit
	// were addressed to; handedOver is what the commit was given to let go.
	discardedOn, committedOn string
	handedOver               func()
}

// importGuardDeps are the route's deps for a server s1 that is stopped and
// free: the upload stages, and the commit — the api service's in production —
// answers commitAnswer, releasing the guard it was handed unless it is still
// running (DeadlineExceeded).
func importGuardDeps(run *importRun, tryOp func(string) (func(), bool), commitAnswer error) worldImportDeps {
	return worldImportDeps{
		apiKey: "k",
		server: func(context.Context, string) (store.Server, bool) {
			return store.Server{ID: "s1", AccountID: "a", State: "hibernated"}, true
		},
		limiter:   provision.NewImportLimiter(4),
		tryOp:     tryOp,
		preflight: func(context.Context, store.Server) error { return nil },
		stage: func(_ context.Context, _ string, r io.Reader) (string, error) {
			run.staged = true
			_, _ = io.Copy(io.Discard, r)
			return "n1", nil
		},
		discard: func(_ context.Context, node, _ string) error {
			run.discarded, run.discardedOn = true, node
			return nil
		},
		commit: func(_ context.Context, release func(), srv store.Server, node string) (api.ImportedWorlds, error) {
			run.committed, run.committedOn, run.handedOver = true, node, release
			run.commitHeld = !run.released
			if status.Code(commitAnswer) != codes.DeadlineExceeded {
				release()
			}
			return api.ImportedWorlds{Found: []string{"world"}, Active: "world"}, commitAnswer
		},
	}
}

// trackedGuard is a free guard that records its release into run.
func trackedGuard(run *importRun) func(string) (func(), bool) {
	return func(string) (func(), bool) {
		return func() { run.released = true }, true
	}
}

// bodyMustNotBeRead fails the test if the handler reads the upload: the busy
// answer must come before a body of up to 512 MB is accepted.
type bodyMustNotBeRead struct{ t *testing.T }

func (b bodyMustNotBeRead) Read([]byte) (int, error) {
	b.t.Error("the handler read the upload before answering")
	return 0, io.EOF
}

func postImport(h http.HandlerFunc, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/servers/s1/world-import", body)
	req.SetPathValue("id", "s1")
	req.Header.Set("x-api-key", "k")
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestWorldImportRefusesWhileTheGuardIsHeld(t *testing.T) {
	run := &importRun{}
	rec := postImport(worldImportHandler(importGuardDeps(run, func(string) (func(), bool) { return nil, false }, nil)), bodyMustNotBeRead{t})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), api.OpBusyText) {
		t.Fatalf("got %d %q, want 409 with the busy answer", rec.Code, rec.Body.String())
	}
	if run.staged || run.committed {
		t.Fatal("the import ran while a backup or restore held the server")
	}
}

func TestWorldImportHoldsTheGuardWhileItRuns(t *testing.T) {
	run := &importRun{}
	deps := importGuardDeps(run, trackedGuard(run), nil)
	stage := deps.stage
	deps.stage = func(ctx context.Context, id string, r io.Reader) (string, error) {
		if run.released {
			t.Fatal("the upload was staged outside the guard")
		}
		return stage(ctx, id, r)
	}
	if rec := postImport(worldImportHandler(deps), strings.NewReader("PK\x03\x04...")); rec.Code != http.StatusOK {
		t.Fatalf("import: %d %q", rec.Code, rec.Body.String())
	}
	if !run.staged || !run.committed || !run.commitHeld {
		t.Fatalf("staged=%v committed=%v held at the commit=%v — the commit takes the guard over from the upload", run.staged, run.committed, run.commitHeld)
	}
	if run.committedOn != "n1" {
		t.Fatalf("the commit went to %q, want the node the upload was staged on (n1)", run.committedOn)
	}
	if !run.released {
		t.Fatal("the guard must be released when the import is done")
	}
}

// An import whose snapshot outlasts the request is still running when the
// route answers: the route says so — 202, pending — and leaves the guard to
// it, or a backup or another import could start under it.
func TestWorldImportLeavesTheGuardToAnImportStillRunning(t *testing.T) {
	run := &importRun{}
	rec := postImport(worldImportHandler(importGuardDeps(run, trackedGuard(run),
		status.Error(codes.DeadlineExceeded, "world import still running; the server will be usable once it finishes"))),
		strings.NewReader("PK\x03\x04..."))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d %q, want 202", rec.Code, rec.Body.String())
	}
	var got struct {
		Pending bool `json:"pending"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.Pending {
		t.Fatalf("body %q (%v), want pending", rec.Body.String(), err)
	}
	// Only "pending": a panel tab loaded before this release reads found and
	// active, and would print a world report over a running import (B7b
	// review, M2).
	if body := strings.TrimSpace(rec.Body.String()); body != `{"pending":true}` {
		t.Fatalf("body %s, want exactly %s", body, `{"pending":true}`)
	}
	if run.released {
		t.Fatal("the route let the guard go while the import still ran")
	}
}

// The snapshot's space is checked before the upload is read: a refusal comes
// with the numbers, the upload is not read, nothing is staged, and the guard
// is free again.
func TestWorldImportRefusesAnOverBudgetImportBeforeTheUpload(t *testing.T) {
	run := &importRun{}
	deps := importGuardDeps(run, trackedGuard(run), nil)
	const refusal = "no room for the safety snapshot before importing a world: …"
	deps.preflight = func(context.Context, store.Server) error {
		return status.Error(codes.FailedPrecondition, refusal)
	}
	rec := postImport(worldImportHandler(deps), bodyMustNotBeRead{t})
	if rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != refusal {
		t.Fatalf("got %d %q, want 409 %q", rec.Code, rec.Body.String(), refusal)
	}
	if run.staged || run.committed || !run.released {
		t.Fatalf("staged=%v committed=%v released=%v", run.staged, run.committed, run.released)
	}
}

// An upload the node refuses is answered with the reason; nothing is
// committed, whatever the node may have staged is discarded, and the guard is
// free again.
func TestWorldImportDiscardsAFailedStage(t *testing.T) {
	run := &importRun{}
	deps := importGuardDeps(run, trackedGuard(run), nil)
	deps.stage = func(_ context.Context, _ string, r io.Reader) (string, error) {
		_, _ = io.Copy(io.Discard, r)
		return "n1", errors.New("connection reset")
	}
	rec := postImport(worldImportHandler(deps), strings.NewReader("PK\x03\x04..."))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("got %d %q, want 500", rec.Code, rec.Body.String())
	}
	if run.committed || !run.discarded || run.discardedOn != "n1" || !run.released {
		t.Fatalf("committed=%v discarded=%v on %q released=%v", run.committed, run.discarded, run.discardedOn, run.released)
	}

	// No node resolved: nothing was staged anywhere, nothing to discard.
	run = &importRun{}
	deps = importGuardDeps(run, trackedGuard(run), nil)
	deps.stage = func(context.Context, string, io.Reader) (string, error) { return "", errors.New("unknown node") }
	postImport(worldImportHandler(deps), strings.NewReader("PK\x03\x04..."))
	if run.discarded || !run.released {
		t.Fatalf("discarded=%v released=%v", run.discarded, run.released)
	}
}

// The account's import slot is held like the guard: until the import ends,
// past the answer when it is still running — its staged files and snapshot
// are on disk until then (B7b review, M4).
func TestWorldImportHoldsTheImportSlotUntilTheImportEnds(t *testing.T) {
	run := &importRun{}
	deps := importGuardDeps(run, trackedGuard(run), status.Error(codes.DeadlineExceeded, "world import still running; the server will be usable once it finishes"))
	if rec := postImport(worldImportHandler(deps), strings.NewReader("PK\x03\x04...")); rec.Code != http.StatusAccepted {
		t.Fatalf("got %d %q, want 202", rec.Code, rec.Body.String())
	}
	if ok, reason := deps.limiter.Acquire("a"); ok || reason != "account" {
		t.Fatalf("a second import for the account while the first still runs: ok=%v %q, want refused (account)", ok, reason)
	}
	run.handedOver() // the import ends
	if ok, _ := deps.limiter.Acquire("a"); !ok {
		t.Fatal("the account's slot stayed taken after the import ended")
	}
	// The ended import's release may run again (runAfterSnapshot calls it
	// twice): it must not free the slot the next import now holds.
	run.handedOver()
	if ok, _ := deps.limiter.Acquire("a"); ok {
		t.Fatal("a second release of the ended import freed the next import's slot")
	}
}

// The second phase's refusals reach the owner as written: a server woken
// during the upload, a snapshot that could not be taken.
func TestWorldImportAnswersTheCommitsRefusal(t *testing.T) {
	for _, tc := range []struct {
		err      error
		wantCode int
		wantMsg  string
	}{
		{status.Error(codes.FailedPrecondition, api.WorldImportStoppedFirstText), http.StatusConflict, api.WorldImportStoppedFirstText},
		{status.Error(codes.Unavailable, "node unavailable"), http.StatusServiceUnavailable, "node unavailable"},
		{status.Error(codes.NotFound, "server not found"), http.StatusNotFound, "not found"},
		{errors.New("boom"), http.StatusInternalServerError, "internal error"},
	} {
		run := &importRun{}
		rec := postImport(worldImportHandler(importGuardDeps(run, trackedGuard(run), tc.err)), strings.NewReader("PK\x03\x04..."))
		if rec.Code != tc.wantCode || strings.TrimSpace(rec.Body.String()) != tc.wantMsg {
			t.Errorf("commit answering %v: got %d %q, want %d %q", tc.err, rec.Code, rec.Body.String(), tc.wantCode, tc.wantMsg)
		}
	}
}

// The panel names the account it authorized the upload for; a server of any
// other account under that name — deleted and made again in between — is not
// found, before the upload is read or the guard taken. A panel from before the
// header sends none (B7b delta review 2, minor 4).
func TestWorldImportIsForTheAccountThePanelAuthorized(t *testing.T) {
	for acct, want := range map[string]int{"a": http.StatusOK, "": http.StatusOK, "b": http.StatusNotFound} {
		run := &importRun{}
		taken := false
		deps := importGuardDeps(run, func(string) (func(), bool) { taken = true; return func() {}, true }, nil)
		var body io.Reader = strings.NewReader("PK\x03\x04...")
		if want == http.StatusNotFound {
			body = bodyMustNotBeRead{t}
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/servers/s1/world-import", body)
		req.SetPathValue("id", "s1")
		req.Header.Set("x-api-key", "k")
		if acct != "" {
			req.Header.Set("x-account-id", acct)
		}
		rec := httptest.NewRecorder()
		worldImportHandler(deps)(rec, req)
		if rec.Code != want {
			t.Fatalf("x-account-id %q: got %d %q, want %d", acct, rec.Code, rec.Body.String(), want)
		}
		if want == http.StatusNotFound && (taken || run.staged) {
			t.Fatalf("x-account-id %q: guard taken %v, staged %v — want neither", acct, taken, run.staged)
		}
	}
}
