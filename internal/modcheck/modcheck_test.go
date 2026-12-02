package modcheck

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"mchost/internal/catalog"
	"mchost/internal/store"
)

type fakeStore struct {
	mods       []store.ServerMod
	serverMods map[string][]store.ServerMod
	servers    []store.Server
	// written holds the CURRENT value for every key this fake has ever
	// written, so SetServerModInstallState can return the TRUE pre-image on
	// the next call for the same key (the fixture's InstallState the first
	// time, whatever was last written after that) — mirroring the real
	// query's atomic read-then-write (review round 3).
	written map[string]string

	listServersCalls int
	getServerCalls   int
	// writeErr, keyed the same way as written, forces SetServerModInstallState
	// to fail for one row.
	writeErr map[string]error
	// goneAtWriteTime, keyed the same way, forces SetServerModInstallState to
	// report found=false for one row regardless of the list-time fixture —
	// modeling a mod row deleted between the list and the write (review
	// round 3). This fake's list and write paths otherwise always read the
	// same slices, so they can never disagree on their own.
	goneAtWriteTime map[string]bool
	// repinnedAtWriteTime, keyed the same way, is the row's version_spec at
	// write time when the owner re-pinned mid-sweep.
	repinnedAtWriteTime map[string]string
}

func (f *fakeStore) ListServerModsForCheck(_ context.Context, _ int32) ([]store.ServerMod, error) {
	return f.mods, nil
}
func (f *fakeStore) ListServerMods(_ context.Context, serverID string) ([]store.ServerMod, error) {
	return f.serverMods[serverID], nil
}
func (f *fakeStore) ListServers(_ context.Context) ([]store.Server, error) {
	f.listServersCalls++
	return f.servers, nil
}
func (f *fakeStore) GetServer(_ context.Context, id string) (store.Server, error) {
	f.getServerCalls++
	for _, s := range f.servers {
		if s.ID == id {
			return s, nil
		}
	}
	return store.Server{}, errors.New("server not found")
}

// initialState returns the fixture's InstallState for a row not yet touched
// by SetServerModInstallState — the fake's stand-in for "what the row
// currently holds in the DB".
func (f *fakeStore) initialState(serverID, source, projectID string) string {
	for _, m := range f.mods {
		if m.ServerID == serverID && m.Source == source && m.ProjectID == projectID {
			return m.InstallState
		}
	}
	for _, m := range f.serverMods[serverID] {
		if m.Source == source && m.ProjectID == projectID {
			return m.InstallState
		}
	}
	return ""
}

// rowExists reports whether the fixture ever created this mod row, modeling
// the real query's "found" result — false means the row was deleted
// concurrently (review round 3).
func (f *fakeStore) rowExists(serverID, source, projectID string) bool {
	for _, m := range f.mods {
		if m.ServerID == serverID && m.Source == source && m.ProjectID == projectID {
			return true
		}
	}
	for _, m := range f.serverMods[serverID] {
		if m.Source == source && m.ProjectID == projectID {
			return true
		}
	}
	return false
}

// SetServerModInstallState mirrors the real query (review round 3): it
// ALWAYS "writes" (checked_at always advances in production; this fake has
// no checked_at to move, but always updates `written` the same way) and
// returns the row's TRUE pre-image plus found=true. found=false when the
// fixture never created this row at all (modeling a concurrent delete) —
// this replaces the old rows-affected==0 signal (review round 1, I1),
// which the query no longer reports; the same double-fire protection now
// comes from comparing the returned pre-image, not from a write count.
func (f *fakeStore) SetServerModInstallState(_ context.Context, serverID, source, projectID, state string) (string, bool, error) {
	key := serverID + "|" + source + "|" + projectID
	if err := f.writeErr[key]; err != nil {
		return "", false, err
	}
	if f.goneAtWriteTime[key] || !f.rowExists(serverID, source, projectID) {
		return "", false, nil
	}
	prev, seen := f.written[key]
	if !seen {
		prev = f.initialState(serverID, source, projectID)
	}
	if f.written == nil {
		f.written = map[string]string{}
	}
	f.written[key] = state
	return prev, true, nil
}

// SetServerModInstallStateForSpec models the spec-conditioned write:
// repinnedAtWriteTime (keyed like written) is the version_spec the row
// carries by the time the write lands; a write for any other spec finds no
// row, as the real query's "AND version_spec = $5" does.
func (f *fakeStore) SetServerModInstallStateForSpec(ctx context.Context, serverID, source, projectID, versionSpec, state string) (string, bool, error) {
	if now, ok := f.repinnedAtWriteTime[serverID+"|"+source+"|"+projectID]; ok && now != versionSpec {
		return "", false, nil
	}
	return f.SetServerModInstallState(ctx, serverID, source, projectID, state)
}

type fakeCat struct {
	byRef map[string]error
	calls int
	// pins answers PinFits by "<ref>|<versionSpec>"; absent = the pin fits.
	pins     map[string]error
	pinCalls int
}

func (f *fakeCat) PinFits(_ context.Context, _, ref, spec, _, _ string) (catalog.ModVersion, error) {
	f.pinCalls++
	return catalog.ModVersion{ID: spec}, f.pins[ref+"|"+spec]
}

func (f *fakeCat) ProjectInstallable(_ context.Context, _, ref, _, _ string) error {
	f.calls++
	return f.byRef[ref]
}

// noPause makes a Checker's pacing instant, for tests that don't care about
// timing.
func noPause(c *Checker) *Checker {
	c.sleep = func(time.Duration) {}
	return c
}

func TestSweepMapsCatalogErrorsToStates(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		mods: []store.ServerMod{
			{ServerID: "s1", Source: "modrinth", ProjectID: "good"},
			{ServerID: "s1", Source: "modrinth", ProjectID: "beta"},
			{ServerID: "s1", Source: "modrinth", ProjectID: "gone"},
			{ServerID: "s1", Source: "modrinth", ProjectID: "nobuild"},
		},
	}
	cat := &fakeCat{byRef: map[string]error{
		"good":    nil,
		"beta":    catalog.ErrPrereleaseOnly,
		"gone":    catalog.ErrNotFound,
		"nobuild": catalog.ErrIncompatible,
	}}
	c := noPause(New(st, cat, Options{BatchLimit: 100}))

	checked, _ := c.Sweep(context.Background())
	if checked != 4 {
		t.Fatalf("checked = %d, want 4", checked)
	}
	want := map[string]string{
		"s1|modrinth|good":    store.ModStateOK,
		"s1|modrinth|beta":    store.ModStatePrereleaseOnly,
		"s1|modrinth|gone":    store.ModStateNotFound,
		"s1|modrinth|nobuild": store.ModStateNoBuild,
	}
	for k, v := range want {
		if st.written[k] != v {
			t.Errorf("%s = %q, want %q", k, st.written[k], v)
		}
	}
}

