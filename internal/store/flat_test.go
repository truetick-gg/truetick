package store

import (
	"context"
	"testing"
)

func TestProcessFlatChargeIdempotentPerDay(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc, _, _, err := s.CreateUserAccount(ctx, "flat-"+randID()+"@x.com", "hash", 0, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TopUp(ctx, acc, 1_000_000); err != nil {
		t.Fatal(err)
	}
	ev := "flat-day:srv1:2026-06-11"
	charged, bal, err := s.ProcessFlatCharge(ctx, ev, acc, "srv1", 400_000, 400_000)
	if err != nil || !charged || bal != 600_000 {
		t.Fatalf("first: charged=%v bal=%d err=%v", charged, bal, err)
	}
	// same day again: no double charge, balance still reported
	charged, bal, err = s.ProcessFlatCharge(ctx, ev, acc, "srv1", 400_000, 400_000)
	if err != nil || charged || bal != 600_000 {
		t.Fatalf("dup: charged=%v bal=%d err=%v", charged, bal, err)
	}
	// next day: charges again
	charged, bal, err = s.ProcessFlatCharge(ctx, "flat-day:srv1:2026-06-12", acc, "srv1", 400_000, 400_000)
	if err != nil || !charged || bal != 200_000 {
		t.Fatalf("next day: charged=%v bal=%d err=%v", charged, bal, err)
	}
	// ledger carries the flat entries with server_id + eventID note
	entries, err := s.ListLedger(ctx, acc, 10)
	if err != nil {
		t.Fatal(err)
	}
	var flats int
	for _, e := range entries {
		if e.Kind == "flat" {
			flats++
			if e.AmountMicros != -400_000 || e.ServerID != "srv1" || e.Note == "" {
				t.Fatalf("flat ledger entry: %+v", e)
			}
		}
	}
	if flats != 2 {
		t.Fatalf("flat ledger entries = %d, want 2", flats)
	}
}

func TestServerPlanDefaultsAndSetServerPlan(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	srv, err := s.CreateServer(ctx, Server{ID: "p1", Hostname: "p1.host", Container: "mc_p1", Addr: "127.0.0.1:25575"})
	if err != nil {
		t.Fatal(err)
	}
	if srv.Plan != "metered" {
		t.Fatalf("default plan = %q, want metered", srv.Plan)
	}

	srv2, err := s.CreateServer(ctx, Server{ID: "p2", Hostname: "p2.host", Container: "mc_p2", Addr: "127.0.0.1:25576", Plan: "flat"})
	if err != nil {
		t.Fatal(err)
	}
	if srv2.Plan != "flat" {
		t.Fatalf("explicit plan = %q, want flat", srv2.Plan)
	}

	upd, err := s.SetServerPlan(ctx, "p1", "flat")
	if err != nil || upd.Plan != "flat" {
		t.Fatalf("SetServerPlan: %+v %v", upd, err)
	}
	got, err := s.GetServer(ctx, "p1")
	if err != nil || got.Plan != "flat" {
		t.Fatalf("GetServer after SetServerPlan: %+v %v", got, err)
	}
}
