package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"mchost/internal/diagnose"
	"mchost/internal/store"
)

// These four tests used to call autoSnapshotToStoreDiagnostic directly — this
// package's own independent copy of internal/api's snapshotToStore. Task 10b
// (ruling R28) deleted that copy: newAutoDiagnosticSaver now delegates to the
// exported api.SnapshotToStore, the same converter RunServerDiagnostic uses,
// so there is exactly one implementation of "how a diagnose.Snapshot becomes
// a server_diagnostics row" left in the codebase. The characterization these
// tests protect — unmeasured stays nil, a real zero survives as zero, the
// content-detail jsonb shape, "no detail" stays nil not an empty blob — still
// matters just as much reached through the shared helper, so they are kept
// here, retargeted to go through newAutoDiagnosticSaver/fakeAutoDiagnosticInserter
// instead of the deleted function. internal/api/diagnostics_test.go carries
// its own copy of the same characterization directly against
// api.SnapshotToStore (TestSnapshotToStoreKeepsUnmeasuredNil and siblings) —
// this file's version additionally proves the WIRING (this package's saver
// really calls through, not a second copy under a new name).

// TestNewAutoDiagnosticSaverKeepsUnmeasuredNil is the load-bearing honesty
// test of this file's wiring: an unmeasured block must come back as a nil
// pointer, never a fabricated 0.
func TestNewAutoDiagnosticSaverKeepsUnmeasuredNil(t *testing.T) {
	fake := &fakeAutoDiagnosticInserter{}
	save := newAutoDiagnosticSaver(fake, time.Now)
	snap := diagnose.Snapshot{
		ServerID: "s1", NodeID: "eu-3", CoreType: "PAPER", MCVersion: "1.21.11",
		Platform: diagnose.Platform{Block: diagnose.Block{Absent: "node did not answer"}},
		Content:  diagnose.Content{Block: diagnose.Block{Absent: "core has no census commands"}},
	}
	if err := save(context.Background(), snap); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := fake.got
	if got.ThrottledPct != nil {
		t.Fatalf("ThrottledPct = %v, want nil", *got.ThrottledPct)
	}
	if got.GCWallPct != nil {
		t.Fatalf("GCWallPct = %v, want nil", *got.GCWallPct)
	}
	if got.HeapUsedBytes != nil || got.HeapMaxBytes != nil {
		t.Fatal("heap fields set on an unmeasured platform block")
	}
	if got.TickingEntities != nil {
		t.Fatal("TickingEntities set on an unmeasured content block")
	}
	if got.PlatformAbsent != "node did not answer" || got.ContentAbsent != "core has no census commands" {
		t.Fatalf("absent reasons not preserved verbatim: %+v", got)
	}
	if got.Kind != "auto" || got.Depth != "counters" {
		t.Fatalf("kind/depth = %q/%q, want auto/counters", got.Kind, got.Depth)
	}
}

// TestNewAutoDiagnosticSaverMeasuredZeroSurvives is the other half: a REAL
// zero must come back as a real zero, not collapse into the same nil an
// unmeasured block produces — otherwise the row cannot distinguish "clean"
// from "unknown."
func TestNewAutoDiagnosticSaverMeasuredZeroSurvives(t *testing.T) {
	fake := &fakeAutoDiagnosticInserter{}
	save := newAutoDiagnosticSaver(fake, time.Now)
	block := diagnose.Block{MeasuredAt: time.Unix(1000, 0)}
	platform := diagnose.NewMeasuredPlatform(block, 60, 0, 100_000, 0, true, 6.5, 0, 0, true)
	snap := diagnose.Snapshot{ServerID: "s1", Platform: platform}

	if err := save(context.Background(), snap); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := fake.got
	if got.ThrottledPct == nil {
		t.Fatal("a measured 0% throttling came back as absent")
	}
	if *got.ThrottledPct != 0 {
		t.Fatalf("ThrottledPct = %v, want 0", *got.ThrottledPct)
	}
	if got.GCWallPct == nil || *got.GCWallPct != 0 {
		t.Fatal("a measured 0% GC came back as absent or nonzero")
	}
	if got.HeapUsedBytes == nil || *got.HeapUsedBytes != 0 {
		t.Fatal("a measured 0-byte heap reading came back as absent")
	}
}

