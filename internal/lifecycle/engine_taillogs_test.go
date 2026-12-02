package lifecycle

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

// fakeLogLine is one line of a container's output with the daemon-side
// timestamp `docker logs --timestamps` prefixes it with.
type fakeLogLine struct {
	ts   time.Time
	text string
}

// fakeDockerLogs serves GET /v*/containers/{name}/logs the way dockerd does
// for a non-TTY container: stdcopy-multiplexed frames, a fixed-width
// RFC3339Nano timestamp per line, and dockerd's tail/since semantics — tail=N
// is the last N lines, tail=0 is NO lines at all (what `docker logs --tail 0`
// prints; re-measured against a live itzg container on 2026-09-23), an empty
// or "all" tail is everything, and since= keeps lines at or after it.
type fakeDockerLogs struct {
	mu    sync.Mutex
	lines []fakeLogLine
}

func (f *fakeDockerLogs) add(ts time.Time, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lines = append(f.lines, fakeLogLine{ts, text})
}

func (f *fakeDockerLogs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/logs") {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	out := append([]fakeLogLine(nil), f.lines...)
	f.mu.Unlock()

	q := r.URL.Query()
	if s := q.Get("since"); s != "" {
		// The client sends since as "<unix seconds>.<nanoseconds>".
		secStr, nsecStr, _ := strings.Cut(s, ".")
		sec, _ := strconv.ParseInt(secStr, 10, 64)
		nsec, _ := strconv.ParseInt(nsecStr, 10, 64)
		since := time.Unix(sec, nsec)
		var kept []fakeLogLine
		for _, l := range out {
			if !l.ts.Before(since) {
				kept = append(kept, l)
			}
		}
		out = kept
	}
	if t := q.Get("tail"); t != "" && t != "all" {
		if n, err := strconv.Atoi(t); err == nil && n >= 0 && n < len(out) {
			out = out[len(out)-n:]
		}
	}

	w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
	sw := stdcopy.NewStdWriter(w, stdcopy.Stdout)
	for _, l := range out {
		fmt.Fprintf(sw, "%s %s\n", l.ts.UTC().Format("2006-01-02T15:04:05.000000000Z07:00"), l.text)
	}
}

// newTestDockerEngine points the real dockerEngine at h over plain HTTP, so
// TailLogs runs its production code path (ContainerLogs + StdCopy + parse).
func newTestDockerEngine(t *testing.T, h http.Handler) *dockerEngine {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cli, err := client.NewClientWithOpts(
		client.WithHost("tcp://"+srv.Listener.Addr().String()),
		client.WithVersion("1.47"),
	)
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return &dockerEngine{cli: cli}
}

// TestDockerTailLogsTailZeroAnchorsCursor pins tail 0 as "no backlog, follow
// from now". The Discord bridge follower streams with tail 0; before the fix
// dockerd answered that with zero lines, the cursor stayed "", and every
// later cursor-poll was another tail-0 read — so the stream never delivered a
// single line on any engine (live container, 2026-09-23: 81 lines printed in
// 60s, 0 delivered).
func TestDockerTailLogsTailZeroAnchorsCursor(t *testing.T) {
	ctx := context.Background()
	done := time.Date(2026, 9, 22, 23, 8, 47, 370543507, time.UTC)
	fd := &fakeDockerLogs{}
	fd.add(done.Add(-time.Second), `[23:08:46 INFO]: Preparing level "world"`)
	fd.add(done, `[23:08:47 INFO]: Done (15.185s)! For help, type "help"`)
	e := newTestDockerEngine(t, fd)

	lines, cursor, missing, err := e.TailLogs(ctx, "mc_s1", "", 0)
	if err != nil || missing {
		t.Fatalf("TailLogs(tail 0): err=%v missing=%v", err, missing)
	}
	if len(lines) != 0 {
		t.Fatalf("tail 0 must not replay backlog, got %q", lines)
	}
	if cursor != "2026-09-22T23:08:47.370543507Z" {
		t.Fatalf("tail 0 must anchor the cursor at the newest line, got cursor %q", cursor)
	}

	// Output printed after the anchor reaches the next cursor poll.
	fd.add(done.Add(84*time.Second), `[23:10:11 INFO]: B14Cap joined the game`)
	lines, _, _, err = e.TailLogs(ctx, "mc_s1", cursor, 0)
	if err != nil {
		t.Fatalf("cursor poll: %v", err)
	}
	if len(lines) != 1 || lines[0] != `[23:10:11 INFO]: B14Cap joined the game` {
		t.Fatalf("cursor poll after a tail-0 anchor = %q, want exactly the new line", lines)
	}
}

