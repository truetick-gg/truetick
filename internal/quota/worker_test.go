package quota

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// fakeEvents records RecordServerEvent calls for forensic quota.stop tests
// (Task 3). No mutex needed: the quota trip records inline within tick(), not
// in a goroutine.
type fakeEvents struct{ evs []store.ServerEvent }

func (f *fakeEvents) RecordServerEvent(_ context.Context, e store.ServerEvent) error {
	f.evs = append(f.evs, e)
	return nil
}

// fakeStore records SetQuotaExceeded calls and serves a fixed server list.
type fakeStore struct {
	servers []ServerView
	flags   map[string]bool  // id -> last exceeded value set
	usage   map[string]int64 // id -> last usage recorded
	listErr error            // when set, ListServers fails (sweep aborts early)
}

func (s *fakeStore) ListServers(_ context.Context) ([]ServerView, error) {
	return s.servers, s.listErr
}
func (s *fakeStore) SetQuotaExceeded(_ context.Context, id string, exceeded bool) error {
	if s.flags == nil {
		s.flags = map[string]bool{}
	}
	s.flags[id] = exceeded
	return nil
}

func (s *fakeStore) SetServerDiskUsage(_ context.Context, id string, mb int64) error {
	if s.usage == nil {
		s.usage = map[string]int64{}
	}
	s.usage[id] = mb
	return nil
}

// fakeHib records hibernate calls.
type fakeHib struct{ hibernated []string }

func (h *fakeHib) Hibernate(_ context.Context, id string) error {
	h.hibernated = append(h.hibernated, id)
	return nil
}

func TestRunningOverCapFlaggedAndHibernated(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running", QuotaExceeded: false}}}
	hib := &fakeHib{}
	measured := false
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { measured = true; return 5000, true, nil }, nil, 1024, time.Minute)
	w.tick(context.Background())
	if !measured {
		t.Fatal("running server not measured")
	}
	if v, ok := st.flags["s1"]; !ok || !v {
		t.Fatalf("SetQuotaExceeded(true) not called: %+v", st.flags)
	}
	if len(hib.hibernated) != 1 || hib.hibernated[0] != "s1" {
		t.Fatalf("Hibernate not called for s1: %+v", hib.hibernated)
	}
	if st.usage["s1"] != 5000 {
		t.Fatalf("usage not recorded: %+v", st.usage)
	}
}

// TestQuotaTripRecordsForensicEvent proves Task 3: a fresh over-cap trip
// records exactly one quota.stop event carrying usage/quota in its detail.
func TestQuotaTripRecordsForensicEvent(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", AccountID: "acc1", State: "running", QuotaExceeded: false}}}
	hib := &fakeHib{}
	events := &fakeEvents{}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 5000, true, nil }, nil, 1024, time.Minute)
	w.Events = events
	w.tick(context.Background())
	if len(events.evs) != 1 {
		t.Fatalf("expected 1 quota.stop event, got %d: %+v", len(events.evs), events.evs)
	}
	ev := events.evs[0]
	if ev.Kind != "quota.stop" || ev.ServerID != "s1" || ev.AccountID != "acc1" {
		t.Fatalf("unexpected event: %+v", ev)
	}
	if !strings.Contains(ev.Detail, "5000") || !strings.Contains(ev.Detail, "1024") {
		t.Fatalf("expected usage (5000) and quota (1024) in detail, got %q", ev.Detail)
	}
}

// TestQuotaUnderCapNoForensicEvent proves a running-under-cap sweep (no trip)
// records nothing.
func TestQuotaUnderCapNoForensicEvent(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", AccountID: "acc1", State: "running", QuotaExceeded: false}}}
	hib := &fakeHib{}
	events := &fakeEvents{}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 500, true, nil }, nil, 1024, time.Minute)
	w.Events = events
	w.tick(context.Background())
	if len(events.evs) != 0 {
		t.Fatalf("under-cap sweep must not record a quota.stop event, got %+v", events.evs)
	}
}

