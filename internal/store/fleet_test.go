package store

import (
	"context"
	"testing"
	"time"
)

func TestNodeFleetColumnsRoundTrip(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	n := Node{
		ID: "eu-burst-1", Region: "eu", Kind: "remote", State: "provisioning",
		Provider: "do", InstanceID: "drop-123", Role: "burst",
		CostPerHourMicros: 230000, ProvisionedAt: now,
	}
	if err := s.UpsertNode(ctx, n); err != nil {
		t.Fatalf("UpsertNode: %v", err)
	}
	got, err := s.GetNode(ctx, "eu-burst-1")
	if err != nil {
		t.Fatalf("GetNode: %v", err)
	}
	if got.Provider != "do" || got.InstanceID != "drop-123" || got.Role != "burst" || got.CostPerHourMicros != 230000 {
		t.Fatalf("fleet columns not round-tripped: %+v", got)
	}
	if !got.ProvisionedAt.Equal(now) {
		t.Fatalf("provisioned_at = %v, want %v", got.ProvisionedAt, now)
	}
}

func TestFleetEventInsertEndList(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	id, err := s.InsertFleetEvent(ctx, FleetEvent{
		NodeID: "eu-burst-1", Provider: "do", Region: "eu", Role: "burst",
		Action: "provisioned", CostPerHourMicros: 230000, StartedAt: time.Now().UTC(), Note: "test",
	})
	if err != nil {
		t.Fatalf("InsertFleetEvent: %v", err)
	}
	if err := s.EndFleetEvent(ctx, id, time.Now().UTC(), 460000); err != nil {
		t.Fatalf("EndFleetEvent: %v", err)
	}
	evs, err := s.ListFleetEvents(ctx, 10)
	if err != nil {
		t.Fatalf("ListFleetEvents: %v", err)
	}
	if len(evs) == 0 || evs[0].ID != id || evs[0].CostMicros != 460000 {
		t.Fatalf("expected event id=%d cost=460000, got %+v", id, evs)
	}
	if evs[0].EndedAt.IsZero() {
		t.Fatal("EndedAt should be set after EndFleetEvent")
	}
}