// A pinned version exempts ONLY the release-type verdict (prerelease_only) —
// exactly the branch AddServerMod's own pin exemption lives inside
// (internal/api/mods.go:150-157: the `break` is nested inside `case
// errors.Is(err, catalog.ErrPrereleaseOnly)`). ErrIncompatible,
// ErrWrongProjectKind and ErrNotFound still refuse a pinned add there, so
// the revalidator must still refuse — i.e. store the fatal state — for them
// too: a pinned Bukkit plugin does not become installable just because a
// version string was given, on a server that switched to FABRIC (wrong_kind)
// or against a project Modrinth delisted (not_found). The catalog is ALWAYS
// asked (an earlier, too-broad version of this fix skipped the call and
// stamped ok unconditionally for any pinned row — caught by review because
// it let a pinned row on the wrong loader family go green with nobody
// asked, and because writing ok without a catalog answer contradicts
// 1a7393ed, whose entire point is that ok means the catalog was consulted).
func TestSweepExemptsOnlyThePrereleaseVerdictForAPinnedVersion(t *testing.T) {
	cases := []struct {
		name      string
		catErr    error
		wantState string
	}{
		{"prerelease_only becomes ok", catalog.ErrPrereleaseOnly, store.ModStateOK},
		{"not_found survives the pin", catalog.ErrNotFound, store.ModStateNotFound},
		{"wrong_kind survives the pin", catalog.ErrWrongProjectKind, store.ModStateWrongKind},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeStore{
				servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
				mods: []store.ServerMod{
					{ServerID: "s1", Source: "modrinth", ProjectID: "pinned", VersionSpec: "3.2.0-b.build.163"},
				},
			}
			cat := &fakeCat{byRef: map[string]error{"pinned": tc.catErr}}
			c := noPause(New(st, cat, Options{BatchLimit: 100}))

			c.Sweep(context.Background())
			if cat.calls != 1 {
				t.Fatalf("calls = %d, want 1 — a pinned version must still be sent to the catalog", cat.calls)
			}
			if got := st.written["s1|modrinth|pinned"]; got != tc.wantState {
				t.Fatalf("s1|modrinth|pinned = %q, want %q", got, tc.wantState)
			}
		})
	}
}

// A transport failure is not a verdict. Writing "not_found" because Modrinth
// returned 500 would drop a working plugin off a customer's server on the next
// start — the same fail-closed/fail-open split ProjectInstallable's own cache
// makes.
func TestSweepDoesNotWriteAVerdictForATransportError(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		mods:    []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "x", InstallState: store.ModStateOK}},
	}
	cat := &fakeCat{byRef: map[string]error{"x": errors.New("modrinth: status 500")}}
	c := noPause(New(st, cat, Options{BatchLimit: 100}))

	c.Sweep(context.Background())
	if _, ok := st.written["s1|modrinth|x"]; ok {
		t.Fatalf("a transport error must leave the verdict alone, wrote %q", st.written["s1|modrinth|x"])
	}
}

// A row whose server is gone (deleted between the two reads) must not be
// checked against an empty server type — catalog.Checkable would be asked about
// "" and the answer would be meaningless.
func TestSweepSkipsModsWithNoServer(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{},
		mods:    []store.ServerMod{{ServerID: "ghost", Source: "modrinth", ProjectID: "x"}},
	}
	cat := &fakeCat{byRef: map[string]error{}}
	c := noPause(New(st, cat, Options{BatchLimit: 100}))

	checked, _ := c.Sweep(context.Background())
	if checked != 0 || cat.calls != 0 {
		t.Fatalf("checked=%d calls=%d, want 0/0", checked, cat.calls)
	}
}

// A change carries the server snapshot it was earned against (Type/Version)
// and where to alert (Hostname/AlertWebhookURL) — review round 1, M2 — so a
// caller building an owner-facing message or audit detail never needs a
// second server lookup.
func TestSweepFiresOnSweepCompleteWithFullChangeDetails(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{
			ID: "s1", Type: "PAPER", Version: "1.21.11",
			Hostname: "s1.example.com", AlertWebhookURL: "https://discord/hook",
		}},
		mods: []store.ServerMod{
			{ServerID: "s1", Source: "modrinth", ProjectID: "beta", Name: "Emotecraft", InstallState: store.ModStateOK},
			{ServerID: "s1", Source: "modrinth", ProjectID: "same", InstallState: store.ModStateOK},
		},
	}
	cat := &fakeCat{byRef: map[string]error{"beta": catalog.ErrPrereleaseOnly, "same": nil}}
	var gotServerID string
	var gotChanges []Change
	var fireCount int
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(serverID string, changes []Change) {
		fireCount++
		gotServerID = serverID
		gotChanges = changes
	}}))

	_, changed := c.Sweep(context.Background())
	if changed != 1 {
		t.Fatalf("changed = %d, want 1 — an unchanged verdict must not count", changed)
	}
	if fireCount != 1 {
		t.Fatalf("OnSweepComplete fired %d times, want 1 (once per server, not once per row)", fireCount)
	}
	if gotServerID != "s1" || len(gotChanges) != 1 {
		t.Fatalf("server=%q changes=%+v", gotServerID, gotChanges)
	}
	ev := gotChanges[0]
	if ev.ProjectID != "beta" || ev.From != store.ModStateOK || ev.To != store.ModStatePrereleaseOnly {
		t.Fatalf("event = %+v", ev)
	}
	if ev.Name != "Emotecraft" {
		t.Fatalf("the event must carry the display name, got %q", ev.Name)
	}
	if ev.Type != "PAPER" || ev.Version != "1.21.11" {
		t.Fatalf("event must carry the server snapshot it was earned against, got type=%q version=%q", ev.Type, ev.Version)
	}
	if ev.Hostname != "s1.example.com" || ev.AlertWebhookURL != "https://discord/hook" {
		t.Fatalf("event must carry hostname/webhook so a caller needs no second lookup, got %+v", ev)
	}
}

// A server with zero changes this run must not fire OnSweepComplete at all —
// there is nothing to tell the owner or write to the ledger.
func TestSweepDoesNotFireForAServerWithNoChanges(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		mods:    []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "same", InstallState: store.ModStateOK}},
	}
	cat := &fakeCat{byRef: map[string]error{"same": nil}}
	fired := false
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(string, []Change) { fired = true }}))

	c.Sweep(context.Background())
	if fired {
		t.Fatal("OnSweepComplete must not fire when nothing changed")
	}
}

