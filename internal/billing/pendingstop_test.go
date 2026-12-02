package billing

import (
	"context"
	"testing"
	"time"

	"mchost/internal/store"
)

// unconfirmedHib is an agent-node stop the caller stopped waiting for: the call
// returns DeadlineExceeded, the node finishes the stop anyway, and the control
// plane records the server hibernated (its ReportState, or the next heartbeat).
type unconfirmedHib struct {
	states map[string]string
	calls  []string
}

func (h *unconfirmedHib) Hibernate(_ context.Context, id string) error {
	h.calls = append(h.calls, id)
	h.states[id] = "hibernated"
	return context.DeadlineExceeded
}

func (h *unconfirmedHib) state(_ context.Context, id string) (string, bool) {
	s, ok := h.states[id]
	return s, ok
}

type stopNotice struct{ account, server, monthKey string }

// The meter's notices hang on the stop call returning nil, and a stop on an
// agent node can outlast the call and complete anyway. The server then leaves
// the running list, no sweep retries it, and the owner never heard why it
// stopped (DELTA review 2026-09-23, biller-notice-lost-on-unconfirmed-stop).
// A stop whose call errored is followed up instead: the notice goes out once
// the server is seen stopped, never on the error itself.
func TestMeterAnnouncesAnUnconfirmedZeroBalanceStopOnceTheServerIsSeenStopped(t *testing.T) {
	fb := &fakeBilling{running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 4096, Plan: "metered"}}, balance: -100}
	hib := &unconfirmedHib{states: map[string]string{"s1": "running"}}
	m := New(fb, hib, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.SetServerState(hib.state)
	var got []stopNotice
	m.SetOnEnforceStop(func(_ context.Context, acc, id string) { got = append(got, stopNotice{acc, id, ""}) })

	m.tick(context.Background())
	if len(got) != 0 {
		t.Fatalf("notices on the errored stop = %v, want none yet: the stop may still fail", got)
	}

	fb.running = nil // the stop landed: the server left the running list
	m.tick(context.Background())
	m.tick(context.Background())
	if len(got) != 1 || got[0] != (stopNotice{"a1", "s1", ""}) {
		t.Fatalf("notices = %v, want exactly one for s1", got)
	}
}

// The free-grant and spend-cap stops, the same way, with the month key of the
// sweep that stopped the server.
func TestMeterAnnouncesUnconfirmedGrantAndSpendCapStops(t *testing.T) {
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

	t.Run("free grant", func(t *testing.T) {
		fb := &fakeBilling{running: []store.Server{{ID: "f1", AccountID: "a1", RamMB: 2048, Plan: "free"}}, freeTotal: 72_000}
		hib := &unconfirmedHib{states: map[string]string{"f1": "running"}}
		m := New(fb, hib, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12, FreeGrantSeconds: 72_000})
		m.now = func() time.Time { return now }
		m.SetServerState(hib.state)
		var got []stopNotice
		m.SetOnGrantExhausted(func(_ context.Context, acc, id, mk string) { got = append(got, stopNotice{acc, id, mk}) })

		m.tick(context.Background())
		fb.running = nil
		m.tick(context.Background())
		if len(got) != 1 || got[0] != (stopNotice{"a1", "f1", "2026-09"}) {
			t.Fatalf("notices = %v, want exactly one for f1 in 2026-09", got)
		}
	})

	t.Run("spend cap", func(t *testing.T) {
		fb := &fakeBilling{running: []store.Server{{ID: "m1", AccountID: "a1", RamMB: 2048, Plan: "metered"}},
			balance: 5_000_000, spendCap: 1_000_000, monthSpend: 1_000_000}
		hib := &unconfirmedHib{states: map[string]string{"m1": "running"}}
		m := New(fb, hib, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
		m.now = func() time.Time { return now }
		m.SetServerState(hib.state)
		var got []stopNotice
		m.SetOnSpendCapReached(func(_ context.Context, acc, id, mk string) { got = append(got, stopNotice{acc, id, mk}) })

		m.tick(context.Background())
		fb.running = nil
		m.tick(context.Background())
		if len(got) != 1 || got[0] != (stopNotice{"a1", "m1", "2026-09"}) {
			t.Fatalf("notices = %v, want exactly one for m1 in 2026-09", got)
		}
	})
}

