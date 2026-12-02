package api

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// ---- fakeLogStream: a minimal pb.ControlPlane_StreamServerLogsServer -------
// (= grpc.ServerStreamingServer[pb.LogChunk]) fake. Only Send and Context are
// meaningful for StreamServerLogs; the rest of grpc.ServerStream is never
// invoked by the handler, so they're no-ops.

type fakeLogStream struct {
	ctx context.Context

	mu     sync.Mutex
	chunks []*pb.LogChunk
}

func (f *fakeLogStream) Send(c *pb.LogChunk) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chunks = append(f.chunks, c)
	return nil
}

func (f *fakeLogStream) sent() []*pb.LogChunk {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*pb.LogChunk, len(f.chunks))
	copy(out, f.chunks)
	return out
}

func (f *fakeLogStream) Context() context.Context     { return f.ctx }
func (f *fakeLogStream) SetHeader(metadata.MD) error  { return nil }
func (f *fakeLogStream) SendHeader(metadata.MD) error { return nil }
func (f *fakeLogStream) SetTrailer(metadata.MD)       {}
func (f *fakeLogStream) SendMsg(any) error            { return nil }
func (f *fakeLogStream) RecvMsg(any) error            { return nil }

var _ pb.ControlPlane_StreamServerLogsServer = (*fakeLogStream)(nil)

// ---- syncRouter: deterministic, sleep-free control over the poll loop -----
// Each ServerLogs call is handed to the test on `calls`, and blocks until the
// test sends the canned response back on `resp`. This lets tests drive the
// poll loop tick-by-tick (mutating cache state between calls with a
// guaranteed happens-before via the channel operations) instead of racing
// real timers. Mirrors sseBlockingRouter's gate/entered pattern in
// sselogs_test.go, generalized to a full request/response handshake since
// StreamServerLogs calls ServerLogs repeatedly (not just once).

type streamLogsCall struct {
	cursor string
	tail   int
}

type streamLogsResp struct {
	lines   []string
	cursor  string
	missing bool
	err     error
}

type syncRouter struct {
	fakeRouter
	calls chan streamLogsCall
	resp  chan streamLogsResp
}

func newSyncRouter() *syncRouter {
	return &syncRouter{calls: make(chan streamLogsCall), resp: make(chan streamLogsResp)}
}

func (r *syncRouter) ServerLogs(_ context.Context, _ string, cursor string, tail int) ([]string, string, bool, error) {
	r.calls <- streamLogsCall{cursor, tail}
	resp := <-r.resp
	return resp.lines, resp.cursor, resp.missing, resp.err
}

// callCountRouter just records how many times ServerLogs was invoked --
// used by the binding-gate tests to assert the router is never reached.
type callCountRouter struct {
	fakeRouter
	calls int
}

func (r *callCountRouter) ServerLogs(ctx context.Context, id, cursor string, tail int) ([]string, string, bool, error) {
	r.calls++
	return r.fakeRouter.ServerLogs(ctx, id, cursor, tail)
}

// waitStreamDone waits for the handler goroutine to finish, failing fast
// instead of hanging the test run if a poll-loop bug leaves the handler
// blocked forever on an unconsumed router call.
func waitStreamDone(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("StreamServerLogs did not return within 2s — poll loop likely stuck")
		return nil
	}
}

// ---- Binding gate tests -----------------------------------------------

func TestStreamServerLogsNoBinding(t *testing.T) {
	fd := newFakeDiscord() // no binding for "s1"
	fr := &callCountRouter{}
	s := &Service{discord: fd, router: fr}

	fs := &fakeLogStream{ctx: context.Background()}
	err := s.StreamServerLogs(&pb.StreamServerLogsRequest{ServerId: "s1", Tail: 50}, fs)

	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("no binding: want FailedPrecondition, got %v", err)
	}
	if fr.calls != 0 {
		t.Fatalf("router.ServerLogs must not be called with no binding, got %d calls", fr.calls)
	}
	if len(fs.sent()) != 0 {
		t.Fatalf("no chunk should be sent, got %+v", fs.sent())
	}
}

func TestStreamServerLogsNoBridgeChannel(t *testing.T) {
	fd := newFakeDiscord()
	// Binding exists but has no bridge channel configured — the mandatory
	// addition: a binding without a bridge channel must NOT stream logs.
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1"}
	fr := &callCountRouter{}
	s := &Service{discord: fd, router: fr}

	fs := &fakeLogStream{ctx: context.Background()}
	err := s.StreamServerLogs(&pb.StreamServerLogsRequest{ServerId: "s1", Tail: 50}, fs)

	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("no bridge channel: want FailedPrecondition, got %v", err)
	}
	if fr.calls != 0 {
		t.Fatalf("router.ServerLogs must not be called with no bridge channel, got %d calls", fr.calls)
	}
}

// ---- Backlog / missing / poll-loop tests -------------------------------