// TestQuotaRecoveryNoForensicEvent proves a flagged-server-recovers-under-cap
// sweep (flag clear, not a trip) records nothing — quota.stop is a trip-only
// event.
func TestQuotaRecoveryNoForensicEvent(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", AccountID: "acc1", State: "hibernated", QuotaExceeded: true}}}
	hib := &fakeHib{}
	events := &fakeEvents{}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 500, true, nil }, nil, 1024, time.Minute)
	w.Events = events
	w.tick(context.Background())
	if len(events.evs) != 0 {
		t.Fatalf("recovery (clear flag) must not record a quota.stop event, got %+v", events.evs)
	}
}

func TestFlaggedUnderCapClearsFlagNoRehibernate(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "hibernated", QuotaExceeded: true}}}
	hib := &fakeHib{}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 500, true, nil }, nil, 1024, time.Minute)
	w.tick(context.Background())
	if v, ok := st.flags["s1"]; !ok || v {
		t.Fatalf("SetQuotaExceeded(false) not called to clear flag: %+v", st.flags)
	}
	if len(hib.hibernated) != 0 {
		t.Fatalf("flagged-under-cap must not re-hibernate: %+v", hib.hibernated)
	}
}

func TestRunningUnderCapNoOp(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running", QuotaExceeded: false}}}
	hib := &fakeHib{}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 500, true, nil }, nil, 1024, time.Minute)
	w.tick(context.Background())
	if len(st.flags) != 0 {
		t.Fatalf("running-under-cap must not touch flag: %+v", st.flags)
	}
	if len(hib.hibernated) != 0 {
		t.Fatalf("running-under-cap must not hibernate: %+v", hib.hibernated)
	}
}

func TestHibernatedUnflaggedSkippedNoSizeCall(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "hibernated", QuotaExceeded: false}}}
	hib := &fakeHib{}
	called := false
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { called = true; return 9999, true, nil }, nil, 1024, time.Minute)
	w.tick(context.Background())
	if called {
		t.Fatal("hibernated-unflagged server must be skipped (no dirSize walk)")
	}
	if len(st.flags) != 0 || len(hib.hibernated) != 0 {
		t.Fatal("hibernated-unflagged server must not be touched")
	}
}

func TestDisabledWhenMaxNonPositive(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running"}}}
	hib := &fakeHib{}
	called := false
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { called = true; return 9999, true, nil }, nil, 0, time.Minute)
	w.tick(context.Background())
	if called || len(st.flags) != 0 || len(hib.hibernated) != 0 {
		t.Fatal("maxMB<=0 must be a no-op (quota disabled)")
	}
	w2 := New(st, hib, func(context.Context, string) (int64, bool, error) { called = true; return 9999, true, nil }, nil, -1, time.Minute)
	w2.tick(context.Background())
	if called {
		t.Fatal("maxMB=-1 must be a no-op (quota disabled)")
	}
}

func TestDisabledWhenNilDirSize(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running"}}}
	hib := &fakeHib{}
	w := New(st, hib, nil, nil, 1024, time.Minute)
	w.tick(context.Background()) // must not panic
	if len(st.flags) != 0 || len(hib.hibernated) != 0 {
		t.Fatal("nil dirSize must be a no-op")
	}
}

// A dirSize error on one server must not abort the whole sweep.
func TestDirSizeErrorSkipsServerNotSweep(t *testing.T) {
	st := &fakeStore{servers: []ServerView{
		{ID: "bad", State: "running"},
		{ID: "good", State: "running"},
	}}
	hib := &fakeHib{}
	w := New(st, hib, func(_ context.Context, id string) (int64, bool, error) {
		if id == "bad" {
			return 0, false, errors.New("walk failed")
		}
		return 5000, true, nil
	}, nil, 1024, time.Minute)
	w.tick(context.Background())
	if _, ok := st.flags["bad"]; ok {
		t.Fatal("errored server must be skipped, not flagged")
	}
	if _, ok := st.usage["bad"]; ok {
		t.Fatalf("errored server must record NO usage, got %+v", st.usage)
	}
	if v, ok := st.flags["good"]; !ok || !v {
		t.Fatalf("sweep must continue past the errored server: %+v", st.flags)
	}
}

