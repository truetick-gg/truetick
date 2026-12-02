package bridge

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---- fakes ------------------------------------------------------------

type streamMsg struct {
	lines   []string
	missing bool
	err     error
}

// fakeStream is fed via a shared channel; it unblocks on ctx.Done() (as a
// real gRPC stream tied to the same ctx would) so a follower's forwarder
// goroutine never leaks past cancellation. ctxDone (if non-nil) is closed
// the first time Recv observes that cancellation — the leak-assertion test
// uses it to prove the follower's ctx subtree really was cancelled.
type fakeStream struct {
	ctx     context.Context
	ch      <-chan streamMsg
	ctxDone chan struct{}
	once    *sync.Once
}

func (s *fakeStream) Recv() ([]string, bool, error) {
	select {
	case m := <-s.ch:
		return m.lines, m.missing, m.err
	case <-s.ctx.Done():
		if s.ctxDone != nil {
			s.once.Do(func() { close(s.ctxDone) })
		}
		return nil, true, s.ctx.Err()
	}
}

// instantEndStream is a LogStream that signals "stream over" on every single
// Recv() call, immediately, with no lines — simulating a stream that dials
// fine but ends right away (e.g. the container's log tail closes instantly).
// Used by the T8 re-dial-floor test: without a floor, runFollower would spin
// state-poll -> dial -> instant-end in a tight loop.
type instantEndStream struct{}

func (instantEndStream) Recv() ([]string, bool, error) { return nil, true, nil }

// fakeCP implements CP with mutex-guarded state the test can flip mid-run,
// plus non-blocking "call happened" signal channels so tests can synchronize
// on real events instead of sleeping.
type fakeCP struct {
	mu                 sync.Mutex
	bindings           []Binding
	state              string
	stateErr           error
	streamErr          error
	streamImmediateEnd bool
	marks              []string

	// wakeOff/wakeErr drive WakeOnJoin. The zero value reports wake-on-join
	// ON — the column's production default (migration 0048).
	wakeOff bool
	wakeErr error

	streamCh    chan streamMsg
	streamDials int32

	// streamCtxDone is closed (once) when any stream handed out by
	// StreamLogs observes its ctx cancellation inside Recv.
	streamCtxDone chan struct{}
	streamOnce    sync.Once

	listCalls  chan struct{}
	stateCalls chan struct{}
	markCalls  chan struct{}
}

func newFakeCP() *fakeCP {
	return &fakeCP{
		streamCh:      make(chan streamMsg, 10),
		streamCtxDone: make(chan struct{}),
		listCalls:     make(chan struct{}, 1000),
		stateCalls:    make(chan struct{}, 1000),
		markCalls:     make(chan struct{}, 1000),
	}
}

func (f *fakeCP) setBindings(b []Binding) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bindings = b
}

func (f *fakeCP) setState(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = s
}

func (f *fakeCP) setStreamImmediateEnd(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.streamImmediateEnd = v
}

func (f *fakeCP) marked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.marks...)
}

func (f *fakeCP) ListBridgeBindings(context.Context) ([]Binding, error) {
	f.mu.Lock()
	out := append([]Binding(nil), f.bindings...)
	f.mu.Unlock()
	nonBlockingSignal(f.listCalls)
	return out, nil
}

func (f *fakeCP) ServerState(_ context.Context, _, _ string) (string, error) {
	f.mu.Lock()
	st, err := f.state, f.stateErr
	f.mu.Unlock()
	nonBlockingSignal(f.stateCalls)
	return st, err
}

func (f *fakeCP) StreamLogs(ctx context.Context, _ string, _ int32) (LogStream, error) {
	f.mu.Lock()
	err := f.streamErr
	immediate := f.streamImmediateEnd
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	atomic.AddInt32(&f.streamDials, 1)
	if immediate {
		return instantEndStream{}, nil
	}
	return &fakeStream{ctx: ctx, ch: f.streamCh, ctxDone: f.streamCtxDone, once: &f.streamOnce}, nil
}

