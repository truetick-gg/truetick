package install

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

type fakeStates struct {
	mu     sync.Mutex
	states map[string]lifecycle.State
	errs   map[string]string
	errLog []string // every SetServerInstallError message, in order
}

func newFakeStates() *fakeStates {
	return &fakeStates{states: map[string]lifecycle.State{}, errs: map[string]string{}}
}
func (f *fakeStates) SetState(id string, s lifecycle.State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.states[id] = s
}
func (f *fakeStates) SetServerInstallError(_ context.Context, id, msg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[id] = msg
	f.errLog = append(f.errLog, msg)
	return nil
}
func (f *fakeStates) state(id string) lifecycle.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.states[id]
}
func (f *fakeStates) errOf(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.errs[id]
}

// fakeSpecs can optionally block Spec until a gate channel is closed/sent.
type fakeSpecs struct {
	failSpec bool
	gate     chan struct{} // if non-nil, Spec blocks until a value is received
}

func (f *fakeSpecs) Spec(_ context.Context, srv store.Server, port int, setupOnly bool) (lifecycle.ContainerSpec, error) {
	if f.gate != nil {
		<-f.gate
	}
	if f.failSpec {
		return lifecycle.ContainerSpec{}, errors.New("spec boom")
	}
	env := map[string]string{"X": "1"}
	if setupOnly {
		env["SETUP_ONLY"] = "true"
	}
	return lifecycle.ContainerSpec{Name: srv.Container, HostPort: port, Env: env}, nil
}

var testSrv = store.Server{
	ID: "s1", Container: "mc_s1", Addr: "127.0.0.1:25601",
	ModpackPlatform: "MODRINTH", ModpackRef: "pack", ModpackVersion: "v1", RamMB: 6144,
	State: "installing",
}

func waitDone(t *testing.T, i *Installer, id string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !i.Active(id) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("installer did not finish")
}

func TestInstallSuccess(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	st := newFakeStates()
	eng.SetWaitResult("mc_s1", 0, nil)
	i := New(eng, &fakeSpecs{}, st, 2, time.Minute)

	if !i.Begin(testSrv) {
		t.Fatal("Begin should return true on first call")
	}
	waitDone(t, i, "s1")

	if st.state("s1") != lifecycle.StateHibernated {
		t.Fatalf("state = %v, want hibernated", st.state("s1"))
	}
	if st.errOf("s1") != "" {
		t.Fatalf("install error should be cleared, got %q", st.errOf("s1"))
	}
	spec, ok := eng.Created("mc_s1")
	if !ok {
		t.Fatal("runnable container not created")
	}
	if spec.Env["SETUP_ONLY"] != "" {
		t.Fatal("final container must not carry SETUP_ONLY")
	}
}

func TestInstallFailureKeepsLogsTail(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	st := newFakeStates()
	eng.SetWaitResult("mc_s1", 2, nil)
	eng.SetLogs("mc_s1", "ERROR could not resolve modpack")
	i := New(eng, &fakeSpecs{}, st, 2, time.Minute)

	if !i.Begin(testSrv) {
		t.Fatal("Begin should return true on first call")
	}
	waitDone(t, i, "s1")

	if st.state("s1") != lifecycle.StateInstallFailed {
		t.Fatalf("state = %v, want install_failed", st.state("s1"))
	}
	if st.errOf("s1") == "" {
		t.Fatal("install error must carry the log tail")
	}
}

// A new attempt clears the previous reason before it can fail: on an agent the
// failure report is one-shot, so a lost report must leave an empty reason, not
// the last attempt's.
func TestInstallClearsPreviousErrorFirst(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	st := newFakeStates()
	st.errs["s1"] = "old attempt: 404"
	eng.SetWaitResult("mc_s1", 1, nil)
	eng.SetLogs("mc_s1", "new failure")
	i := New(eng, &fakeSpecs{}, st, 2, time.Minute)

	if !i.Begin(testSrv) {
		t.Fatal("Begin should return true on first call")
	}
	waitDone(t, i, "s1")

	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.errLog) != 2 || st.errLog[0] != "" || !strings.Contains(st.errLog[1], "new failure") {
		t.Fatalf("errLog = %q, want [\"\", <new failure>]", st.errLog)
	}
}

