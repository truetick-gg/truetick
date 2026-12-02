package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/serverstats"
	"mchost/internal/store"
)

// diagnoseProbeFakeConn is a minimal serverstats.RCONConn fake: it answers a
// canned response per command, recording every command it saw.
type diagnoseProbeFakeConn struct {
	responses map[string]string
	execErr   error
	closed    bool
	execCmds  []string
}

func (f *diagnoseProbeFakeConn) Exec(cmd string) (string, error) {
	f.execCmds = append(f.execCmds, cmd)
	if f.execErr != nil {
		return "", f.execErr
	}
	return f.responses[cmd], nil
}

func (f *diagnoseProbeFakeConn) Close() error {
	f.closed = true
	return nil
}

// diagnoseProbeFakeStats returns a fixed successful reading on every call —
// enough to make PlatformProbe.Measure's stats leg succeed twice (it always
// reads stats before and after its window, window=0 in these tests).
func diagnoseProbeFakeStats(ctx context.Context, container string) (lifecycle.ContainerStats, error) {
	return lifecycle.ContainerStats{Throttle: lifecycle.Throttling{Known: true, Periods: 1000, ThrottledPeriods: 10}}, nil
}

func diagnoseProbeNoGC(context.Context, string) (serverstats.GCReading, error) {
	return serverstats.GCReading{}, errors.New("no exporter")
}

func diagnoseProbeNoHeap(context.Context, string) (uint64, uint64, error) {
	return 0, 0, errors.New("no exporter")
}

func baseDiagnoseProbeDeps() diagnoseProbeDeps {
	return diagnoseProbeDeps{
		nodeID: "eu-3",
		specOf: func(id string) (store.Server, bool) {
			return store.Server{ID: id, Type: "PAPER", Version: "1.21.11", Container: "mc_" + id, Addr: "10.0.0.1:25565", RamMB: 4096}, true
		},
		stats:         diagnoseProbeFakeStats,
		gc:            diagnoseProbeNoGC,
		heap:          diagnoseProbeNoHeap,
		window:        0,
		now:           func() time.Time { return time.Unix(1_700_000_000, 0) },
		heapURLFor:    func(string, string) string { return "" },
		quotaCoresFor: func(int) float64 { return 6.5 },
		rconAddrFor:   func(string) (string, error) { return "10.0.0.1:26565", nil },
		rconDial: func(string) (serverstats.RCONConn, error) {
			return nil, errors.New("rconDial not stubbed for this test")
		},
		levelNameFor: func(string) (string, error) { return "", nil },
	}
}

// TestNewDiagnoseProbeUnknownServerErrors: specOf returning !ok must error
// out — never a zero-value Snapshot standing in for "no spec on this node"
// (the exact contract cluster.NodeClient.Diagnose's doc comment demands of
// every leg).
func TestNewDiagnoseProbeUnknownServerErrors(t *testing.T) {
	deps := baseDiagnoseProbeDeps()
	deps.specOf = func(string) (store.Server, bool) { return store.Server{}, false }
	probe := newDiagnoseProbe(deps)

	_, err := probe(context.Background(), "ghost", true)
	if err == nil {
		t.Fatal("probe returned nil error for a server with no spec on this node")
	}
}

// TestNewDiagnoseProbePlatformOnlySkipsRCON: includeContent=false must
// measure Platform but never touch RCON at all — a caller that only wants
// the cheap platform block must not pay for (or trigger) the census.
func TestNewDiagnoseProbePlatformOnlySkipsRCON(t *testing.T) {
	deps := baseDiagnoseProbeDeps()
	dialCalled := false
	deps.rconDial = func(string) (serverstats.RCONConn, error) {
		dialCalled = true
		return nil, errors.New("must not be called when includeContent=false")
	}
	probe := newDiagnoseProbe(deps)

	snap, err := probe(context.Background(), "s1", false)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if !snap.Platform.Measured() {
		t.Fatal("Platform arrived unmeasured for a healthy stats reader")
	}
	if snap.Content.Measured() {
		t.Fatal("Content arrived measured when includeContent=false")
	}
	if dialCalled {
		t.Fatal("rconDial was called even though includeContent=false")
	}
}