// A follow-up says only what is still true: nothing for a server topped up,
// deleted or still stopping by the next sweep.
func TestMeterFollowUpStaysSilentWhenTheStopNoLongerHolds(t *testing.T) {
	cases := []struct {
		name  string
		after func(fb *fakeBilling, hib *unconfirmedHib)
	}{
		{"topped up since", func(fb *fakeBilling, _ *unconfirmedHib) { fb.balance = 2_000_000 }},
		{"deleted since", func(_ *fakeBilling, hib *unconfirmedHib) { delete(hib.states, "s1") }},
		{"still stopping", func(_ *fakeBilling, hib *unconfirmedHib) { hib.states["s1"] = "stopping" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fb := &fakeBilling{running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 4096, Plan: "metered"}}, balance: -100}
			hib := &unconfirmedHib{states: map[string]string{"s1": "running"}}
			m := New(fb, hib, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
			m.SetServerState(hib.state)
			var got []stopNotice
			m.SetOnEnforceStop(func(_ context.Context, acc, id string) { got = append(got, stopNotice{acc, id, ""}) })

			m.tick(context.Background()) // the stop call errors
			fb.running = nil
			tc.after(fb, hib)
			m.tick(context.Background())
			if len(got) != 0 {
				t.Fatalf("notices = %v, want none: the follow-up announced a stop that no longer holds", got)
			}
		})
	}
}

// A stop still in progress at the next sweep (queued behind the server's
// lifecycle lock) is announced at the sweep that sees it land.
func TestMeterFollowUpWaitsForAStopStillInProgress(t *testing.T) {
	fb := &fakeBilling{running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 4096, Plan: "metered"}}, balance: -100}
	hib := &unconfirmedHib{states: map[string]string{"s1": "running"}}
	m := New(fb, hib, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.SetServerState(hib.state)
	var got []stopNotice
	m.SetOnEnforceStop(func(_ context.Context, acc, id string) { got = append(got, stopNotice{acc, id, ""}) })

	m.tick(context.Background())
	fb.running = nil
	hib.states["s1"] = "stopping"
	m.tick(context.Background())
	if len(got) != 0 {
		t.Fatalf("notices while the stop is still in progress = %v, want none", got)
	}
	hib.states["s1"] = "hibernated"
	m.tick(context.Background())
	if len(got) != 1 || got[0] != (stopNotice{"a1", "s1", ""}) {
		t.Fatalf("notices = %v, want exactly one for s1 once it landed", got)
	}
}

// A stop that really failed leaves the server running: the next sweep's own
// stop retries it and announces it when it lands — once, the follow-up does
// not add a second notice.
func TestMeterFollowUpLeavesAFailedStopToTheRetry(t *testing.T) {
	fb := &fakeBilling{running: []store.Server{{ID: "s1", AccountID: "a1", RamMB: 4096, Plan: "metered"}}, balance: -100}
	states := map[string]string{"s1": "running"}
	hib := &errHibFirst{states: states}
	m := New(fb, hib, MeterConfig{Interval: 60 * time.Second, RateMicrosPerGBHour: rate12})
	m.SetServerState(func(_ context.Context, id string) (string, bool) { s, ok := states[id]; return s, ok })
	var got []stopNotice
	m.SetOnEnforceStop(func(_ context.Context, acc, id string) { got = append(got, stopNotice{acc, id, ""}) })

	m.tick(context.Background()) // the stop fails; s1 keeps running
	m.tick(context.Background()) // still listed running: the retry stops it
	fb.running = nil
	m.tick(context.Background())
	if hib.n != 2 {
		t.Fatalf("stop calls = %d, want 2 (the failed one and the retry)", hib.n)
	}
	if len(got) != 1 || got[0] != (stopNotice{"a1", "s1", ""}) {
		t.Fatalf("notices = %v, want exactly the retry's one", got)
	}
}

// errHibFirst fails its first stop (the server keeps running) and stops for
// real from then on.
type errHibFirst struct {
	states map[string]string
	n      int
}

func (h *errHibFirst) Hibernate(_ context.Context, id string) error {
	h.n++
	if h.n == 1 {
		return context.DeadlineExceeded
	}
	h.states[id] = "hibernated"
	return nil
}

// The flat biller's twin.
func TestFlatBillerAnnouncesAnUnconfirmedZeroBalanceStopOnceTheServerIsSeenStopped(t *testing.T) {
	fs := &fakeFlatStore{running: []store.Server{{ID: "f1", AccountID: "a1", RamMB: 4096, Plan: "flat"}}, balance: -1}
	hib := &unconfirmedHib{states: map[string]string{"f1": "running"}}
	f := NewFlatBiller(fs, hib, flatRate3)
	f.now = func() time.Time { return fixedDay }
	f.SetServerState(hib.state)
	var got []stopNotice
	f.SetOnEnforceStop(func(_ context.Context, acc, id string) { got = append(got, stopNotice{acc, id, ""}) })

	f.tick(context.Background())
	if len(got) != 0 {
		t.Fatalf("notices on the errored stop = %v, want none yet", got)
	}
	fs.running = nil
	f.tick(context.Background())
	f.tick(context.Background())
	if len(got) != 1 || got[0] != (stopNotice{"a1", "f1", ""}) {
		t.Fatalf("notices = %v, want exactly one for f1", got)
	}
}