// itzg paints every log line with ANSI colors; the tail is shown to the
// customer verbatim, so the recorded error must carry the text, not the codes.
func TestInstallFailureStripsANSI(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	st := newFakeStates()
	eng.SetWaitResult("mc_s1", 1, nil)
	eng.SetLogs("mc_s1", "\x1b[1;31m[mc-image-helper] ERROR : 404 Not Found\n\x1b[0;39m[init] [ERROR] Failed to auto-install CurseForge modpack")
	i := New(eng, &fakeSpecs{}, st, 2, time.Minute)

	if !i.Begin(testSrv) {
		t.Fatal("Begin should return true on first call")
	}
	waitDone(t, i, "s1")

	got := st.errOf("s1")
	if strings.Contains(got, "\x1b") {
		t.Fatalf("install error still carries ANSI escapes: %q", got)
	}
	if !strings.Contains(got, "[mc-image-helper] ERROR : 404 Not Found\n[init] [ERROR] Failed to auto-install CurseForge modpack") {
		t.Fatalf("install error lost the log text: %q", got)
	}
}

func TestInstallSpecErrorFails(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	st := newFakeStates()
	i := New(eng, &fakeSpecs{failSpec: true}, st, 2, time.Minute)

	if !i.Begin(testSrv) {
		t.Fatal("Begin should return true on first call")
	}
	waitDone(t, i, "s1")

	if st.state("s1") != lifecycle.StateInstallFailed {
		t.Fatalf("state = %v, want install_failed", st.state("s1"))
	}
}

// TestInstallBlockedByAdmitGate verifies M-3: a SETUP_ONLY install consumes
// disk/CPU/RAM, so it must pass the same economic/disk admission as a wake. When
// the gate denies (e.g. non-positive balance), the install fails WITHOUT creating
// any container — no free resources for an unfunded/unverified account.
func TestInstallBlockedByAdmitGate(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	st := newFakeStates()
	i := New(eng, &fakeSpecs{}, st, 2, time.Minute)
	i.SetAdmit(func(store.Server) error { return lifecycle.ErrInsufficientBalance })

	if !i.Begin(testSrv) {
		t.Fatal("Begin should return true on first call")
	}
	waitDone(t, i, "s1")

	if st.state("s1") != lifecycle.StateInstallFailed {
		t.Fatalf("state = %v, want install_failed (admission denied)", st.state("s1"))
	}
	if st.errOf("s1") == "" {
		t.Fatal("install error must carry the admission reason")
	}
	if _, ok := eng.Created("mc_s1"); ok {
		t.Fatal("no container must be created when install admission is denied")
	}
}

// A nil/permissive admit gate must not change install behaviour.
func TestInstallAdmitAllowsWhenPermitted(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	st := newFakeStates()
	eng.SetWaitResult("mc_s1", 0, nil)
	i := New(eng, &fakeSpecs{}, st, 2, time.Minute)
	i.SetAdmit(func(store.Server) error { return nil })

	if !i.Begin(testSrv) {
		t.Fatal("Begin should return true on first call")
	}
	waitDone(t, i, "s1")
	if st.state("s1") != lifecycle.StateHibernated {
		t.Fatalf("state = %v, want hibernated (admit permitted)", st.state("s1"))
	}
}

// TestBeginIsExclusive verifies that a second Begin for the same server while
// an install is in flight is a no-op (returns false, no competing goroutine).
func TestBeginIsExclusive(t *testing.T) {
	eng := lifecycle.NewFakeEngine()
	eng.SetWaitResult("mc_s1", 0, nil)
	st := newFakeStates()

	gate := make(chan struct{})
	specs := &fakeSpecs{gate: gate}
	i := New(eng, specs, st, 2, time.Minute)

	if !i.Begin(testSrv) {
		t.Fatal("first Begin should return true")
	}
	if i.Begin(testSrv) {
		t.Fatal("second Begin while install in flight must return false")
	}

	// Release the gate so the install can proceed.
	close(gate)
	waitDone(t, i, "s1")

	if st.state("s1") != lifecycle.StateHibernated {
		t.Fatalf("state = %v, want hibernated", st.state("s1"))
	}
}