func (f *fakeCP) setWake(off bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wakeOff, f.wakeErr = off, err
}

func (f *fakeCP) WakeOnJoin(_ context.Context, _, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wakeErr != nil {
		return false, f.wakeErr
	}
	return !f.wakeOff, nil
}

func (f *fakeCP) MarkBroken(_ context.Context, serverID string) error {
	f.mu.Lock()
	f.marks = append(f.marks, serverID)
	f.mu.Unlock()
	nonBlockingSignal(f.markCalls)
	return nil
}

func nonBlockingSignal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

type postMsg struct {
	channelID string
	content   string
}

type fakeDiscord struct {
	mu    sync.Mutex
	err   error
	posts chan postMsg
}

func newFakeDiscord() *fakeDiscord {
	return &fakeDiscord{posts: make(chan postMsg, 100)}
}

func (d *fakeDiscord) Post(channelID, content string) error {
	d.mu.Lock()
	err := d.err
	d.mu.Unlock()
	d.posts <- postMsg{channelID, content}
	return err
}

func (d *fakeDiscord) setErr(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.err = err
}

// ---- test helpers -------------------------------------------------------

func waitSignal(t *testing.T, ch <-chan struct{}, timeout time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitPost(t *testing.T, d *fakeDiscord, timeout time.Duration) postMsg {
	t.Helper()
	select {
	case p := <-d.posts:
		return p
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for a Discord post")
		return postMsg{}
	}
}

func assertNoPostWithin(t *testing.T, d *fakeDiscord, window time.Duration) {
	t.Helper()
	select {
	case p := <-d.posts:
		t.Fatalf("unexpected extra post: %+v", p)
	case <-time.After(window):
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !cond() {
		t.Fatalf("condition not met within %s", timeout)
	}
}

// ---- Manager.Run / refresh ----------------------------------------------

func TestRunStartsAndStopsFollowerOnBindingRemoval(t *testing.T) {
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1"}
	cp := newFakeCP()
	cp.setBindings([]Binding{b})
	cp.setState("hibernated") // keeps the follower in the cheap state-poll loop

	d := newFakeDiscord()
	m := New(cp, d)
	m.Refresh = 15 * time.Millisecond
	m.SleepPoll = 3 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)

	// Follower started: it must be polling ServerState.
	waitSignal(t, cp.stateCalls, time.Second, "follower's first ServerState poll")

	if _, ok := m.BindingForChannel("c1"); !ok {
		waitFor(t, time.Second, func() bool {
			_, ok := m.BindingForChannel("c1")
			return ok
		})
	}

	// Binding disappears on the next refresh.
	cp.setBindings(nil)

	// Drain any state-poll signals in flight, then require silence: a
	// polling follower with SleepPoll=3ms would produce many more within
	// 100ms if it were still alive.
	waitFor(t, time.Second, func() bool {
		_, ok := m.BindingForChannel("c1")
		return !ok
	})
	drain(cp.stateCalls)
	select {
	case <-cp.stateCalls:
		t.Fatal("follower kept polling ServerState after its binding was removed")
	case <-time.After(150 * time.Millisecond):
	}
}

func drain(ch chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func TestBindingForChannelAfterRefresh(t *testing.T) {
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1", GuildID: "g1"}
	cp := newFakeCP()
	cp.setBindings([]Binding{b})
	cp.setState("hibernated")

	d := newFakeDiscord()
	m := New(cp, d)
	m.Refresh = 10 * time.Millisecond
	m.SleepPoll = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)

	var got Binding
	waitFor(t, time.Second, func() bool {
		var ok bool
		got, ok = m.BindingForChannel("c1")
		return ok
	})
	if got != b {
		t.Fatalf("BindingForChannel(c1) = %+v, want %+v", got, b)
	}
}

// ---- follower: formatting / batching / sleep-awake / permanent errors --

func TestFollowerPostsFormattedChat(t *testing.T) {
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1"}
	cp := newFakeCP()
	cp.setState("running")

	d := newFakeDiscord()
	m := New(cp, d)
	m.Batch = 15 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.runFollower(ctx, b)

	cp.streamCh <- streamMsg{lines: []string{`[12:34:56] [Server thread/INFO]: <Steve> hello world`}}

	p := waitPost(t, d, time.Second)
	if p.channelID != "c1" || p.content != "**Steve** » hello world" {
		t.Fatalf("post = %+v, want channelID=c1 content=%q", p, "**Steve** » hello world")
	}
}

func TestFollowerBatchesThreeLinesIntoOnePost(t *testing.T) {
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1"}
	cp := newFakeCP()
	cp.setState("running")

	d := newFakeDiscord()
	m := New(cp, d)
	m.Batch = 40 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.runFollower(ctx, b)

	cp.streamCh <- streamMsg{lines: []string{`[12:34:56] [Server thread/INFO]: <Ann> one`}}
	cp.streamCh <- streamMsg{lines: []string{`[12:34:56] [Server thread/INFO]: <Bob> two`}}
	cp.streamCh <- streamMsg{lines: []string{`[12:34:56] [Server thread/INFO]: <Cid> three`}}

	p := waitPost(t, d, time.Second)
	want := "**Ann** » one\n**Bob** » two\n**Cid** » three"
	if p.content != want {
		t.Fatalf("batched post content = %q, want %q", p.content, want)
	}
	// One flush only: no second post should follow shortly after.
	assertNoPostWithin(t, d, 100*time.Millisecond)
}

// TestFollowerAlreadySleepingAtStartPostsNothing pins the H1 fix: a follower
// that has NEVER observed "running" (bot just (re)started, server was
// already sleeping) must post nothing — the old behavior posted the "went to
// sleep" note on first sight of ANY non-running state, which is a stale
// claim on every bot restart for every already-sleeping server (and wrong
// copy for "starting"/"stopped" states too).
func TestFollowerAlreadySleepingAtStartPostsNothing(t *testing.T) {
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1"}
	cp := newFakeCP()
	cp.setState("hibernated")

	d := newFakeDiscord()
	m := New(cp, d)
	m.SleepPoll = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.runFollower(ctx, b)

	// Several sleep-polls tick by (SleepPoll=5ms) — plenty of chances for the
	// old "first sight" bug to fire.
	assertNoPostWithin(t, d, 150*time.Millisecond)
}

// TestFollowerRunningToSleepingPostsSleepNoteOnce pins the H1 fix's other
// half: the sleep note is legitimate and must still fire, but only on an
// OBSERVED running->non-running transition, exactly once, followed by the
// awake note on the next transition back.
func TestFollowerRunningToSleepingPostsSleepNoteOnce(t *testing.T) {
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1"}
	cp := newFakeCP()
	cp.setState("running")

	d := newFakeDiscord()
	m := New(cp, d)
	m.SleepPoll = 5 * time.Millisecond
	m.ReconnectBase = 5 * time.Millisecond // keep T8's re-dial floor out of the way

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.runFollower(ctx, b)

	// Wait until the follower has observed "running" and dialed the stream —
	// no note expected yet.
	waitFor(t, time.Second, func() bool { return atomic.LoadInt32(&cp.streamDials) >= 1 })
	assertNoPostWithin(t, d, 50*time.Millisecond)

	// Flip to sleeping and end the stream — mirrors the container stopping.
	cp.setState("hibernated")
	cp.streamCh <- streamMsg{missing: true}

	p := waitPost(t, d, time.Second)
	wantSleep := "💤 **demo** went to sleep (join to wake it)"
	if p.content != wantSleep {
		t.Fatalf("sleep note = %q, want %q", p.content, wantSleep)
	}

	// Repeated sleep-polls must NOT repeat the note.
	assertNoPostWithin(t, d, 100*time.Millisecond)

	// Flip back to running: expect the awake note, then a stream re-dial.
	cp.setState("running")

	p2 := waitPost(t, d, time.Second)
	wantAwake := "☀️ **demo** is awake"
	if p2.content != wantAwake {
		t.Fatalf("awake note = %q, want %q", p2.content, wantAwake)
	}

	waitFor(t, time.Second, func() bool {
		return atomic.LoadInt32(&cp.streamDials) >= 2
	})
}

func TestFollowerPermanentPostErrorMarksBrokenAndExits(t *testing.T) {
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1"}
	cp := newFakeCP()
	cp.setState("running")

	permErr := errors.New("discord 403 forbidden")
	d := newFakeDiscord()
	d.setErr(permErr)

	m := New(cp, d)
	m.Batch = 10 * time.Millisecond
	m.Permanent = func(err error) bool { return errors.Is(err, permErr) }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		m.runFollower(ctx, b)
		close(done)
	}()

	cp.streamCh <- streamMsg{lines: []string{`[12:34:56] [Server thread/INFO]: <Steve> hi`}}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("follower did not exit after a permanent Post error")
	}

	marked := cp.marked()
	if len(marked) != 1 || marked[0] != "s1" {
		t.Fatalf("MarkBroken calls = %v, want exactly [s1]", marked)
	}
}

