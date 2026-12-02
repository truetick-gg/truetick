package billing

import (
	"bytes"
	"context"
	"log"
	"os"
	"testing"
	"time"

	"mchost/internal/store"
)

type fakeInserter struct {
	rows []store.Notification
	err  error
}

func (f *fakeInserter) InsertNotification(_ context.Context, n store.Notification) error {
	f.rows = append(f.rows, n)
	return f.err
}

func TestEmailLinkExecutorWritesOutboxRow(t *testing.T) {
	fi := &fakeInserter{}
	e := &EmailLinkExecutor{St: fi, Now: func() time.Time {
		return time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	}}
	if err := e.Execute(context.Background(), "acc1", 5_000_000, 850_000); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(fi.rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(fi.rows))
	}
	n := fi.rows[0]
	if n.Kind != "autotopup_link" || n.AccountID != "acc1" {
		t.Fatalf("row = %+v", n)
	}
	if n.DedupKey != "autotopup:acc1:2026-07-06" {
		t.Fatalf("dedup = %q", n.DedupKey)
	}
	// Payload несёт и микро-значения (email-путь парсит), и display-строки (Discord).
	if n.Payload["amountMicros"] != "5000000" || n.Payload["balanceMicros"] != "850000" ||
		n.Payload["amountUsd"] != "5.00" || n.Payload["balanceUsd"] != "0.85" {
		t.Fatalf("payload = %+v", n.Payload)
	}
}

type fakeATStore struct {
	cands      []store.AutoTopUpCandidate
	claims     map[string]bool // accountID -> claim выдать?
	verified   map[string]bool
	servers    map[string]int64
	monthCount map[string]int64
	listErr    error
	resets     int
	claimed    []string

	// Injectable store errors (Finding 1). resetErr — store-wide (reset has
	// no per-account arg). The rest are per-account maps so a healthy
	// candidate can coexist with a failing one in the same tick.
	resetErr    error
	claimErr    map[string]error
	verifiedErr map[string]error
	serversErr  map[string]error
	monthErr    map[string]error
}

func (f *fakeATStore) ListAutoTopUpCandidates(context.Context) ([]store.AutoTopUpCandidate, error) {
	return f.cands, f.listErr
}
func (f *fakeATStore) ClaimAutoTopUpTrigger(_ context.Context, acc string) (bool, error) {
	if err := f.claimErr[acc]; err != nil {
		return false, err
	}
	ok := f.claims[acc]
	if ok {
		f.claimed = append(f.claimed, acc)
	}
	return ok, nil
}
func (f *fakeATStore) ResetAutoTopUpEpisodes(context.Context) error {
	f.resets++
	return f.resetErr
}
func (f *fakeATStore) CountAutoTopUpNoticesMonth(_ context.Context, acc string) (int64, error) {
	if err := f.monthErr[acc]; err != nil {
		return 0, err
	}
	return f.monthCount[acc], nil
}
func (f *fakeATStore) EmailVerified(_ context.Context, acc string) (bool, error) {
	if err := f.verifiedErr[acc]; err != nil {
		return false, err
	}
	return f.verified[acc], nil
}
func (f *fakeATStore) CountServersByAccount(_ context.Context, acc string) (int64, error) {
	if err := f.serversErr[acc]; err != nil {
		return 0, err
	}
	return f.servers[acc], nil
}

type fakeExec struct {
	calls []string
	err   error
}

func (f *fakeExec) Execute(_ context.Context, acc string, _, _ int64) error {
	f.calls = append(f.calls, acc)
	return f.err
}

func cand(acc string) store.AutoTopUpCandidate {
	return store.AutoTopUpCandidate{AccountID: acc, ThresholdMicros: 1_000_000,
		AmountMicros: 5_000_000, MonthlyCapMicros: 20_000_000, BalanceMicros: 500_000}
}

func TestAutoTopUpTickHappyPath(t *testing.T) {
	st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1")},
		claims: map[string]bool{"a1": true}, verified: map[string]bool{"a1": true},
		servers: map[string]int64{"a1": 1}, monthCount: map[string]int64{}}
	ex := &fakeExec{}
	a := NewAutoTopUp(st, ex, time.Minute)
	a.tick(context.Background())
	if len(ex.calls) != 1 || ex.calls[0] != "a1" || st.resets != 1 {
		t.Fatalf("calls=%v resets=%d", ex.calls, st.resets)
	}
}