// blockingEngine wraps the fakeEngine interface but overrides Wait to block
// until the context is cancelled — simulates a stuck installer for timeout tests.
type blockingEngine struct {
	lifecycle.Engine
	// underlying is kept separately so tests can call Removed() etc.
	underlying interface {
		Removed(string) bool
	}
}

func (b *blockingEngine) Wait(ctx context.Context, _ string) (int64, error) {
	<-ctx.Done()
	return -1, ctx.Err()
}

// TestInstallTimeoutRemovesContainer verifies that when Wait times out the
// installer container is forcibly removed (honesty invariant: install_failed
// must not leave a running container over-committing the node).
func TestInstallTimeoutRemovesContainer(t *testing.T) {
	base := lifecycle.NewFakeEngine()
	eng := &blockingEngine{Engine: base, underlying: base}
	st := newFakeStates()
	i := New(eng, &fakeSpecs{}, st, 2, 50*time.Millisecond)

	if !i.Begin(testSrv) {
		t.Fatal("Begin should return true")
	}
	waitDone(t, i, "s1")

	if st.state("s1") != lifecycle.StateInstallFailed {
		t.Fatalf("state = %v, want install_failed", st.state("s1"))
	}
	if !base.Removed("mc_s1") {
		t.Fatal("installer container must be removed after timeout")
	}
}

// concurrencyCountingSpecs tracks how many Spec calls are running concurrently.
// It blocks each call until released via the gate channel, letting the test
// observe whether two calls overlap.
type concurrencyCountingSpecs struct {
	mu      sync.Mutex
	current int
	peak    int
	gate    chan struct{}
}

func (c *concurrencyCountingSpecs) Spec(_ context.Context, srv store.Server, port int, setupOnly bool) (lifecycle.ContainerSpec, error) {
	c.mu.Lock()
	c.current++
	if c.current > c.peak {
		c.peak = c.current
	}
	c.mu.Unlock()

	<-c.gate // block until test releases

	c.mu.Lock()
	c.current--
	c.mu.Unlock()

	env := map[string]string{"X": "1"}
	if setupOnly {
		env["SETUP_ONLY"] = "true"
	}
	return lifecycle.ContainerSpec{Name: srv.Container, HostPort: port, Env: env}, nil
}

func (c *concurrencyCountingSpecs) peakConcurrency() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peak
}

// TestMaxConcurrentSerializes checks that with maxConcurrent=1 no two Spec
// calls ever run concurrently, even when two servers are queued.
func TestMaxConcurrentSerializes(t *testing.T) {
	srv2 := store.Server{
		ID: "s2", Container: "mc_s2", Addr: "127.0.0.1:25602",
		ModpackPlatform: "MODRINTH", ModpackRef: "pack2", ModpackVersion: "v1", RamMB: 6144,
		State: "installing",
	}

	eng := lifecycle.NewFakeEngine()
	eng.SetWaitResult("mc_s1", 0, nil)
	eng.SetWaitResult("mc_s2", 0, nil)
	st := newFakeStates()

	// Buffered channel: 4 releases (s1: setup+runnable, s2: setup+runnable).
	// We pre-fill all 4 so the installs run to completion without deadlock.
	specs := &concurrencyCountingSpecs{gate: make(chan struct{}, 4)}
	for range 4 {
		specs.gate <- struct{}{}
	}

	i := New(eng, specs, st, 1, time.Minute) // maxConcurrent=1

	if !i.Begin(testSrv) {
		t.Fatal("Begin s1 should return true")
	}
	if !i.Begin(srv2) {
		t.Fatal("Begin s2 should return true (different server)")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !i.Active("s1") && !i.Active("s2") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if i.Active("s1") || i.Active("s2") {
		t.Fatal("installs did not finish in time")
	}

	if st.state("s1") != lifecycle.StateHibernated {
		t.Fatalf("s1 state = %v, want hibernated", st.state("s1"))
	}
	if st.state("s2") != lifecycle.StateHibernated {
		t.Fatalf("s2 state = %v, want hibernated", st.state("s2"))
	}
	if peak := specs.peakConcurrency(); peak > 1 {
		t.Fatalf("peak concurrent Spec calls = %d, want ≤1 (maxConcurrent=1)", peak)
	}
}