// TestPermanentPostErrorCancelsFollowerSubtree is the goroutine-leak
// assertion: when a follower exits on its own (permanent Post error), the
// ctx subtree spawn created for it must be cancelled by spawn itself — the
// parent ctx is deliberately NEVER cancelled here, so only spawn's
// defer-cancel can unblock the forwarder goroutine parked in stream.Recv().
// Removing that defer makes this test fail at the streamCtxDone wait.
func TestPermanentPostErrorCancelsFollowerSubtree(t *testing.T) {
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1"}
	cp := newFakeCP()
	cp.setState("running")

	permErr := errors.New("discord 404 unknown channel")
	d := newFakeDiscord()
	d.setErr(permErr)

	m := New(cp, d)
	m.Batch = 10 * time.Millisecond
	m.Permanent = func(err error) bool { return errors.Is(err, permErr) }

	// Go through the Manager's own spawn path (where the fix lives), with a
	// root ctx that stays alive for the whole test — no teardown cancel.
	m.spawn(context.Background(), b)

	cp.streamCh <- streamMsg{lines: []string{`[12:34:56] [Server thread/INFO]: <Steve> hi`}}

	// Follower reached the permanent-error exit...
	waitSignal(t, cp.markCalls, 2*time.Second, "MarkBroken on permanent post error")

	// ...and its ctx subtree must be cancelled, unblocking the forwarder's
	// pending Recv. Without spawn's defer-cancel this never fires.
	select {
	case <-cp.streamCtxDone:
	case <-time.After(2 * time.Second):
		t.Fatal("forwarder still blocked in stream.Recv — follower subtree ctx was never cancelled (goroutine leak)")
	}
}