// A 60-plugin server bumped to a new MC version invalidates every row at once
// (they all read From==""); one Sweep/SweepServer call must aggregate them
// into a SINGLE OnSweepComplete per server, not one per row (review round 1,
// C1) — otherwise one button press produces up to 60 serialized Discord
// POSTs, repeating every time the version is toggled.
func TestSweepAggregatesMultipleChangesPerServerIntoOneCallback(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.22.0"}},
		mods: []store.ServerMod{
			{ServerID: "s1", Source: "modrinth", ProjectID: "a", Name: "A"},
			{ServerID: "s1", Source: "modrinth", ProjectID: "b", Name: "B"},
			{ServerID: "s1", Source: "modrinth", ProjectID: "c", Name: "C"},
		},
	}
	cat := &fakeCat{byRef: map[string]error{
		"a": catalog.ErrIncompatible,
		"b": catalog.ErrPrereleaseOnly,
		"c": nil,
	}}
	var fireCount int
	var gotChanges []Change
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(_ string, changes []Change) {
		fireCount++
		gotChanges = changes
	}}))

	_, changed := c.Sweep(context.Background())
	if changed != 3 {
		t.Fatalf("changed = %d, want 3", changed)
	}
	if fireCount != 1 {
		t.Fatalf("OnSweepComplete fired %d times for one server's sweep, want 1", fireCount)
	}
	if len(gotChanges) != 3 {
		t.Fatalf("callback carried %d changes, want all 3 in one call", len(gotChanges))
	}
}

// The write always happens — checked_at always advances (review round 3
// removed the old "install_state IS DISTINCT FROM $4" filter that used to
// skip a no-op re-confirm, precisely because that skip made checked_at lie
// about a row re-confirmed for a month with no actual change). What must
// NOT double-fire is the CALLER's "changed" signal: SetServerModInstallState
// returns the row's true pre-image atomically with the write
// (internal/store/query.sql's FOR UPDATE CTE), and sweepBatch reports a
// Change only when that pre-image differs from the freshly-computed state —
// re-sweeping a row whose stored value already matches must not fire a
// second time. This is the exact mechanism that keeps two overlapping
// Sweep/SweepServer runs from double-firing for the same transition (review
// round 1, I1): the row lock serializes the two writers, and the second
// writer's pre-image IS the first writer's already-committed new value.
func TestRepeatedWriteOfTheSameVerdictDoesNotDoubleFire(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		mods:    []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "beta", InstallState: store.ModStateOK}},
	}
	cat := &fakeCat{byRef: map[string]error{"beta": catalog.ErrPrereleaseOnly}}
	var totalChanges int
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(_ string, changes []Change) {
		totalChanges += len(changes)
	}}))

	c.Sweep(context.Background()) // first sweep: ok -> prerelease_only, fires once
	c.Sweep(context.Background()) // second sweep: already prerelease_only, must not fire again

	if totalChanges != 1 {
		t.Fatalf("total changes reported across two sweeps of an unmoved row = %d, want 1", totalChanges)
	}
}

// SweepServer must fire OnSweepComplete on an actual transition, using the
// shared verdict logic — same guarantee as Sweep, exercised on the
// single-server path.
func TestSweepServerReportsVerdictChanges(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		serverMods: map[string][]store.ServerMod{
			"s1": {{ServerID: "s1", Source: "modrinth", ProjectID: "beta", Name: "Emotecraft", InstallState: store.ModStateOK}},
		},
	}
	cat := &fakeCat{byRef: map[string]error{"beta": catalog.ErrPrereleaseOnly}}
	var got []Change
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(_ string, changes []Change) { got = changes }}))

	_, changed := c.SweepServer(context.Background(), "s1")
	if changed != 1 || len(got) != 1 {
		t.Fatalf("changed=%d events=%+v", changed, got)
	}
	if got[0].ServerID != "s1" || got[0].ProjectID != "beta" || got[0].To != store.ModStatePrereleaseOnly {
		t.Fatalf("event = %+v", got[0])
	}
}

// SweepServer is the immediate, single-server path used when a customer
// changes their Minecraft version: it must scope strictly to that server and
// must not touch — or even ask the catalog about — any other server's rows.
func TestSweepServerScopesToOneServer(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{
			{ID: "s1", Type: "PAPER", Version: "1.21.11"},
			{ID: "s2", Type: "PAPER", Version: "1.21.11"},
		},
		serverMods: map[string][]store.ServerMod{
			"s1": {{ServerID: "s1", Source: "modrinth", ProjectID: "good"}},
			"s2": {{ServerID: "s2", Source: "modrinth", ProjectID: "good"}},
		},
	}
	cat := &fakeCat{byRef: map[string]error{"good": nil}}
	c := noPause(New(st, cat, Options{BatchLimit: 100}))

	checked, _ := c.SweepServer(context.Background(), "s1")
	if checked != 1 {
		t.Fatalf("checked = %d, want 1", checked)
	}
	if cat.calls != 1 {
		t.Fatalf("calls = %d, want 1 — must not touch s2's rows", cat.calls)
	}
	if _, ok := st.written["s2|modrinth|good"]; ok {
		t.Fatalf("SweepServer must not write a verdict for another server")
	}
	if st.written["s1|modrinth|good"] != store.ModStateOK {
		t.Fatalf("s1's row = %q, want ok", st.written["s1|modrinth|good"])
	}
}

// Uploads have no catalog identity. ListServerMods (unlike ListServerModsForCheck)
// returns them, so SweepServer must filter them out itself.
func TestSweepServerSkipsUploads(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		serverMods: map[string][]store.ServerMod{
			"s1": {
				{ServerID: "s1", Source: "upload", ProjectID: "plugins/custom.jar"},
				{ServerID: "s1", Source: "modrinth", ProjectID: "good"},
			},
		},
	}
	cat := &fakeCat{byRef: map[string]error{"good": nil}}
	c := noPause(New(st, cat, Options{BatchLimit: 100}))

	checked, _ := c.SweepServer(context.Background(), "s1")
	if checked != 1 || cat.calls != 1 {
		t.Fatalf("checked=%d calls=%d, want 1/1 — the upload row must not reach the catalog", checked, cat.calls)
	}
	if _, ok := st.written["s1|upload|plugins/custom.jar"]; ok {
		t.Fatalf("SweepServer must not write a verdict for an upload row")
	}
}