// TestUnmeasurableServerRecordsNothing is the regression for the 2026-07-26
// disk bug. A measurement that reports exists=false — the owning node has no
// data dir, or we asked a node that doesn't hold this server — is NOT a
// measurement of zero. Recording it wrote a fabricated "0 GB" into the panel
// for the 17 of 23 prod servers living on agent nodes, and silently disabled
// quota enforcement for all of them (0 is never over cap).
func TestUnmeasurableServerRecordsNothing(t *testing.T) {
	st := &fakeStore{servers: []ServerView{
		{ID: "remote", State: "running"},
		{ID: "local", State: "running"},
	}}
	hib := &fakeHib{}
	w := New(st, hib, func(_ context.Context, id string) (int64, bool, error) {
		if id == "remote" {
			return 0, false, nil // no data dir here — not a zero-byte server
		}
		return 500, true, nil
	}, nil, 1024, time.Minute)
	w.tick(context.Background())

	if _, ok := st.usage["remote"]; ok {
		t.Fatalf("unmeasurable server must record NO usage (got %+v) — a fake 0 is the bug", st.usage)
	}
	if _, ok := st.flags["remote"]; ok {
		t.Fatalf("unmeasurable server must not be flagged either: %+v", st.flags)
	}
	if len(hib.hibernated) != 0 {
		t.Fatalf("unmeasurable server must not be hibernated: %+v", hib.hibernated)
	}
	if st.usage["local"] != 500 {
		t.Fatalf("measurable server still recorded: %+v", st.usage)
	}
}

// A server that is genuinely empty (exists=true, 0 MB) IS a measurement and
// must be recorded — the exists flag is what separates the two cases.
func TestGenuinelyEmptyServerIsRecorded(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running"}}}
	w := New(st, &fakeHib{}, func(context.Context, string) (int64, bool, error) { return 0, true, nil }, nil, 1024, time.Minute)
	w.tick(context.Background())

	v, ok := st.usage["s1"]
	if !ok || v != 0 {
		t.Fatalf("an empty-but-present data dir is a real 0 MB measurement: %+v", st.usage)
	}
}

// A flagged server that becomes unmeasurable (its node went away) must keep
// its flag: clearing it on no evidence would let a wake through on a server we
// cannot prove is back under cap.
func TestUnmeasurableDoesNotClearFlag(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "hibernated", QuotaExceeded: true}}}
	w := New(st, &fakeHib{}, func(context.Context, string) (int64, bool, error) { return 0, false, nil }, nil, 1024, time.Minute)
	w.tick(context.Background())

	if _, ok := st.flags["s1"]; ok {
		t.Fatalf("flag must not be cleared without a measurement: %+v", st.flags)
	}
}

// Dead-man-switch: OnTick fires after a successful sweep.
func TestQuotaOnTickFiresAfterSuccess(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running"}}}
	w := New(st, &fakeHib{}, func(context.Context, string) (int64, bool, error) { return 500, true, nil }, nil, 1024, time.Minute)
	pinged := 0
	w.SetOnTick(func() { pinged++ })
	w.tick(context.Background())
	if pinged != 1 {
		t.Fatalf("OnTick fired %d times, want 1", pinged)
	}
}

// A failed list (DB unreachable) must NOT ping.
func TestQuotaOnTickSkippedOnListError(t *testing.T) {
	st := &fakeStore{listErr: errors.New("db down")}
	w := New(st, &fakeHib{}, func(context.Context, string) (int64, bool, error) { return 500, true, nil }, nil, 1024, time.Minute)
	pinged := 0
	w.SetOnTick(func() { pinged++ })
	w.tick(context.Background())
	if pinged != 0 {
		t.Fatalf("OnTick must not fire on an aborted sweep, fired %d", pinged)
	}
}

// A disabled sweep (no cap) must NOT ping — you simply don't set HC_PING_QUOTA
// when quota is off, and a disabled loop reporting "healthy" would be misleading.
func TestQuotaOnTickSkippedWhenDisabled(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running"}}}
	w := New(st, &fakeHib{}, func(context.Context, string) (int64, bool, error) { return 500, true, nil }, nil, 0, time.Minute)
	pinged := 0
	w.SetOnTick(func() { pinged++ })
	w.tick(context.Background())
	if pinged != 0 {
		t.Fatalf("OnTick must not fire when quota is disabled, fired %d", pinged)
	}
}