// TestFollowerRedialFloorBoundsHotLoop pins the T8 fix: a stream that dials
// fine but ends instantly (no lines, no error — just "over" immediately)
// while ServerState keeps reporting "running" must NOT hot-loop
// ServerState/StreamLogs RPCs. runFollower must wait at least
// Manager.ReconnectBase between "stream ended" and re-checking state, and
// that wait must still be interruptible via ctx.
func TestFollowerRedialFloorBoundsHotLoop(t *testing.T) {
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1"}
	cp := newFakeCP()
	cp.setState("running")
	cp.setStreamImmediateEnd(true)

	d := newFakeDiscord()
	m := New(cp, d)
	m.ReconnectBase = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		m.runFollower(ctx, b)
		close(done)
	}()

	// Without the re-dial floor this would hot-loop thousands of times in
	// 200ms; with a 20ms floor it's bounded to roughly 200/20 = 10 dials —
	// generously capped here to keep the assertion robust to scheduling jitter.
	time.Sleep(200 * time.Millisecond)
	dials := atomic.LoadInt32(&cp.streamDials)
	if dials == 0 {
		t.Fatal("expected at least one StreamLogs dial")
	}
	if dials > 20 {
		t.Fatalf("re-dial floor missing (or too small): %d StreamLogs calls in 200ms with ReconnectBase=20ms", dials)
	}

	// ctx cancel must interrupt the floor sleep promptly, not block for it.
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("runFollower did not exit promptly after ctx cancel — the re-dial floor sleep must be interruptible")
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("ctx cancel took too long to interrupt the floor sleep: %s", elapsed)
	}
}