// SweepServer must resolve its one target server via the Store's GetServer,
// never the fleet-wide ListServers — three fleet-wide queries (server rows,
// ports, mods) to find one row was the defect this fixes. ListServers stays
// wired on the fake (it still backs Sweep), but SweepServer must not touch it.
func TestSweepServerUsesGetServerNotListServers(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		serverMods: map[string][]store.ServerMod{
			"s1": {{ServerID: "s1", Source: "modrinth", ProjectID: "good"}},
		},
	}
	cat := &fakeCat{byRef: map[string]error{"good": nil}}
	c := noPause(New(st, cat, Options{BatchLimit: 100}))

	checked, _ := c.SweepServer(context.Background(), "s1")
	if checked != 1 {
		t.Fatalf("checked = %d, want 1", checked)
	}
	if st.getServerCalls != 1 {
		t.Fatalf("GetServer calls = %d, want 1", st.getServerCalls)
	}
	if st.listServersCalls != 0 {
		t.Fatalf("ListServers calls = %d, want 0 — SweepServer must resolve via GetServer, not the fleet-wide list", st.listServersCalls)
	}
}

// A sweep must pace itself after every catalog call that actually happened,
// not only after a successful write — otherwise a Modrinth outage turns into
// an unpaced burst of up to BatchLimit requests at an upstream that is
// already struggling (the transport-failure branch DID make an HTTP call; it
// just didn't get back a verdict it could write). Checker.sleep is swapped
// out for a counter so this is provable without a real sleep.
func TestSweepPacesAfterTransportFailure(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		mods:    []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "x"}},
	}
	cat := &fakeCat{byRef: map[string]error{"x": errors.New("modrinth: status 500")}}
	c := New(st, cat, Options{BatchLimit: 100})
	var sleeps int
	c.sleep = func(time.Duration) { sleeps++ }

	checked, _ := c.Sweep(context.Background())
	if checked != 0 {
		t.Fatalf("checked = %d, want 0 — a transport failure forms no verdict", checked)
	}
	if sleeps != 1 {
		t.Fatalf("sleeps = %d, want 1 — the catalog WAS called and must be paced", sleeps)
	}
}

// Same pacing requirement on the other failure mode: the catalog answered
// with a real verdict but the store write afterward failed. The catalog call
// still happened, so it still must be paced.
func TestSweepPacesAfterWriteFailure(t *testing.T) {
	st := &fakeStore{
		servers:  []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		mods:     []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "good"}},
		writeErr: map[string]error{"s1|modrinth|good": errors.New("db down")},
	}
	cat := &fakeCat{byRef: map[string]error{"good": nil}}
	c := New(st, cat, Options{BatchLimit: 100})
	var sleeps int
	c.sleep = func(time.Duration) { sleeps++ }

	checked, _ := c.Sweep(context.Background())
	if checked != 1 {
		// The verdict WAS formed (buffered) even though the write later
		// failed — checked counts buffer entries, not successful writes.
		t.Fatalf("checked = %d, want 1 — a formed verdict counts even if the write later fails", checked)
	}
	if sleeps != 1 {
		t.Fatalf("sleeps = %d, want 1 — the catalog WAS called and must be paced", sleeps)
	}
}

// A mod row deleted between the initial list and the write itself (the
// owner removed the plugin mid-sweep) must be skipped silently, not treated
// as an error — the write's "found" result models this (review round 3).
// goneAtWriteTime forces found=false independently of the list-time
// fixture, since this fake's list and write paths otherwise always agree.
func TestSweepSkipsAModRowGoneByWriteTime(t *testing.T) {
	st := &fakeStore{
		servers:         []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		mods:            []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "ghost"}},
		goneAtWriteTime: map[string]bool{"s1|modrinth|ghost": true},
	}
	cat := &fakeCat{byRef: map[string]error{"ghost": nil}}
	fired := false
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(string, []Change) { fired = true }}))

	checked, changed := c.Sweep(context.Background())
	// checked counts a FORMED verdict (the catalog answered), which happened
	// here before the write ever ran — see sweepBatch's doc on what
	// "checked" means. Only changed (and OnSweepComplete) must reflect the
	// row being gone by write time.
	if checked != 1 {
		t.Fatalf("checked = %d, want 1 — the verdict WAS formed before the write found the row gone", checked)
	}
	if changed != 0 {
		t.Fatalf("changed = %d, want 0 — a row missing at write time must not be counted as changed", changed)
	}
	if fired {
		t.Fatal("OnSweepComplete must not fire for a row that no longer exists")
	}
}

// A row skipped WITHOUT a catalog call (no server, or not catalog.Checkable)
// must not be paced — there was no upstream request to space out.
func TestSweepDoesNotPaceWhenNoCatalogCallHappened(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{},
		mods:    []store.ServerMod{{ServerID: "ghost", Source: "modrinth", ProjectID: "x"}},
	}
	cat := &fakeCat{byRef: map[string]error{}}
	c := New(st, cat, Options{BatchLimit: 100})
	var sleeps int
	c.sleep = func(time.Duration) { sleeps++ }

	c.Sweep(context.Background())
	if sleeps != 0 {
		t.Fatalf("sleeps = %d, want 0 — no catalog call was made", sleeps)
	}
}

// --- blast-radius gates (review round 1 C3, round 2 Imp-1) ---
//
// modrinth.go maps a 404 to ErrNotFound, and ErrNotFound is a cacheable
// verdict (catalog.go), so a misconfigured base URL or an upstream serving
// 404 for a whole path prefix flips every ok row in the fleet to not_found in
// one sweep. There are two gates, either one abandons the WHOLE run (nothing
// written, nothing dispatched):
//
//   - Gate A ("ok_to_fatal"): okToFatal > 10 AND okToFatal > 25% of checked.
//     No multi-server requirement — even confined to one server, many
//     simultaneously-fatal PREVIOUSLY-OK verdicts point at an upstream defect
//     for that one (type, version) pairing.
//   - Gate B ("empty_to_fatal_multi_server", round 2 Imp-1): Gate A alone is
//     inert exactly on deploy day — after migration 0069 every row starts
//     "", so a 404-shaped outage during the very first sweep produces zero
//     ok -> fatal transitions no matter how bad it is. Gate B counts
//     okToFatal+emptyToFatal, needs a higher fraction (>50%, not >25% — ''
//     -> fatal is the ROUTINE shape of an ordinary version change), and —
//     the condition that makes it correct — only trips when the batch spans
//     MORE THAN ONE server: a single 60-plugin server going 40-fatal on its
//     own owner's version bump must still alert (SweepServer's entire reason
//     to exist), but twenty different servers all going fatal in one run
//     must not — that shape is upstream lying, not twenty owners each having
//     a bad day at once.