// flakyHib fails its first failFor Hibernate calls, then succeeds. Every
// call is recorded, failed or not, so a test can count stop attempts.
type flakyHib struct {
	failFor  int
	attempts []string
}

func (h *flakyHib) Hibernate(_ context.Context, id string) error {
	h.attempts = append(h.attempts, id)
	if len(h.attempts) <= h.failFor {
		return errors.New("container not found on this node")
	}
	return nil
}

// TestQuotaWorkerRetriesStop is the moss-smp incident (eu-4, 2026-09-13): the stop
// failed once, the flag was already set, and no later sweep ever tried again —
// the server kept writing to a disk shared with other customers for 22 hours
// (25.7 -> 43.5 GB) while the panel said "Server stopped". A flagged server
// that is still running is an enforcement miss, and every sweep must retry
// the stop until it takes.
func TestQuotaWorkerRetriesStop(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running"}}}
	hib := &flakyHib{failFor: 1}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 5000, true, nil }, nil, 1024, time.Minute)

	w.tick(context.Background())
	if v, ok := st.flags["s1"]; !ok || !v {
		t.Fatalf("first sweep must flag the over-cap server: %+v", st.flags)
	}
	if len(hib.attempts) != 1 {
		t.Fatalf("first sweep must attempt the stop once, got %d attempts", len(hib.attempts))
	}

	// What the write-through cache reports on the next sweep: the flag is set,
	// and the failed stop left the server running.
	st.servers = []ServerView{{ID: "s1", State: "running", QuotaExceeded: true}}
	w.tick(context.Background())
	if len(hib.attempts) != 2 || hib.attempts[1] != "s1" {
		t.Fatalf("a flagged server still running over cap must be stopped again on the next sweep, attempts=%v", hib.attempts)
	}

	// The retry succeeded; a third sweep sees it stopped and leaves it alone.
	st.servers = []ServerView{{ID: "s1", State: "hibernated", QuotaExceeded: true}}
	w.tick(context.Background())
	if len(hib.attempts) != 2 {
		t.Fatalf("a stopped flagged server must not be stopped again, attempts=%v", hib.attempts)
	}
}

// A flagged server that is already stopped and still over cap needs nothing:
// no stop (it is not running), and the flag stays so the start gate keeps it
// down until the owner frees space.
func TestQuotaFlaggedStoppedOverCapLeftAlone(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "hibernated", QuotaExceeded: true}}}
	hib := &fakeHib{}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 5000, true, nil }, nil, 1024, time.Minute)
	w.tick(context.Background())
	if len(hib.hibernated) != 0 {
		t.Fatalf("a stopped server must not be stopped again: %+v", hib.hibernated)
	}
	if _, ok := st.flags["s1"]; ok {
		t.Fatalf("the flag of a server still over cap must not be touched: %+v", st.flags)
	}
}

// A flagged server whose stop never took, but whose owner has since freed
// space while it kept running, is back under cap: the flag clears and nothing
// stops it — the retry is for servers over cap, not for every flagged one.
func TestQuotaFlaggedRunningUnderCapClearsFlagWithoutStop(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running", QuotaExceeded: true}}}
	hib := &fakeHib{}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 500, true, nil }, nil, 1024, time.Minute)
	w.tick(context.Background())
	if v, ok := st.flags["s1"]; !ok || v {
		t.Fatalf("flag must be cleared for a server back under cap: %+v", st.flags)
	}
	if len(hib.hibernated) != 0 {
		t.Fatalf("a server back under cap must not be stopped: %+v", hib.hibernated)
	}
}

