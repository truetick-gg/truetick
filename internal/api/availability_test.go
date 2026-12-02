package api

import (
	"context"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// newAvailabilitySvc builds a service wired with the given nodes and a
// fakeBilling primed with per-node live free-server counts (nodeID -> count)
// — GetFreeAvailability sums PER-NODE remainders via freeRegionStats (spec
// §2.4), so the fixture is keyed by node id, not region.
func newAvailabilitySvc(nodes []store.Node, freeByNode map[string]int64) (*Service, *fakeBilling) {
	fb := &fakeBilling{freeByNode: freeByNode}
	svc := NewService(
		&fakeCache{m: map[string]store.Server{}},
		&fakeCtl{}, fb, &fakeProv{}, &fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}},
		nil, &fakeBackupStore{}, nil, nil, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "", nil, 0,
		&fakeRouter{},
	)
	svc.SetNodeRegistry(nodes)
	return svc, fb
}

// TestGetFreeAvailabilityComputesSlots: an EU node with FreePoolCores=1.0 (2
// half-core free slots) and one live free server already in EU -> {total:2,
// open:1}. An NA node with FreePoolCores=0 (operator hasn't opted the node
// into the free tier) -> the honest {total:0, open:0}, never a guessed number.
func TestGetFreeAvailabilityComputesSlots(t *testing.T) {
	nodes := []store.Node{
		{ID: "eu-1", Region: "eu", State: "active", FreePoolCores: 1.0},
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 0},
	}
	svc, _ := newAvailabilitySvc(nodes, map[string]int64{"eu-1": 1})

	resp, err := svc.GetFreeAvailability(context.Background(), &pb.GetFreeAvailabilityRequest{})
	if err != nil {
		t.Fatalf("GetFreeAvailability: %v", err)
	}
	if len(resp.Regions) != 2 {
		t.Fatalf("want 2 regions, got %d: %+v", len(resp.Regions), resp.Regions)
	}
	byRegion := map[string]*pb.RegionFreeSlots{}
	for _, r := range resp.Regions {
		byRegion[r.Region] = r
	}
	eu, ok := byRegion["eu"]
	if !ok {
		t.Fatalf("missing eu region in %+v", resp.Regions)
	}
	if eu.FreeSlotsTotal != 2 {
		t.Errorf("eu free_slots_total = %d, want 2", eu.FreeSlotsTotal)
	}
	if eu.FreeSlotsOpen != 1 {
		t.Errorf("eu free_slots_open = %d, want 1", eu.FreeSlotsOpen)
	}
	na, ok := byRegion["na"]
	if !ok {
		t.Fatalf("missing na region in %+v", resp.Regions)
	}
	if na.FreeSlotsTotal != 0 {
		t.Errorf("na free_slots_total = %d, want 0", na.FreeSlotsTotal)
	}
	if na.FreeSlotsOpen != 0 {
		t.Errorf("na free_slots_open = %d, want 0", na.FreeSlotsOpen)
	}
}

// TestGetFreeAvailabilityOpenNeverNegative: if the live count somehow exceeds
// the computed total (e.g. an operator lowered free_pool_cores after slots
// were already taken), open must clamp to 0, never go negative.
func TestGetFreeAvailabilityOpenNeverNegative(t *testing.T) {
	nodes := []store.Node{
		{ID: "eu-1", Region: "eu", State: "active", FreePoolCores: 0.5},
	}
	svc, _ := newAvailabilitySvc(nodes, map[string]int64{"eu-1": 5})

	resp, err := svc.GetFreeAvailability(context.Background(), &pb.GetFreeAvailabilityRequest{})
	if err != nil {
		t.Fatalf("GetFreeAvailability: %v", err)
	}
	if len(resp.Regions) != 1 {
		t.Fatalf("want 1 region, got %d", len(resp.Regions))
	}
	r := resp.Regions[0]
	if r.FreeSlotsTotal != 1 {
		t.Errorf("free_slots_total = %d, want 1", r.FreeSlotsTotal)
	}
	if r.FreeSlotsOpen != 0 {
		t.Errorf("free_slots_open = %d, want 0 (clamped)", r.FreeSlotsOpen)
	}
}