// ---- formatEvent / escapeMD (unit) --------------------------------------

func TestFormatEvent(t *testing.T) {
	cases := []struct {
		name string
		ev   Event
		want string
	}{
		{"chat", Event{Kind: KindChat, Player: "Steve", Text: "hello world"}, "**Steve** » hello world"},
		{"join", Event{Kind: KindJoin, Player: "Steve"}, "➕ **Steve** joined"},
		{"leave", Event{Kind: KindLeave, Player: "Steve"}, "➖ **Steve** left"},
		{"death", Event{Kind: KindDeath, Player: "Steve", Text: "was slain by Zombie"}, "☠️ **Steve** was slain by Zombie"},
		{
			"chat escapes markdown in player and text",
			Event{Kind: KindChat, Player: "AB_cd", Text: "*bold* _ital_ ~~strike~~ | > \\e"},
			"**AB\\_cd** » \\*bold\\* \\_ital\\_ \\~\\~strike\\~\\~ \\| \\> \\\\e",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatEvent(tc.ev); got != tc.want {
				t.Errorf("formatEvent(%+v) = %q, want %q", tc.ev, got, tc.want)
			}
		})
	}
}

func TestEscapeMD(t *testing.T) {
	in := "a\\b*c_d~e`f|g>h"
	want := "a\\\\b\\*c\\_d\\~e\\`f\\|g\\>h"
	if got := escapeMD(in); got != want {
		t.Fatalf("escapeMD(%q) = %q, want %q", in, got, want)
	}
}

// ---- sleep note: no wake promise the edge won't keep ----------------------

// TestSleepNoteRespectsWakeOnJoin: a join wakes a sleeping server only when
// its owner left wake-on-join on — the edge refuses the wake otherwise
// (cmd/controlplane wakeJoinBlocked) — so "join to wake it" is posted for a
// hibernated server with the flag on, and for nothing else. A state that is
// not sleep (install/start trouble) is not announced as sleep either.
func TestSleepNoteRespectsWakeOnJoin(t *testing.T) {
	cases := []struct {
		name        string
		state       string
		wakeOnJoin  bool
		wakeKnown   bool
		promise     bool   // invites a join
		sleep       bool   // says the server went to sleep
		mustContain string // the honest alternative, when there is one
	}{
		{"hibernated, wake on", "hibernated", true, true, true, true, ""},
		{"hibernated, wake off", "hibernated", false, true, false, true, "starts it from the panel"},
		{"hibernated, flag unreadable", "hibernated", true, false, false, true, ""},
		{"start failed", "start_failed", true, true, false, false, "offline"},
		{"installing", "installing", true, true, false, false, "offline"},
		{"install failed", "install_failed", true, true, false, false, "offline"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sleepNote("my_host", tc.state, tc.wakeOnJoin, tc.wakeKnown)
			if !strings.Contains(got, `**my\_host**`) {
				t.Fatalf("note %q must name the escaped host", got)
			}
			if p := strings.Contains(got, "join to wake"); p != tc.promise {
				t.Fatalf("note %q: join promise = %v, want %v", got, p, tc.promise)
			}
			if s := strings.Contains(got, "went to sleep"); s != tc.sleep {
				t.Fatalf("note %q: claims sleep = %v, want %v", got, s, tc.sleep)
			}
			if tc.mustContain != "" && !strings.Contains(got, tc.mustContain) {
				t.Fatalf("note %q must say %q", got, tc.mustContain)
			}
		})
	}
}