// TestDockerTailLogsTailZeroOnEmptyLogNeverReplays covers the anchor's edge: a
// container that has printed nothing yet leaves nothing to anchor on, so the
// cursor stays empty — and the next tail-0 read must anchor again rather than
// hand the caller everything printed meanwhile (the bridge would post it).
func TestDockerTailLogsTailZeroOnEmptyLogNeverReplays(t *testing.T) {
	ctx := context.Background()
	fd := &fakeDockerLogs{}
	e := newTestDockerEngine(t, fd)

	lines, cursor, _, err := e.TailLogs(ctx, "mc_s1", "", 0)
	if err != nil || len(lines) != 0 || cursor != "" {
		t.Fatalf("empty log, tail 0: lines=%q cursor=%q err=%v; want none, \"\", nil", lines, cursor, err)
	}

	t0 := time.Date(2026, 9, 22, 23, 8, 40, 0, time.UTC)
	fd.add(t0, `[23:08:40 INFO]: Starting minecraft server version 1.21.11`)
	fd.add(t0.Add(7*time.Second), `[23:08:47 INFO]: Done (15.185s)! For help, type "help"`)
	lines, cursor, _, err = e.TailLogs(ctx, "mc_s1", cursor, 0)
	if err != nil {
		t.Fatalf("second tail-0 read: %v", err)
	}
	if len(lines) != 0 {
		t.Fatalf("a tail-0 read must never replay backlog, got %q", lines)
	}
	if cursor != "2026-09-22T23:08:47.000000000Z" {
		t.Fatalf("second tail-0 read must anchor on the newest line, got cursor %q", cursor)
	}
}

// recordingDockerLogs is fakeDockerLogs that also keeps the query of every
// logs request, so a test can assert what TailLogs asked dockerd for — the
// cost of a read is decided by that query, not by what comes back.
type recordingDockerLogs struct {
	*fakeDockerLogs
	mu      sync.Mutex
	queries []url.Values
}

func (r *recordingDockerLogs) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.queries = append(r.queries, req.URL.Query())
	r.mu.Unlock()
	r.fakeDockerLogs.ServeHTTP(w, req)
}

func (r *recordingDockerLogs) last(t *testing.T) url.Values {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queries) == 0 {
		t.Fatal("TailLogs sent no logs request")
	}
	return r.queries[len(r.queries)-1]
}