func TestAutoTopUpGates(t *testing.T) {
	cases := []struct {
		name string
		mut  func(st *fakeATStore)
	}{
		{"unverified email", func(st *fakeATStore) { st.verified["a1"] = false }},
		{"no servers", func(st *fakeATStore) { st.servers["a1"] = 0 }},
		{"monthly cap reached", func(st *fakeATStore) { st.monthCount["a1"] = 4 }}, // 4×$5 = $20 = кап
		{"claim refused", func(st *fakeATStore) { st.claims["a1"] = false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1")},
				claims: map[string]bool{"a1": true}, verified: map[string]bool{"a1": true},
				servers: map[string]int64{"a1": 1}, monthCount: map[string]int64{}}
			tc.mut(st)
			ex := &fakeExec{}
			NewAutoTopUp(st, ex, time.Minute).tick(context.Background())
			if len(ex.calls) != 0 {
				t.Fatalf("%s: executor called", tc.name)
			}
		})
	}
}

func TestAutoTopUpExecutorErrorDoesNotStopSweep(t *testing.T) {
	st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1"), cand("a2")},
		claims:   map[string]bool{"a1": true, "a2": true},
		verified: map[string]bool{"a1": true, "a2": true},
		servers:  map[string]int64{"a1": 1, "a2": 1}, monthCount: map[string]int64{}}
	ex := &fakeExec{err: context.DeadlineExceeded}
	NewAutoTopUp(st, ex, time.Minute).tick(context.Background())
	if len(ex.calls) != 2 {
		t.Fatalf("sweep stopped early: calls=%v", ex.calls)
	}
}

func TestAutoTopUpOnTickFiresAfterSuccess(t *testing.T) {
	st := &fakeATStore{}
	a := NewAutoTopUp(st, &fakeExec{}, time.Minute)
	n := 0
	a.SetOnTick(func() { n++ })
	a.tick(context.Background())
	if n != 1 {
		t.Fatalf("onTick = %d, want 1", n)
	}
	st.listErr = context.DeadlineExceeded
	a.tick(context.Background())
	if n != 1 {
		t.Fatalf("onTick fired on failed sweep: %d", n)
	}
}

// Finding 1: ResetAutoTopUpEpisodes error is log-only — the sweep must still
// process candidates and onTick must still fire.
func TestAutoTopUpResetErrorDoesNotStopSweep(t *testing.T) {
	st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1")},
		claims: map[string]bool{"a1": true}, verified: map[string]bool{"a1": true},
		servers: map[string]int64{"a1": 1}, monthCount: map[string]int64{},
		resetErr: context.DeadlineExceeded}
	ex := &fakeExec{}
	a := NewAutoTopUp(st, ex, time.Minute)
	n := 0
	a.SetOnTick(func() { n++ })
	a.tick(context.Background())
	if len(ex.calls) != 1 || ex.calls[0] != "a1" {
		t.Fatalf("calls=%v, want [a1]", ex.calls)
	}
	if n != 1 {
		t.Fatalf("onTick = %d, want 1", n)
	}
}

// Finding 1: ClaimAutoTopUpTrigger error skips only that candidate — the
// sweep continues to the next one.
func TestAutoTopUpClaimErrorSkipsCandidateAndContinuesSweep(t *testing.T) {
	st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1"), cand("a2")},
		claims:   map[string]bool{"a1": true, "a2": true},
		verified: map[string]bool{"a1": true, "a2": true},
		servers:  map[string]int64{"a1": 1, "a2": 1}, monthCount: map[string]int64{},
		claimErr: map[string]error{"a1": context.DeadlineExceeded}}
	ex := &fakeExec{}
	NewAutoTopUp(st, ex, time.Minute).tick(context.Background())
	if len(ex.calls) != 1 || ex.calls[0] != "a2" {
		t.Fatalf("calls=%v, want only a2", ex.calls)
	}
}