// TestNewAutoDiagnosticSaverContentDetailRoundTrips checks the jsonb blob's
// shape matches internal/api/diagnostics.go's contentDetailJSON key names
// exactly ("mobCaps"/"topEntities") — both auto and manual rows share one
// column and one downstream parser (the panel), so the two kinds must agree
// on the wire. Now trivially true (both kinds go through the same
// api.SnapshotToStore), but kept as a regression lock on the wire shape
// itself.
func TestNewAutoDiagnosticSaverContentDetailRoundTrips(t *testing.T) {
	fake := &fakeAutoDiagnosticInserter{}
	save := newAutoDiagnosticSaver(fake, time.Now)
	snap := diagnose.Snapshot{
		ServerID: "s1",
		Content: diagnose.Content{
			Block:           diagnose.Block{MeasuredAt: time.Unix(1000, 0)},
			TickingEntities: 2871,
			MobCaps:         []diagnose.MobCap{{Category: "creature", Current: 1416, Cap: 205}},
			TopEntities:     []diagnose.EntityCount{{Type: "minecraft:cow", Count: 900}},
		},
	}
	if err := save(context.Background(), snap); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := fake.got
	if got.ContentDetail == nil {
		t.Fatal("content detail dropped despite mob caps and top entities present")
	}
	if got.TickingEntities == nil || *got.TickingEntities != 2871 {
		t.Fatalf("TickingEntities = %v, want 2871", got.TickingEntities)
	}
	var decoded map[string]any
	if err := json.Unmarshal(got.ContentDetail, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := decoded["mobCaps"]; !ok {
		t.Fatalf("jsonb missing \"mobCaps\" key, got keys %v", decoded)
	}
	if _, ok := decoded["topEntities"]; !ok {
		t.Fatalf("jsonb missing \"topEntities\" key, got keys %v", decoded)
	}
}

// TestNewAutoDiagnosticSaverNoDetailIsNilNotEmptyBlob: an entirely-unmeasured
// content block must produce a nil ContentDetail, not an empty-but-present
// JSON object — matching store.Diagnostic's "nil = no detail" contract.
func TestNewAutoDiagnosticSaverNoDetailIsNilNotEmptyBlob(t *testing.T) {
	fake := &fakeAutoDiagnosticInserter{}
	save := newAutoDiagnosticSaver(fake, time.Now)
	if err := save(context.Background(), diagnose.Snapshot{ServerID: "s1"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if fake.got.ContentDetail != nil {
		t.Fatalf("ContentDetail = %s, want nil", fake.got.ContentDetail)
	}
}

// fakeAutoDiagnosticInserter is a minimal autoDiagnosticInserter fake —
// records the one row it was handed, no Postgres required.
type fakeAutoDiagnosticInserter struct {
	got   store.Diagnostic
	calls int
	err   error
}

func (f *fakeAutoDiagnosticInserter) InsertDiagnostic(_ context.Context, d store.Diagnostic) error {
	f.got = d
	f.calls++
	return f.err
}

// TestNewAutoDiagnosticSaverPersistsWithAutoKindAndCountersDepth: the saver
// AutoSnapshotter drives must always write kind="auto", depth="counters"
// (this slice never takes a profile-depth auto-snapshot — see the saver's
// own doc comment), stamp a fresh id, and stamp CreatedAt from the injected
// clock rather than leaving it at the Snapshot's own zero value.
func TestNewAutoDiagnosticSaverPersistsWithAutoKindAndCountersDepth(t *testing.T) {
	fake := &fakeAutoDiagnosticInserter{}
	fixedNow := time.Unix(5000, 0)
	save := newAutoDiagnosticSaver(fake, func() time.Time { return fixedNow })

	err := save(context.Background(), diagnose.Snapshot{ServerID: "s1", NodeID: "eu-3"})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if fake.calls != 1 {
		t.Fatalf("InsertDiagnostic called %d times, want 1", fake.calls)
	}
	if fake.got.Kind != "auto" || fake.got.Depth != "counters" {
		t.Fatalf("kind/depth = %q/%q, want auto/counters", fake.got.Kind, fake.got.Depth)
	}
	if fake.got.ServerID != "s1" || fake.got.NodeID != "eu-3" {
		t.Fatalf("identity not carried through: %+v", fake.got)
	}
	if len(fake.got.ID) != 32 {
		t.Fatalf("ID = %q, want a 32-hex-char id", fake.got.ID)
	}
	if !fake.got.CreatedAt.Equal(fixedNow) {
		t.Fatalf("CreatedAt = %v, want %v (the injected clock)", fake.got.CreatedAt, fixedNow)
	}
}

// TestNewAutoDiagnosticSaverPropagatesStoreError: a store failure must
// surface to the caller (AutoSnapshotter logs and drops it) rather than
// being swallowed here.
func TestNewAutoDiagnosticSaverPropagatesStoreError(t *testing.T) {
	fake := &fakeAutoDiagnosticInserter{err: context.DeadlineExceeded}
	save := newAutoDiagnosticSaver(fake, time.Now)
	if err := save(context.Background(), diagnose.Snapshot{ServerID: "s1"}); err == nil {
		t.Fatal("expected the store error to propagate")
	}
}