// buildOkToFatalFixture returns a fleet of n servers, each with exactly one
// mod that starts "ok" and gets a fatal catalog verdict this sweep — the
// exact shape of the upstream-lies-fleet-wide incident Gate A targets.
func buildOkToFatalFixture(n int) (*fakeStore, *fakeCat) {
	st := &fakeStore{}
	cat := &fakeCat{byRef: map[string]error{}}
	for i := 0; i < n; i++ {
		id := "s" + string(rune('a'+i))
		st.servers = append(st.servers, store.Server{ID: id, Type: "PAPER", Version: "1.21.11"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "modrinth", ProjectID: "p", InstallState: store.ModStateOK})
	}
	cat.byRef["p"] = catalog.ErrNotFound
	return st, cat
}

// buildEmptyToFatalFixture returns n distinct servers, each with exactly one
// mod that has never been checked (InstallState == "") and gets a fatal
// catalog verdict this sweep — the deploy-day shape Gate B targets.
func buildEmptyToFatalFixture(n int) (*fakeStore, *fakeCat) {
	st := &fakeStore{}
	cat := &fakeCat{byRef: map[string]error{"p": catalog.ErrNotFound}}
	for i := 0; i < n; i++ {
		id := "s" + string(rune('a'+i))
		st.servers = append(st.servers, store.Server{ID: id, Type: "PAPER", Version: "1.21.11"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "modrinth", ProjectID: "p"})
	}
	return st, cat
}

func TestSweepAbandonsBatchWhenGateAExceeded(t *testing.T) {
	// 20 rows, all ok -> not_found: 20 > 10 absolute, and 20/20 = 100% > 25%.
	st, cat := buildOkToFatalFixture(20)
	fired := false
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(string, []Change) { fired = true }}))

	checked, changed := c.Sweep(context.Background())
	if checked != 0 || changed != 0 {
		t.Fatalf("checked=%d changed=%d, want 0/0 — the whole batch must be abandoned", checked, changed)
	}
	if len(st.written) != 0 {
		t.Fatalf("written = %+v, want nothing written when the batch is abandoned", st.written)
	}
	if fired {
		t.Fatal("OnSweepComplete must not fire when the batch is abandoned")
	}
}

// Both conditions must hold: a high FRACTION alone (a tiny sweep) must not
// trip Gate A. 3 rows ok -> fatal (75%), but 3 is not > 10 absolute.
func TestSweepDoesNotAbandonBelowAbsoluteThreshold(t *testing.T) {
	st, cat := buildOkToFatalFixture(3)
	// Add one more row that stays healthy, so this isn't a 100%-fatal fixture
	// either — proves the absolute gate alone is what's saving this run.
	st.servers = append(st.servers, store.Server{ID: "shealthy", Type: "PAPER", Version: "1.21.11"})
	st.mods = append(st.mods, store.ServerMod{ServerID: "shealthy", Source: "modrinth", ProjectID: "q", InstallState: store.ModStateOK})
	cat.byRef["q"] = nil

	c := noPause(New(st, cat, Options{BatchLimit: 100}))
	checked, changed := c.Sweep(context.Background())
	if checked != 4 {
		t.Fatalf("checked = %d, want 4 — the gate must not have tripped", checked)
	}
	if changed != 3 {
		t.Fatalf("changed = %d, want 3", changed)
	}
}

// Both conditions must hold: a high ABSOLUTE count alone (in a big fleet)
// must not trip Gate A. 11 bad rows out of 100 checked = 11% < 25%, even
// though 11 > 10 absolute.
func TestSweepDoesNotAbandonBelowFractionThreshold(t *testing.T) {
	st, cat := buildOkToFatalFixture(11)
	for i := 0; i < 89; i++ {
		id := "healthy" + string(rune('a'+i%26)) + string(rune('0'+i/26))
		st.servers = append(st.servers, store.Server{ID: id, Type: "PAPER", Version: "1.21.11"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "modrinth", ProjectID: "q", InstallState: store.ModStateOK})
	}
	cat.byRef["q"] = nil

	c := noPause(New(st, cat, Options{BatchLimit: 1000}))
	checked, changed := c.Sweep(context.Background())
	if checked != 100 {
		t.Fatalf("checked = %d, want 100 — the gate must not have tripped", checked)
	}
	if changed != 11 {
		t.Fatalf("changed = %d, want 11", changed)
	}
}

// Boundary (review round 2, Min-7): okToFatal AT EXACTLY 10 (not > 10) must
// not trip Gate A, even with a fraction well above 25%.
func TestSweepDoesNotAbandonAtExactlyTenOkToFatal(t *testing.T) {
	st, cat := buildOkToFatalFixture(10) // 10 bad, fraction 100% if nothing else is added
	for i := 0; i < 5; i++ {
		id := "healthy" + string(rune('a'+i))
		st.servers = append(st.servers, store.Server{ID: id, Type: "PAPER", Version: "1.21.11"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "modrinth", ProjectID: "q", InstallState: store.ModStateOK})
	}
	cat.byRef["q"] = nil // checked = 15, okToFatal = 10 (66.7%, well above 25%, but not > 10)

	c := noPause(New(st, cat, Options{BatchLimit: 100}))
	checked, changed := c.Sweep(context.Background())
	if checked != 15 || changed != 10 {
		t.Fatalf("checked=%d changed=%d, want 15/10 — okToFatal==10 must not trip Gate A (needs > 10)", checked, changed)
	}
}

// Boundary (review round 2, Min-7): fraction AT EXACTLY 25% (not > 25%) must
// not trip Gate A, even with an absolute count well above 10.
func TestSweepDoesNotAbandonAtExactlyTwentyFivePercent(t *testing.T) {
	st, cat := buildOkToFatalFixture(11) // 11 > 10 absolute
	for i := 0; i < 33; i++ {            // checked = 44, 11/44 = exactly 25%
		id := "healthy" + string(rune('a'+i%26)) + string(rune('0'+i/26))
		st.servers = append(st.servers, store.Server{ID: id, Type: "PAPER", Version: "1.21.11"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "modrinth", ProjectID: "q", InstallState: store.ModStateOK})
	}
	cat.byRef["q"] = nil

	c := noPause(New(st, cat, Options{BatchLimit: 1000}))
	checked, changed := c.Sweep(context.Background())
	if checked != 44 || changed != 11 {
		t.Fatalf("checked=%d changed=%d, want 44/11 — exactly 25%% must not trip Gate A (needs > 25%%)", checked, changed)
	}
}