// GetFreeAvailability with FreePoolCores=1.0, factor=3: total=6 (existence),
// wake_slots=2 (concurrency), open = 6 - used.
func TestGetFreeAvailabilityReportsExistenceAndWakeSlots(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 1.0, FreeExistenceFactor: 3},
	}
	svc, _ := newAvailabilitySvc(nodes, map[string]int64{"na-1": 4})

	resp, err := svc.GetFreeAvailability(context.Background(), &pb.GetFreeAvailabilityRequest{})
	if err != nil {
		t.Fatalf("GetFreeAvailability: %v", err)
	}
	if len(resp.Regions) != 1 {
		t.Fatalf("want 1 region, got %d", len(resp.Regions))
	}
	r := resp.Regions[0]
	if r.FreeSlotsTotal != 6 {
		t.Errorf("free_slots_total = %d, want 6", r.FreeSlotsTotal)
	}
	if r.WakeSlots != 2 {
		t.Errorf("wake_slots = %d, want 2", r.WakeSlots)
	}
	if r.FreeSlotsOpen != 2 {
		t.Errorf("free_slots_open = %d, want 2 (6-4)", r.FreeSlotsOpen)
	}
}

// TestGetFreeAvailabilityEmptyRegistry: no nodes configured (dev/legacy path,
// like ListRegions' fallback) -> an empty region list, never a fabricated
// region (honesty invariant: no node row to read from means no number to show).
func TestGetFreeAvailabilityEmptyRegistry(t *testing.T) {
	svc, _ := newAvailabilitySvc([]store.Node{}, map[string]int64{})

	resp, err := svc.GetFreeAvailability(context.Background(), &pb.GetFreeAvailabilityRequest{})
	if err != nil {
		t.Fatalf("GetFreeAvailability: %v", err)
	}
	if len(resp.Regions) != 0 {
		t.Fatalf("want 0 regions for empty registry, got %d: %+v", len(resp.Regions), resp.Regions)
	}
}

// TestGetFreeAvailabilitySumsPerNodeRemainders: Spec §2.4: region numbers are
// sums of PER-NODE remainders, not Σcap − Σused. na-1: cap 2, used 3
// (operator lowered the factor after servers existed — over-cap) -> remainder
// 0, never negative. na-2: cap 6, used 0 -> 6. Region: total 8, open 6 (naive
// Σcap−Σused would say 5), wake_slots 2+2=4.
func TestGetFreeAvailabilitySumsPerNodeRemainders(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 1.0, FreeExistenceFactor: 1}, // cap 2, wake 2
		{ID: "na-2", Region: "na", State: "active", FreePoolCores: 1.0, FreeExistenceFactor: 3}, // cap 6, wake 2
	}
	svc, _ := newAvailabilitySvc(nodes, map[string]int64{"na-1": 3, "na-2": 0})

	resp, err := svc.GetFreeAvailability(context.Background(), &pb.GetFreeAvailabilityRequest{})
	if err != nil {
		t.Fatalf("GetFreeAvailability: %v", err)
	}
	if len(resp.Regions) != 1 {
		t.Fatalf("want 1 region, got %d: %+v", len(resp.Regions), resp.Regions)
	}
	r := resp.Regions[0]
	if r.FreeSlotsTotal != 8 {
		t.Errorf("free_slots_total = %d, want 8 (2+6)", r.FreeSlotsTotal)
	}
	if r.FreeSlotsOpen != 6 {
		t.Errorf("free_slots_open = %d, want 6 (per-node remainders: max(0,2-3)=0 + max(0,6-0)=6, NOT Σcap-Σused=5)", r.FreeSlotsOpen)
	}
	if r.WakeSlots != 4 {
		t.Errorf("wake_slots = %d, want 4 (2+2)", r.WakeSlots)
	}
}
