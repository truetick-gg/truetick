package main

import (
	"context"
	"errors"
	"testing"
)

// recordingPruner records every retention call the daily sweep makes.
type recordingPruner struct {
	notifications  []int32
	linkCodes      int
	serverEvents   []int
	diagnostics    []int32
	failEverything bool
}

func (p *recordingPruner) DeleteOldNotifications(_ context.Context, days int32) error {
	p.notifications = append(p.notifications, days)
	return p.err()
}

func (p *recordingPruner) DeleteExpiredLinkCodes(context.Context) error {
	p.linkCodes++
	return p.err()
}

func (p *recordingPruner) PruneServerEvents(_ context.Context, days int) (int64, error) {
	p.serverEvents = append(p.serverEvents, days)
	return 3, p.err()
}

func (p *recordingPruner) PruneDiagnostics(_ context.Context, days int32) error {
	p.diagnostics = append(p.diagnostics, days)
	return p.err()
}

func (p *recordingPruner) err() error {
	if p.failEverything {
		return errors.New("db down")
	}
	return nil
}

// TestDailyPruneSweepsDiagnostics: server_diagnostics rows accumulate with no
// retention of their own — a schema cannot express one (the same note
// main.go carries about migration 0062 and tick minutes). store.
// PruneDiagnostics existed from Task 5 with NO caller anywhere in the
// repository, the only Prune* in the codebase in that state, while both its
// neighbours were conducted (PruneServerEvents here, PruneTickMinutes from
// BucketWriter.Run). Design doc §3 states retention as a requirement and
// leaves only the NUMBER open, so an uncalled prune is an unmet requirement,
// not a deferred decision.
func TestDailyPruneSweepsDiagnostics(t *testing.T) {
	p := &recordingPruner{}
	dailyPrune(context.Background(), p, func(string, ...any) {})

	if len(p.diagnostics) != 1 {
		t.Fatalf("PruneDiagnostics called %d times, want exactly 1 per sweep", len(p.diagnostics))
	}
	if p.diagnostics[0] != diagnosticRetentionDays {
		t.Fatalf("PruneDiagnostics(days=%d), want the named retention constant %d", p.diagnostics[0], diagnosticRetentionDays)
	}
}

// TestDailyPruneKeepsSweepingItsExistingTables: the new call must not be
// bolted on in a way that displaces the three sweeps already there.
func TestDailyPruneKeepsSweepingItsExistingTables(t *testing.T) {
	p := &recordingPruner{}
	dailyPrune(context.Background(), p, func(string, ...any) {})

	if len(p.notifications) != 1 || p.notifications[0] != 30 {
		t.Fatalf("notifications prune = %v, want one call at 30 days", p.notifications)
	}
	if p.linkCodes != 1 {
		t.Fatalf("link-code prune called %d times, want 1", p.linkCodes)
	}
	if len(p.serverEvents) != 1 || p.serverEvents[0] != 90 {
		t.Fatalf("server_events prune = %v, want one call at 90 days", p.serverEvents)
	}
}

// TestDailyPruneIsBestEffort: one table failing must not skip the others.
// The sweep runs on a 24h ticker, so a sweep that aborts on the first error
// leaves every later table unpruned for a full day — and the failure that
// most plausibly hits one call (a transient DB error) hits it alone.
func TestDailyPruneIsBestEffort(t *testing.T) {
	p := &recordingPruner{failEverything: true}
	var logged int
	dailyPrune(context.Background(), p, func(string, ...any) { logged++ })

	if len(p.notifications) != 1 || p.linkCodes != 1 || len(p.serverEvents) != 1 || len(p.diagnostics) != 1 {
		t.Fatalf("a failing call stopped the sweep: notifications=%v links=%d events=%v diagnostics=%v",
			p.notifications, p.linkCodes, p.serverEvents, p.diagnostics)
	}
	if logged != 4 {
		t.Fatalf("logged %d failures, want one line per failing table", logged)
	}
}