// A single server's empty-to-fatal transitions must not trip Gate A (it only
// ever counts ok -> fatal) — the fleet-wide Gate B test below covers the
// multi-server deploy-day hole this used to leave open (round 1 locked this
// in as "never abandons"; round 2, Imp-1, found that wrong for the
// multi-server case).
func TestSweepSingleServerEmptyToFatalDoesNotTripGateA(t *testing.T) {
	st, cat := buildEmptyToFatalFixture(1)
	for i := 0; i < 19; i++ {
		id := fmt.Sprintf("p%d", i)
		st.mods = append(st.mods, store.ServerMod{ServerID: "sa", Source: "modrinth", ProjectID: id})
		cat.byRef[id] = catalog.ErrNotFound
	}
	// 20 mods total, all on the one server "sa", all '' -> not_found.

	c := noPause(New(st, cat, Options{BatchLimit: 100}))
	checked, changed := c.Sweep(context.Background())
	if checked != 20 || changed != 20 {
		t.Fatalf("checked=%d changed=%d, want 20/20 — a single server's '' -> fatal rows must not be abandoned", checked, changed)
	}
}

// Regression (review round 3, Imp-2): the FIRST version of Gate B counted
// every server with ANY row in the batch, not just servers going fatal. One
// modded server with 40 genuinely fatal (empty-to-not_found) rows, swept
// alongside twenty UNRELATED healthy servers (one ok row each, no change),
// used to report distinctServers=21 — tripping the multi-server condition
// and suppressing the real single-server break the condition exists to
// protect. Worse on repeat: the abandoned batch would write nothing, so
// checked_at never advances, the same batch head gets re-selected next hour
// and re-abandoned again — the owner never told, indefinitely.
func TestSweepDoesNotAbandonOneFatalServerAmongManyHealthyOnes(t *testing.T) {
	st, cat := buildEmptyToFatalFixture(1) // server "sa", mod "p" -> not_found
	for i := 0; i < 39; i++ {
		id := fmt.Sprintf("fatal%d", i)
		st.mods = append(st.mods, store.ServerMod{ServerID: "sa", Source: "modrinth", ProjectID: id})
		cat.byRef[id] = catalog.ErrNotFound
	}
	// "sa" now has 40 mods total, all '' -> not_found — a real, single-server
	// break well above both of Gate B's thresholds (40 > 10, 100% > 50%).
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("healthy%d", i)
		st.servers = append(st.servers, store.Server{ID: id, Type: "PAPER", Version: "1.21.11"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "modrinth", ProjectID: "q", InstallState: store.ModStateOK})
	}
	cat.byRef["q"] = nil // twenty unrelated servers, each with one already-ok row that stays ok

	var gotServerID string
	var gotChanges []Change
	fireCount := 0
	abandoned := false
	c := noPause(New(st, cat, Options{
		BatchLimit: 100,
		OnSweepComplete: func(serverID string, changes []Change) {
			fireCount++
			gotServerID = serverID
			gotChanges = changes
		},
		OnBatchAbandoned: func(BatchAbandoned) { abandoned = true },
	}))

	checked, changed := c.Sweep(context.Background())
	if abandoned {
		t.Fatal("Gate B must not trip: only ONE server is actually going fatal, the other twenty are healthy")
	}
	if checked != 60 || changed != 40 {
		t.Fatalf("checked=%d changed=%d, want 60/40", checked, changed)
	}
	if fireCount != 1 || gotServerID != "sa" || len(gotChanges) != 40 {
		t.Fatalf("fireCount=%d server=%q changes=%d, want 1/sa/40 — the real break must still reach the owner", fireCount, gotServerID, len(gotChanges))
	}
}

// Gate B (review round 2, Imp-1): the deploy-day hole. Twenty DIFFERENT
// servers all going empty-to-fatal in one sweep — the exact shape a 404-shaped
// catalog outage produces during the very first sweep after migration 0069,
// when every row starts "" and Gate A (ok -> fatal only) cannot see it.
func TestSweepAbandonsBatchWhenGateBExceeded(t *testing.T) {
	st, cat := buildEmptyToFatalFixture(20)
	fired := false
	abandonedFired := false
	var got BatchAbandoned
	c := noPause(New(st, cat, Options{
		BatchLimit:      100,
		OnSweepComplete: func(string, []Change) { fired = true },
		OnBatchAbandoned: func(a BatchAbandoned) {
			abandonedFired = true
			got = a
		},
	}))

	checked, changed := c.Sweep(context.Background())
	if checked != 0 || changed != 0 {
		t.Fatalf("checked=%d changed=%d, want 0/0 — Gate B must abandon this run", checked, changed)
	}
	if len(st.written) != 0 {
		t.Fatalf("written = %+v, want nothing written", st.written)
	}
	if fired {
		t.Fatal("OnSweepComplete must not fire when Gate B abandons the batch")
	}
	if !abandonedFired {
		t.Fatal("OnBatchAbandoned must fire when Gate B abandons the batch")
	}
	if got.Reason != "empty_to_fatal_multi_server" || got.Checked != 20 || got.FlaggedRows != 20 || got.DistinctServers != 20 {
		t.Fatalf("BatchAbandoned = %+v", got)
	}
}

// Boundary (review round 2, Min-7 named Gate A's boundaries explicitly;
// covering Gate B's own here too): flagged rows AT EXACTLY 10 (not > 10)
// must not trip Gate B, even multi-server and well above 50%.
func TestSweepDoesNotAbandonAtExactlyTenForGateB(t *testing.T) {
	st, cat := buildEmptyToFatalFixture(10) // 10 distinct servers, all '' -> fatal
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("healthy%d", i)
		st.servers = append(st.servers, store.Server{ID: id, Type: "PAPER", Version: "1.21.11"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "modrinth", ProjectID: "q", InstallState: store.ModStateOK})
	}
	cat.byRef["q"] = nil
	// checked = 15, flagged = 10 (66.7%, well above 50%, but not > 10). Only
	// 10 distinct servers, not 15 — the 5 "healthy" servers never flip to
	// fatal, and distinctServers counts only flaggedServers (review round 3,
	// Imp-2), not every server that happened to share the sweep.

	c := noPause(New(st, cat, Options{BatchLimit: 100}))
	checked, changed := c.Sweep(context.Background())
	// The 5 "healthy" rows are already ok and stay ok — the write still
	// happens (checked_at advances) and the query returns the row's true
	// pre-image (round 3: not a rows-affected count), which sweepBatch
	// compares to the freshly-computed state and finds unchanged — only the
	// 10 '' -> fatal rows actually change.
	if checked != 15 || changed != 10 {
		t.Fatalf("checked=%d changed=%d, want 15/10 — flagged==10 must not trip Gate B (needs > 10)", checked, changed)
	}
}