func TestStreamServerLogsBacklogTailThenMissingEndsStream(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", BridgeChannelID: "chan1"}
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acc1", State: "running"}}}
	fr := newSyncRouter()
	s := &Service{discord: fd, cache: fc, router: fr, ssePollInterval: time.Millisecond}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fs := &fakeLogStream{ctx: ctx}

	done := make(chan error, 1)
	go func() { done <- s.StreamServerLogs(&pb.StreamServerLogsRequest{ServerId: "s1", Tail: 42}, fs) }()

	// Backlog call: cursor empty, tail forwarded from the request.
	call := <-fr.calls
	if call.cursor != "" || call.tail != 42 {
		t.Fatalf("backlog call: want cursor=\"\" tail=42, got %+v", call)
	}
	fr.resp <- streamLogsResp{lines: []string{"hello"}, cursor: "c1"}

	// Poll call: cursor carried forward, tail=0 (cursor-only from here on).
	call = <-fr.calls
	if call.cursor != "c1" || call.tail != 0 {
		t.Fatalf("poll call: want cursor=c1 tail=0, got %+v", call)
	}
	fr.resp <- streamLogsResp{missing: true}

	if err := waitStreamDone(t, done); err != nil {
		t.Fatalf("StreamServerLogs: %v", err)
	}

	sent := fs.sent()
	if len(sent) != 2 {
		t.Fatalf("want 2 chunks sent, got %d: %+v", len(sent), sent)
	}
	if len(sent[0].Lines) != 1 || sent[0].Lines[0] != "hello" || sent[0].ContainerMissing {
		t.Fatalf("chunk 0 wrong: %+v", sent[0])
	}
	if !sent[1].ContainerMissing {
		t.Fatalf("chunk 1 should carry ContainerMissing=true, got %+v", sent[1])
	}
}

func TestStreamServerLogsContainerMissingOnBacklogNeverEntersLoop(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", BridgeChannelID: "chan1"}
	fr := newSyncRouter()
	// s.cache is intentionally left nil: if the implementation regresses and
	// enters the poll loop after an immediate missing=true backlog, it will
	// nil-deref on s.cache.GetServer and fail this test loudly rather than
	// silently passing.
	s := &Service{discord: fd, router: fr, ssePollInterval: time.Millisecond}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fs := &fakeLogStream{ctx: ctx}

	done := make(chan error, 1)
	go func() { done <- s.StreamServerLogs(&pb.StreamServerLogsRequest{ServerId: "s1", Tail: 10}, fs) }()

	call := <-fr.calls
	if call.cursor != "" {
		t.Fatalf("want backlog call cursor=\"\", got %+v", call)
	}
	fr.resp <- streamLogsResp{missing: true}

	if err := waitStreamDone(t, done); err != nil {
		t.Fatalf("StreamServerLogs: %v", err)
	}

	sent := fs.sent()
	if len(sent) != 1 || !sent[0].ContainerMissing {
		t.Fatalf("want exactly 1 ContainerMissing chunk, got %+v", sent)
	}
}

func TestStreamServerLogsStateFlipEndsStreamAfterNewLines(t *testing.T) {
	fd := newFakeDiscord()
	fd.bindings["s1"] = store.GuildBinding{ServerID: "s1", GuildID: "g1", AccountID: "acc1", BridgeChannelID: "chan1"}
	fc := &fakeCache{m: map[string]store.Server{"s1": {ID: "s1", AccountID: "acc1", State: "running"}}}
	fr := newSyncRouter()
	s := &Service{discord: fd, cache: fc, router: fr, ssePollInterval: time.Millisecond}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fs := &fakeLogStream{ctx: ctx}

	done := make(chan error, 1)
	go func() { done <- s.StreamServerLogs(&pb.StreamServerLogsRequest{ServerId: "s1", Tail: 10}, fs) }()

	// Backlog: some lines, not missing -> enters the poll loop.
	call := <-fr.calls
	if call.cursor != "" {
		t.Fatalf("backlog call: want cursor=\"\", got %+v", call)
	}
	fr.resp <- streamLogsResp{lines: []string{"boot"}, cursor: "c1"}

	// First poll tick: state still running -> router called, new lines.
	call = <-fr.calls
	if call.cursor != "c1" || call.tail != 0 {
		t.Fatalf("poll call: want cursor=c1 tail=0, got %+v", call)
	}
	// Flip state to hibernated BEFORE responding: the channel send below is
	// what the Go memory model orders against — the handler cannot observe
	// this write until it receives on r.resp, and by then it has already
	// finished reading the cache for THIS iteration (it reads state once,
	// synchronously, before ever calling ServerLogs). So the NEXT iteration's
	// GetServer is guaranteed to see "hibernated".
	fc.m["s1"] = store.Server{ID: "s1", AccountID: "acc1", State: "hibernated"}
	fr.resp <- streamLogsResp{lines: []string{"new line"}, cursor: "c2"}

	if err := waitStreamDone(t, done); err != nil {
		t.Fatalf("StreamServerLogs: %v", err)
	}

	sent := fs.sent()
	if len(sent) != 2 {
		t.Fatalf("want 2 chunks (backlog + one poll) before the flip closed the stream, got %d: %+v", len(sent), sent)
	}
	if len(sent[1].Lines) != 1 || sent[1].Lines[0] != "new line" {
		t.Fatalf("second chunk should carry the new poll lines, got %+v", sent[1])
	}
}