// Finding 1: per-candidate gate store errors (EmailVerified/CountServersByAccount/
// CountAutoTopUpNoticesMonth) skip only the failing candidate — a healthy
// candidate in the same sweep still executes and onTick still fires.
func TestAutoTopUpGateStoreErrorsSkipCandidateAndContinueSweep(t *testing.T) {
	cases := []struct {
		name string
		mut  func(st *fakeATStore)
	}{
		{"verified error", func(st *fakeATStore) {
			st.verifiedErr = map[string]error{"a1": context.DeadlineExceeded}
		}},
		{"servers error", func(st *fakeATStore) {
			st.serversErr = map[string]error{"a1": context.DeadlineExceeded}
		}},
		{"month count error", func(st *fakeATStore) {
			st.monthErr = map[string]error{"a1": context.DeadlineExceeded}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1"), cand("a2")},
				claims:   map[string]bool{"a1": true, "a2": true},
				verified: map[string]bool{"a1": true, "a2": true},
				servers:  map[string]int64{"a1": 1, "a2": 1}, monthCount: map[string]int64{}}
			tc.mut(st)
			ex := &fakeExec{}
			a := NewAutoTopUp(st, ex, time.Minute)
			n := 0
			a.SetOnTick(func() { n++ })
			a.tick(context.Background())
			if len(ex.calls) != 1 || ex.calls[0] != "a2" {
				t.Fatalf("%s: calls=%v, want only a2", tc.name, ex.calls)
			}
			if n != 1 {
				t.Fatalf("%s: onTick = %d, want 1", tc.name, n)
			}
		})
	}
}

// Finding 2: cap boundary "just under" — 3 prior notices × $5 = $15 < $20 cap
// must still allow the executor to fire.
func TestAutoTopUpCapBoundaryJustUnderAllowsExecute(t *testing.T) {
	st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1")},
		claims: map[string]bool{"a1": true}, verified: map[string]bool{"a1": true},
		servers: map[string]int64{"a1": 1}, monthCount: map[string]int64{"a1": 3}}
	ex := &fakeExec{}
	NewAutoTopUp(st, ex, time.Minute).tick(context.Background())
	if len(ex.calls) != 1 {
		t.Fatalf("calls=%v, want 1", ex.calls)
	}
}

// Finding 3: claim refusal and normal gate refusal must be silent (no log
// output); a store error surfacing during the gate checks must log.
func TestAutoTopUpLogSilenceOnRefusalVsStoreError(t *testing.T) {
	t.Run("claim refused is silent", func(t *testing.T) {
		st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1")},
			claims: map[string]bool{"a1": false}, verified: map[string]bool{"a1": true},
			servers: map[string]int64{"a1": 1}, monthCount: map[string]int64{}}
		var buf bytes.Buffer
		log.SetOutput(&buf)
		defer log.SetOutput(os.Stderr)
		NewAutoTopUp(st, &fakeExec{}, time.Minute).tick(context.Background())
		if buf.Len() != 0 {
			t.Fatalf("expected silent log, got: %q", buf.String())
		}
	})

	t.Run("gate refusal is silent", func(t *testing.T) {
		st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1")},
			claims: map[string]bool{"a1": true}, verified: map[string]bool{"a1": true},
			servers: map[string]int64{"a1": 1}, monthCount: map[string]int64{"a1": 4}} // 4×$5 = $20 = кап
		var buf bytes.Buffer
		log.SetOutput(&buf)
		defer log.SetOutput(os.Stderr)
		NewAutoTopUp(st, &fakeExec{}, time.Minute).tick(context.Background())
		if buf.Len() != 0 {
			t.Fatalf("expected silent log, got: %q", buf.String())
		}
	})

	t.Run("store error logs", func(t *testing.T) {
		st := &fakeATStore{cands: []store.AutoTopUpCandidate{cand("a1")},
			claims: map[string]bool{"a1": true}, verified: map[string]bool{"a1": true},
			servers: map[string]int64{"a1": 1}, monthCount: map[string]int64{},
			verifiedErr: map[string]error{"a1": context.DeadlineExceeded}}
		var buf bytes.Buffer
		log.SetOutput(&buf)
		defer log.SetOutput(os.Stderr)
		NewAutoTopUp(st, &fakeExec{}, time.Minute).tick(context.Background())
		if buf.Len() == 0 {
			t.Fatalf("expected log output on store error, got none")
		}
	})
}