// Boundary (review round 2, Min-7): fraction AT EXACTLY 50% (not > 50%)
// must not trip Gate B, even multi-server and well above 10 absolute.
func TestSweepDoesNotAbandonAtExactlyFiftyPercentForGateB(t *testing.T) {
	st, cat := buildEmptyToFatalFixture(11) // 11 > 10 absolute
	for i := 0; i < 11; i++ {               // checked = 22, 11/22 = exactly 50%
		id := fmt.Sprintf("healthy%d", i)
		st.servers = append(st.servers, store.Server{ID: id, Type: "PAPER", Version: "1.21.11"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "modrinth", ProjectID: "q", InstallState: store.ModStateOK})
	}
	cat.byRef["q"] = nil

	c := noPause(New(st, cat, Options{BatchLimit: 100}))
	checked, changed := c.Sweep(context.Background())
	if checked != 22 || changed != 11 {
		t.Fatalf("checked=%d changed=%d, want 22/11 — exactly 50%% must not trip Gate B (needs > 50%%)", checked, changed)
	}
}

// The multi-server condition is what makes Gate B correct: a SINGLE server
// with the exact same counts (well above both the absolute and the 50%
// threshold) must NOT be abandoned — SweepServer's entire reason to exist is
// alerting on exactly this shape.
func TestSweepDoesNotAbandonSingleServerAboveGateBThresholds(t *testing.T) {
	st, cat := buildEmptyToFatalFixture(1)
	for i := 0; i < 59; i++ {
		id := fmt.Sprintf("p%d", i)
		st.mods = append(st.mods, store.ServerMod{ServerID: "sa", Source: "modrinth", ProjectID: id})
		if i < 39 {
			cat.byRef[id] = catalog.ErrNotFound // 40 fatal total (incl. "p"), of 60
		} else {
			cat.byRef[id] = nil
		}
	}
	// 60 mods on one server: 40 '' -> fatal (66.7%, > 50%, and 40 > 10) but
	// distinctServers == 1.

	// Register OnSweepComplete and assert it actually fires (review round 3
	// minor): this test's own comment claims "must still alert", but a prior
	// version only checked the checked/changed counters — a batch can be
	// unabandoned yet still fail to reach OnSweepComplete for an unrelated
	// reason, and this test would not have noticed.
	fireCount := 0
	var gotServerID string
	var gotChanges []Change
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(serverID string, changes []Change) {
		fireCount++
		gotServerID = serverID
		gotChanges = changes
	}}))
	checked, changed := c.Sweep(context.Background())
	if checked != 60 || changed != 60 {
		t.Fatalf("checked=%d changed=%d, want 60/60 — a single server must still alert on its own version bump", checked, changed)
	}
	// All 60 rows change (every one starts InstallState=="", including the
	// 20 that resolve to "ok" — a real transition, just not a fatal one).
	if fireCount != 1 || gotServerID != "sa" || len(gotChanges) != 60 {
		t.Fatalf("fireCount=%d server=%q changes=%d, want 1/sa/60 — OnSweepComplete must actually fire for this server", fireCount, gotServerID, len(gotChanges))
	}
}

func TestSweepDoesNotFireOnBatchAbandonedOnNormalCompletion(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11"}},
		mods:    []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "good"}},
	}
	cat := &fakeCat{byRef: map[string]error{"good": nil}}
	fired := false
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnBatchAbandoned: func(BatchAbandoned) { fired = true }}))

	c.Sweep(context.Background())
	if fired {
		t.Fatal("OnBatchAbandoned must not fire on a normal, non-abandoned sweep")
	}
}

// --- context cancellation mid-batch (review round 2, Min-1) ---

// A context that dies partway through the verdict-forming loop (process
// shutdown, most likely) must not go on to attempt N writes that would all
// fail identically against that same dead context — a log-line storm for one
// event. Nothing should be written, and OnSweepComplete must not fire.
func TestSweepCancelledMidBatchWritesNothing(t *testing.T) {
	st := &fakeStore{}
	cat := &fakeCat{byRef: map[string]error{}}
	ctx, cancel := context.WithCancel(context.Background())
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("s%d", i)
		st.servers = append(st.servers, store.Server{ID: id, Type: "PAPER", Version: "1.21.11"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "modrinth", ProjectID: "p"})
	}
	// Cancel the context from inside the fake catalog itself, after the
	// second call — simulating a shutdown signal arriving mid-sweep.
	calls := 0
	cat.byRef["p"] = nil
	catFn := &cancelingCat{fakeCat: cat, cancel: cancel, cancelAfter: 2, calls: &calls}

	fired := false
	c := noPause(New(st, catFn, Options{BatchLimit: 100, OnSweepComplete: func(string, []Change) { fired = true }}))

	checked, changed := c.Sweep(ctx)
	if checked != 0 || changed != 0 {
		t.Fatalf("checked=%d changed=%d, want 0/0 — a mid-batch cancellation must write nothing", checked, changed)
	}
	if len(st.written) != 0 {
		t.Fatalf("written = %+v, want nothing written after a mid-batch cancellation", st.written)
	}
	if fired {
		t.Fatal("OnSweepComplete must not fire after a mid-batch cancellation")
	}
}

// cancelingCat wraps fakeCat and cancels the sweep's own context after
// cancelAfter calls, to simulate a real shutdown arriving mid-batch.
type cancelingCat struct {
	*fakeCat
	cancel      context.CancelFunc
	cancelAfter int
	calls       *int
}

func (c *cancelingCat) ProjectInstallable(ctx context.Context, platform, ref, serverType, mcVersion string) error {
	*c.calls++
	if *c.calls > c.cancelAfter {
		c.cancel()
	}
	return c.fakeCat.ProjectInstallable(ctx, platform, ref, serverType, mcVersion)
}

// --- Change.AccountID (review round 2, Min-2) ---

// Change carries AccountID from the same server snapshot as Hostname, so a
// caller writing one audit row per plugin does not need one GetServer call
// per plugin just to resolve the account.
func TestChangeCarriesAccountID(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "PAPER", Version: "1.21.11", AccountID: "acct-9"}},
		mods:    []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "beta", InstallState: store.ModStateOK}},
	}
	cat := &fakeCat{byRef: map[string]error{"beta": catalog.ErrPrereleaseOnly}}
	var got Change
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(_ string, changes []Change) { got = changes[0] }}))

	c.Sweep(context.Background())
	if got.AccountID != "acct-9" {
		t.Fatalf("AccountID = %q, want acct-9", got.AccountID)
	}
}

