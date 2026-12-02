package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Integration: needs TEST_DATABASE_URL (compose Postgres). Mirrors discount_test.go.
// tickwait_reports isn't in freshStore's truncate list, so ids are random and the
// featured listing is checked for membership, not an exact count.
func TestTickWaitReportRoundtrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	start := time.Date(2026, 10, 11, 18, 0, 0, 0, time.UTC)
	mine := TickWaitReport{
		ID: "tw" + randID()[:8], PluginVersion: "0.1.0", HostLabel: "Some Host", ServerSoftware: "Paper",
		MCVersion: "1.21.11", CPUModel: "Intel", WindowStart: start, WindowEnd: start.Add(2 * time.Hour),
		Minutes: 120, Payload: []byte(`{"schema":1}`),
	}
	fleet := mine
	fleet.ID = "tw" + randID()[:8]
	fleet.FleetNodeID, fleet.FleetRegion = "eu-1", "eu"

	for _, r := range []TickWaitReport{mine, fleet} {
		if err := s.InsertTickWaitReport(ctx, r, "hash-"+r.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GetTickWaitReport(ctx, fleet.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HostLabel != "Some Host" || got.FleetNodeID != "eu-1" || got.FleetRegion != "eu" || got.Minutes != 120 ||
		!got.WindowStart.Equal(start) {
		t.Fatalf("roundtrip: %+v", got)
	}

	listed := func() (bool, bool) {
		list, err := s.ListFeaturedTickWaitReports(ctx, 50)
		if err != nil {
			t.Fatal(err)
		}
		seenMine, seenFleet := false, false
		for _, r := range list {
			seenMine = seenMine || r.ID == mine.ID
			seenFleet = seenFleet || r.ID == fleet.ID
		}
		return seenMine, seenFleet
	}
	// Coming from a node address isn't enough: only an operator's mark lists a report as ours.
	if m, f := listed(); m || f {
		t.Fatalf("unfeatured reports listed: mine=%v fleet=%v", m, f)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE tickwait_reports SET featured_at = now() WHERE id = $1`, fleet.ID); err != nil {
		t.Fatal(err)
	}
	if m, f := listed(); m || !f {
		t.Fatalf("after featuring: mine=%v fleet=%v", m, f)
	}

	if n, err := s.TickWaitReportsBytes(ctx); err != nil || n <= 0 {
		t.Fatalf("table size %d, %v", n, err)
	}

	if err := s.DeleteTickWaitReport(ctx, mine.ID, "wrong"); !errors.Is(err, ErrTickWaitTokenMismatch) {
		t.Fatalf("wrong token: %v", err)
	}
	if err := s.DeleteTickWaitReport(ctx, mine.ID, "hash-"+mine.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTickWaitReport(ctx, mine.ID, "hash-"+mine.ID); !errors.Is(err, ErrTickWaitReportNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := s.GetTickWaitReport(ctx, mine.ID); !errors.Is(err, ErrTickWaitReportNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := s.DeleteTickWaitReport(ctx, fleet.ID, "hash-"+fleet.ID); err != nil {
		t.Fatal(err)
	}
}