// TestNewDiagnoseProbeContentMeasuresThroughRCON: includeContent=true with a
// real level-name and a working RCON fake must produce a measured Content
// block from the parsed mobcaps/entity-list responses.
func TestNewDiagnoseProbeContentMeasuresThroughRCON(t *testing.T) {
	deps := baseDiagnoseProbeDeps()
	deps.levelNameFor = func(id string) (string, error) {
		if id != "s1" {
			t.Fatalf("levelNameFor got id %q, want s1", id)
		}
		return "smp", nil
	}
	var gotAddr string
	conn := &diagnoseProbeFakeConn{responses: map[string]string{
		"paper mobcaps smp":       "monster: 70/70",
		"paper entity list * smp": "1400 (5) : minecraft:cow",
	}}
	deps.rconDial = func(addr string) (serverstats.RCONConn, error) {
		gotAddr = addr
		return conn, nil
	}
	probe := newDiagnoseProbe(deps)

	snap, err := probe(context.Background(), "s1", true)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if gotAddr != "10.0.0.1:26565" {
		t.Fatalf("rconDial got addr %q, want 10.0.0.1:26565", gotAddr)
	}
	if !conn.closed {
		t.Fatal("RCON connection was never closed")
	}
	if !snap.Content.Measured() {
		t.Fatal("Content arrived unmeasured despite a working RCON fake")
	}
	if len(snap.Content.MobCaps) != 1 || snap.Content.MobCaps[0].Category != "monster" {
		t.Fatalf("MobCaps = %+v", snap.Content.MobCaps)
	}
	if len(snap.Content.TopEntities) != 1 || snap.Content.TopEntities[0].Type != "minecraft:cow" {
		t.Fatalf("TopEntities = %+v", snap.Content.TopEntities)
	}
	if !snap.Platform.Measured() {
		t.Fatal("Platform arrived unmeasured")
	}
}

// TestNewDiagnoseProbeEmptyLevelNameNeverGuessesWorld: an empty level name
// (no key on disk) must reach diagnose.ContentProbe.Measure AS EMPTY —
// never substituted with a guessed "world". This is the exact rule
// cluster.localNode.SetDiagnoseProbe's doc comment locks down, and the exact
// mistake that lost a customer's live world once before
// (world-import-inert-level-name). The RCON dial must not even happen: an
// empty levelName makes ContentProbe refuse before ever calling conn.Exec.
func TestNewDiagnoseProbeEmptyLevelNameNeverGuessesWorld(t *testing.T) {
	deps := baseDiagnoseProbeDeps()
	deps.levelNameFor = func(string) (string, error) { return "", nil }
	dialCalled := false
	deps.rconDial = func(string) (serverstats.RCONConn, error) {
		dialCalled = true
		return nil, errors.New("must not dial with no level-name")
	}
	probe := newDiagnoseProbe(deps)

	snap, err := probe(context.Background(), "s1", true)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if snap.Content.Measured() {
		t.Fatal("Content arrived measured with no level-name known")
	}
	if snap.Content.Absent == "" {
		t.Fatal("Content.Absent is empty — must name why (no level-name)")
	}
	if dialCalled {
		t.Fatal("rconDial was called despite an empty level-name — never guess a world to aim RCON at")
	}
	if !snap.Platform.Measured() {
		t.Fatal("Platform must still be measured even though Content could not be")
	}
}

// TestNewDiagnoseProbeRCONDialFailureLeavesPlatformIntact: an RCON dial
// error must not take down the platform block — the two blocks are
// independent (Task 8's own routing doc comment: platform is "always
// attempted regardless" of content's fate).
func TestNewDiagnoseProbeRCONDialFailureLeavesPlatformIntact(t *testing.T) {
	deps := baseDiagnoseProbeDeps()
	deps.levelNameFor = func(string) (string, error) { return "smp", nil }
	deps.rconDial = func(string) (serverstats.RCONConn, error) {
		return nil, errors.New("connection refused")
	}
	probe := newDiagnoseProbe(deps)

	snap, err := probe(context.Background(), "s1", true)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if snap.Content.Measured() {
		t.Fatal("Content arrived measured despite a failed RCON dial")
	}
	if snap.Content.Absent == "" {
		t.Fatal("Content.Absent is empty on a dial failure")
	}
	if !snap.Platform.Measured() {
		t.Fatal("Platform must still be measured despite the RCON dial failure")
	}
}

// TestNewDiagnoseProbeIdentityFields verifies NodeID/CoreType/MCVersion are
// filled from the probe's own node id and the resolved spec, not left zero.
func TestNewDiagnoseProbeIdentityFields(t *testing.T) {
	deps := baseDiagnoseProbeDeps()
	probe := newDiagnoseProbe(deps)

	snap, err := probe(context.Background(), "s1", false)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if snap.ServerID != "s1" || snap.NodeID != "eu-3" || snap.CoreType != "PAPER" || snap.MCVersion != "1.21.11" {
		t.Fatalf("identity = %+v", snap)
	}
}