// A pin that outlived a version change: the project still installs here, but
// its pinned build is not published for the server's new version. Stored as
// the advisory pin_mismatch — never a fatal state, because a fatal verdict
// drops the entry from the install and the pinned jar may well run.
func TestSweepFlagsAPinnedBuildNotPublishedForTheServer(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "NEOFORGE", Version: "1.21.4"}},
		mods: []store.ServerMod{
			{ServerID: "s1", Source: "modrinth", ProjectID: "pixelmon", VersionSpec: "old", InstallState: store.ModStateOK},
			{ServerID: "s1", Source: "modrinth", ProjectID: "jei", VersionSpec: "fits", InstallState: store.ModStateOK},
			{ServerID: "s1", Source: "curseforge", ProjectID: "238222", VersionSpec: "jei.jar"},
		},
	}
	cat := &fakeCat{pins: map[string]error{
		"pixelmon|old":   catalog.ErrPinNotABuild,
		"238222|jei.jar": catalog.ErrCFFileIDRequired,
	}}
	var changes []Change
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnSweepComplete: func(_ string, ch []Change) { changes = append(changes, ch...) }}))
	c.Sweep(context.Background())

	for k, want := range map[string]string{
		"s1|modrinth|pixelmon": store.ModStatePinMismatch,
		"s1|modrinth|jei":      store.ModStateOK,
	} {
		if st.written[k] != want {
			t.Errorf("%s = %q, want %q", k, st.written[k], want)
		}
	}
	if store.IsFatalModState(store.ModStatePinMismatch) {
		t.Fatal("pin_mismatch must stay advisory: a fatal state drops the entry from the install")
	}
	if len(changes) != 1 {
		t.Errorf("changes = %+v, want the one pin_mismatch transition", changes)
	}
	// A CF pin that is not a file id is not "unpublished" — it is not a
	// build reference at all; no verdict is formed about it (review M-6).
	if v, ok := st.written["s1|curseforge|238222"]; ok {
		t.Errorf("non-file-id CF pin got verdict %q, want none written", v)
	}
}

// Not knowing whether the pin fits is not an ok: the stored verdict stays.
func TestSweepLeavesAPinnedRowAloneWhenThePinCannotBeChecked(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "NEOFORGE", Version: "1.21.4"}},
		mods:    []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "pixelmon", VersionSpec: "old", InstallState: store.ModStatePinMismatch}},
	}
	cat := &fakeCat{pins: map[string]error{"pixelmon|old": errors.New("modrinth 502")}}
	checked, _ := noPause(New(st, cat, Options{BatchLimit: 100})).Sweep(context.Background())
	if checked != 0 || len(st.written) != 0 {
		t.Fatalf("checked=%d written=%v, want nothing written", checked, st.written)
	}
}

// The pin is asked about only where it can add something: pinned rows whose
// project-level verdict is ok. An unpinned row, or a pinned row already fatal
// for the project, costs no extra upstream call.
func TestSweepAsksAboutThePinOnlyForPinnedHealthyRows(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "NEOFORGE", Version: "1.21.4"}},
		mods: []store.ServerMod{
			{ServerID: "s1", Source: "modrinth", ProjectID: "unpinned"},
			{ServerID: "s1", Source: "modrinth", ProjectID: "gone", VersionSpec: "x"},
			{ServerID: "s1", Source: "modrinth", ProjectID: "ok", VersionSpec: "y"},
		},
	}
	cat := &fakeCat{byRef: map[string]error{"gone": catalog.ErrNotFound}}
	noPause(New(st, cat, Options{BatchLimit: 100})).Sweep(context.Background())
	if cat.pinCalls != 1 {
		t.Fatalf("PinFits calls = %d, want 1 (only the pinned healthy row)", cat.pinCalls)
	}
	if st.written["s1|modrinth|gone"] != store.ModStateNotFound {
		t.Errorf("gone = %q", st.written["s1|modrinth|gone"])
	}
}

// Review M-1: a pin the owner changed mid-sweep must not receive the verdict
// computed for the pin it replaced.
func TestSweepDoesNotWriteAPinVerdictOntoANewPin(t *testing.T) {
	st := &fakeStore{
		servers:             []store.Server{{ID: "s1", Type: "NEOFORGE", Version: "1.21.4"}},
		mods:                []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "pixelmon", VersionSpec: "old", InstallState: store.ModStateOK}},
		repinnedAtWriteTime: map[string]string{"s1|modrinth|pixelmon": "new"},
	}
	cat := &fakeCat{pins: map[string]error{"pixelmon|old": catalog.ErrPinNotABuild}}
	_, changed := noPause(New(st, cat, Options{BatchLimit: 100})).Sweep(context.Background())
	if changed != 0 || len(st.written) != 0 {
		t.Fatalf("changed=%d written=%v: the old pin's verdict landed on the new pin", changed, st.written)
	}
}

// Review M-2: pin_mismatch flipping on many servers at once is the shape of
// an upstream outage (a CF files 404), not of owners' version changes — the
// run is abandoned like Gates A and B, and nothing is written.
func TestSweepAbandonsAFleetWidePinMismatchWave(t *testing.T) {
	st := &fakeStore{}
	cat := &fakeCat{pins: map[string]error{}}
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("s%d", i)
		st.servers = append(st.servers, store.Server{ID: id, Type: "NEOFORGE", Version: "1.21.1"})
		st.mods = append(st.mods, store.ServerMod{ServerID: id, Source: "curseforge", ProjectID: "389487", VersionSpec: fmt.Sprint(7000 + i), InstallState: store.ModStateOK})
		cat.pins[fmt.Sprintf("389487|%d", 7000+i)] = catalog.ErrPinNotABuild
	}
	var abandoned []BatchAbandoned
	c := noPause(New(st, cat, Options{BatchLimit: 100, OnBatchAbandoned: func(a BatchAbandoned) { abandoned = append(abandoned, a) }}))
	if checked, _ := c.Sweep(context.Background()); checked != 0 {
		t.Fatalf("checked = %d, want 0 (abandoned)", checked)
	}
	if len(abandoned) != 1 || abandoned[0].Reason != "to_pin_mismatch_multi_server" || len(st.written) != 0 {
		t.Fatalf("abandoned = %+v, written = %v", abandoned, st.written)
	}
}

// Review M-7: the extra PinFits call is paced like the project-level one.
func TestSweepPacesThePinCheck(t *testing.T) {
	st := &fakeStore{
		servers: []store.Server{{ID: "s1", Type: "NEOFORGE", Version: "1.21.1"}},
		mods:    []store.ServerMod{{ServerID: "s1", Source: "modrinth", ProjectID: "pixelmon", VersionSpec: "tY57GRtu"}},
	}
	c := New(st, &fakeCat{}, Options{BatchLimit: 100})
	sleeps := 0
	c.sleep = func(time.Duration) { sleeps++ }
	c.Sweep(context.Background())
	if sleeps != 2 {
		t.Fatalf("sleeps = %d, want 2 (project check + pin check)", sleeps)
	}
}