// TestDockerTailLogsIncrementalReadIsBounded pins the cost of a cursor poll.
// An empty tail is "all" to dockerd (daemon/logs.go: strconv.Atoi("") fails,
// tail becomes -1), which opens every rotated json-file log from byte 0 and
// decodes each entry before since= drops it (loggerutils getTailFiles with
// nLines <= 0, then forwarder.Do) — up to 150 MB (max-size 50m × max-file 3)
// per poll, once a second for every bridged server, in a dockerd that no
// container's --cpus limit covers. A bounded tail makes dockerd read ~2000
// lines backwards instead; parseTimestampedLogs keeps at most 2000 lines
// anyway, so what a poll returns does not change.
func TestDockerTailLogsIncrementalReadIsBounded(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC)
	fd := &recordingDockerLogs{fakeDockerLogs: &fakeDockerLogs{}}
	fd.add(t0, "one")
	fd.add(t0.Add(time.Second), "two")
	e := newTestDockerEngine(t, fd)

	// The anchor read (tail 0) and a first load (tail N) keep their queries.
	_, cursor, _, err := e.TailLogs(ctx, "mc_s1", "", 0)
	if err != nil {
		t.Fatalf("anchor read: %v", err)
	}
	if got := fd.last(t).Get("tail"); got != "1" {
		t.Fatalf("anchor read sent tail=%q, want 1", got)
	}
	if _, _, _, err := e.TailLogs(ctx, "mc_s1", "", 2); err != nil {
		t.Fatalf("first load: %v", err)
	}
	if got := fd.last(t).Get("tail"); got != "2" {
		t.Fatalf("first load with tail 2 sent tail=%q, want 2", got)
	}

	// The cursor poll: since= plus a tail equal to the parser's 2000-line cap.
	fd.add(t0.Add(2*time.Second), "three")
	lines, next, _, err := e.TailLogs(ctx, "mc_s1", cursor, 0)
	if err != nil {
		t.Fatalf("cursor poll: %v", err)
	}
	q := fd.last(t)
	if q.Get("since") == "" {
		t.Fatalf("cursor poll sent no since=: %v", q)
	}
	if got := q.Get("tail"); got != "2000" {
		t.Fatalf("cursor poll sent tail=%q, want 2000 (an empty tail makes dockerd decode the whole log)", got)
	}
	if len(lines) != 1 || lines[0] != "three" || next != "2026-09-23T10:00:02.000000000Z" {
		t.Fatalf("cursor poll = %q cursor %q, want [three] at 10:00:02", lines, next)
	}
}

// A poll that finds more than 2000 new lines returns the newest 2000 with the
// bound in place, exactly as the parser's cap did before it, and the cursor
// still moves to the newest line.
func TestDockerTailLogsIncrementalReadKeepsNewest2000(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC)
	fd := &fakeDockerLogs{}
	fd.add(t0, "anchor")
	e := newTestDockerEngine(t, fd)
	_, cursor, _, err := e.TailLogs(ctx, "mc_s1", "", 0)
	if err != nil {
		t.Fatalf("anchor read: %v", err)
	}
	for i := 1; i <= 2500; i++ {
		fd.add(t0.Add(time.Duration(i)*time.Millisecond), fmt.Sprintf("line %d", i))
	}
	lines, next, _, err := e.TailLogs(ctx, "mc_s1", cursor, 0)
	if err != nil {
		t.Fatalf("cursor poll: %v", err)
	}
	if len(lines) != 2000 || lines[0] != "line 501" || lines[1999] != "line 2500" {
		t.Fatalf("cursor poll returned %d lines (%q … %q), want line 501 … line 2500", len(lines), lines[0], lines[len(lines)-1])
	}
	if next != "2026-09-23T10:00:02.500000000Z" {
		t.Fatalf("cursor = %q, want the newest line's timestamp", next)
	}
}

// TestDockerTailLogsPositiveTailUnchanged pins that only tail 0 changed: a
// first load with tail N still returns the last N lines.
func TestDockerTailLogsPositiveTailUnchanged(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 9, 22, 23, 8, 40, 0, time.UTC)
	fd := &fakeDockerLogs{}
	fd.add(t0, "one")
	fd.add(t0.Add(time.Second), "two")
	fd.add(t0.Add(2*time.Second), "three")
	e := newTestDockerEngine(t, fd)

	lines, cursor, _, err := e.TailLogs(ctx, "mc_s1", "", 2)
	if err != nil {
		t.Fatalf("TailLogs(tail 2): %v", err)
	}
	if len(lines) != 2 || lines[0] != "two" || lines[1] != "three" {
		t.Fatalf("tail 2 = %q, want [two three]", lines)
	}
	if cursor != "2026-09-22T23:08:42.000000000Z" {
		t.Fatalf("cursor = %q, want the last line's timestamp", cursor)
	}
}