// startFollowerAndStop runs a follower against a running server, waits for
// its first stream dial, then moves the server to state and ends the stream —
// the container going away underneath the follower.
func startFollowerAndStop(t *testing.T, cp *fakeCP, d *fakeDiscord, state string) {
	t.Helper()
	b := Binding{ServerID: "s1", ChannelID: "c1", Hostname: "demo", AccountID: "a1"}
	cp.setState("running")
	m := New(cp, d)
	m.SleepPoll = 5 * time.Millisecond
	m.ReconnectBase = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.runFollower(ctx, b)
	waitFor(t, time.Second, func() bool { return atomic.LoadInt32(&cp.streamDials) >= 1 })
	cp.setState(state)
	cp.streamCh <- streamMsg{missing: true}
}

// TestFollowerSleepNoteWakeOffMakesNoJoinPromise: the follower reads the flag
// when the server goes to sleep and does not invite joins the edge would kick.
func TestFollowerSleepNoteWakeOffMakesNoJoinPromise(t *testing.T) {
	cp := newFakeCP()
	cp.setWake(true, nil) // owner turned wake-on-join off
	d := newFakeDiscord()
	startFollowerAndStop(t, cp, d, "hibernated")

	p := waitPost(t, d, time.Second)
	if strings.Contains(p.content, "join to wake") || !strings.Contains(p.content, "went to sleep") {
		t.Fatalf("wake-off sleep note = %q, want a sleep note with no join promise", p.content)
	}
}

// TestFollowerSleepNoteUnreadableWakeFlagMakesNoClaim: a failed flag read is
// not evidence either way, so the note promises nothing.
func TestFollowerSleepNoteUnreadableWakeFlagMakesNoClaim(t *testing.T) {
	cp := newFakeCP()
	cp.setWake(false, errors.New("control plane unavailable"))
	d := newFakeDiscord()
	startFollowerAndStop(t, cp, d, "hibernated")

	p := waitPost(t, d, time.Second)
	if strings.Contains(p.content, "join to wake") || strings.Contains(p.content, "panel") {
		t.Fatalf("note with an unreadable wake flag = %q, want no claim about how it wakes", p.content)
	}
}

// TestFollowerWaitsOutStoppingBeforeTheNote: "stopping" is a step on the way,
// not where the server ends up — the note waits for the settled state, so a
// stop that ends in sleep is still announced as sleep with the wake rule.
func TestFollowerWaitsOutStoppingBeforeTheNote(t *testing.T) {
	cp := newFakeCP()
	d := newFakeDiscord()
	startFollowerAndStop(t, cp, d, "stopping")

	assertNoPostWithin(t, d, 60*time.Millisecond)
	cp.setState("hibernated")
	p := waitPost(t, d, time.Second)
	if want := "💤 **demo** went to sleep (join to wake it)"; p.content != want {
		t.Fatalf("note after stopping→hibernated = %q, want %q", p.content, want)
	}
}

// TestFollowerStartFailedNoteClaimsNoSleep: a server that settled in a state
// other than sleep is offline, and a join will not bring it back.
func TestFollowerStartFailedNoteClaimsNoSleep(t *testing.T) {
	cp := newFakeCP()
	d := newFakeDiscord()
	startFollowerAndStop(t, cp, d, "start_failed")

	p := waitPost(t, d, time.Second)
	if strings.Contains(p.content, "join to wake") || strings.Contains(p.content, "went to sleep") {
		t.Fatalf("start_failed note = %q, want no sleep or wake claim", p.content)
	}
}