// When the stop fails, the forensic quota.stop event must say so. Before, the
// event read as a completed stop and the log said "flagged + hibernated" while
// the server kept running — the admin timeline told the same lie as the panel.
func TestQuotaTripEventRecordsFailedStop(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", AccountID: "acc1", State: "running"}}}
	events := &fakeEvents{}
	w := New(st, &flakyHib{failFor: 1}, func(context.Context, string) (int64, bool, error) { return 5000, true, nil }, nil, 1024, time.Minute)
	w.Events = events
	w.tick(context.Background())
	if len(events.evs) != 1 {
		t.Fatalf("expected 1 quota.stop event, got %d: %+v", len(events.evs), events.evs)
	}
	if d := events.evs[0].Detail; !strings.Contains(d, "stop failed") || !strings.Contains(d, "container not found on this node") {
		t.Fatalf("event detail must carry the stop failure and its cause, got %q", d)
	}
}

func TestPerServerOverrideBeatsTier(t *testing.T) {
	// 8GB server, tier says 25600MB; override of 4096MB makes 5000MB over-cap.
	tiers := lifecycle.DiskTiers{{RamMB: 8192, DiskMB: 25600}}.Sorted()
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running", RamMB: 8192, OverrideMB: 4096}}}
	hib := &fakeHib{}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 5000, true, nil }, tiers, 10240, time.Minute)
	w.tick(context.Background())
	if v, ok := st.flags["s1"]; !ok || !v {
		t.Fatalf("override cap (4096) must trip on 5000MB: %+v", st.flags)
	}
}

func TestTierCapUsedWhenNoOverride(t *testing.T) {
	// 8GB server, tier 25600MB, no override: 5000MB is under -> no flag.
	tiers := lifecycle.DiskTiers{{RamMB: 8192, DiskMB: 25600}}.Sorted()
	st := &fakeStore{servers: []ServerView{{ID: "s1", State: "running", RamMB: 8192}}}
	hib := &fakeHib{}
	w := New(st, hib, func(context.Context, string) (int64, bool, error) { return 5000, true, nil }, tiers, 10240, time.Minute)
	w.tick(context.Background())
	if len(st.flags) != 0 || len(hib.hibernated) != 0 {
		t.Fatalf("tier cap (25600) must NOT trip on 5000MB: flags=%+v hib=%+v", st.flags, hib.hibernated)
	}
	if st.usage["s1"] != 5000 {
		t.Fatalf("usage still recorded under tier cap: %+v", st.usage)
	}
}

// When a retried stop takes, the admin timeline must say so. Its last
// quota.stop event otherwise still reads "...; stop failed: ...", and
// forensics cannot tell when enforcement actually happened, which is the
// question the moss-smp incident asked. A retry that fails again records
// nothing new: it would repeat the trip's event on every sweep.
func TestQuotaStopOnRetryRecordsEvent(t *testing.T) {
	st := &fakeStore{servers: []ServerView{{ID: "s1", AccountID: "acc1", State: "running"}}}
	events := &fakeEvents{}
	w := New(st, &flakyHib{failFor: 2}, func(context.Context, string) (int64, bool, error) { return 5000, true, nil }, nil, 1024, time.Minute)
	w.Events = events

	w.tick(context.Background()) // the trip: flagged, the stop fails
	st.servers = []ServerView{{ID: "s1", AccountID: "acc1", State: "running", QuotaExceeded: true}}
	w.tick(context.Background()) // the retry fails too
	if len(events.evs) != 1 {
		t.Fatalf("a retry that failed again must not record another event, got %d: %+v", len(events.evs), events.evs)
	}
	w.tick(context.Background()) // the retry takes
	if len(events.evs) != 2 {
		t.Fatalf("the stop that took on retry must be recorded, got %d events: %+v", len(events.evs), events.evs)
	}
	ev := events.evs[1]
	if ev.Kind != "quota.stop" || ev.ServerID != "s1" || ev.AccountID != "acc1" {
		t.Fatalf("unexpected event: %+v", ev)
	}
	if !strings.Contains(ev.Detail, "stopped on retry") || !strings.Contains(ev.Detail, "5000") || !strings.Contains(ev.Detail, "1024") {
		t.Fatalf("event detail must say the stop took on retry, with usage (5000) and quota (1024), got %q", ev.Detail)
	}
}
