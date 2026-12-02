package main

import (
	"testing"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// toRebalanceServer's translation is the single most fragile wire in this
// task: rebalance.isAwake treats an unrecognized/empty State as AWAKE (see
// demand.go's package doc), so a translation bug that drops State silently
// makes the whole fleet look "hot" and the demand model collapses (review
// finding #2, task-12 brief). This test pins State surviving verbatim.
func TestToRebalanceServerPreservesState(t *testing.T) {
	srv := store.Server{ID: "s1", State: "hibernated"}
	got := toRebalanceServer(srv, nil)
	if got.State != "hibernated" {
		t.Fatalf("State = %q, want %q (isAwake treats unrecognized/empty state as AWAKE — see demand.go)", got.State, "hibernated")
	}
}

func TestToRebalanceServerPreservesAllFields(t *testing.T) {
	lastActive := time.Date(2026, 7, 27, 0, 0, 0, 0, time.UTC)
	created := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	moved := time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC)
	ownerLogin := time.Date(2026, 7, 28, 0, 0, 0, 0, time.UTC)
	diskMB := int64(4096)

	srv := store.Server{
		ID:           "s1",
		NodeID:       "na-1",
		RamMB:        2048,
		State:        "hibernated",
		LastActiveAt: &lastActive,
		CreatedAt:    created,
		DiskUsageMB:  &diskMB,
		NodeMovedAt:  &moved,
		Plan:         "metered",
	}

	got := toRebalanceServer(srv, &ownerLogin)

	if got.ID != "s1" || got.NodeID != "na-1" || got.RamMB != 2048 || got.Plan != "metered" {
		t.Fatalf("basic fields lost in translation: %+v", got)
	}
	if got.LastActiveAt == nil || !got.LastActiveAt.Equal(lastActive) {
		t.Fatalf("LastActiveAt = %v, want %v", got.LastActiveAt, lastActive)
	}
	if !got.CreatedAt.Equal(created) {
		t.Fatalf("CreatedAt = %v, want %v", got.CreatedAt, created)
	}
	if got.DiskUsageMB == nil || *got.DiskUsageMB != 4096 {
		t.Fatalf("DiskUsageMB = %v, want 4096", got.DiskUsageMB)
	}
	if got.NodeMovedAt == nil || !got.NodeMovedAt.Equal(moved) {
		t.Fatalf("NodeMovedAt = %v, want %v", got.NodeMovedAt, moved)
	}
	if got.OwnerLastLoginAt == nil || !got.OwnerLastLoginAt.Equal(ownerLogin) {
		t.Fatalf("OwnerLastLoginAt = %v, want %v", got.OwnerLastLoginAt, ownerLogin)
	}
}

// A nil owner-login (never logged in, or lookup unavailable) must stay nil,
// not get zero-valued into a fake "just logged in" timestamp.
func TestToRebalanceServerNilOwnerLogin(t *testing.T) {
	got := toRebalanceServer(store.Server{ID: "s1", State: "hibernated"}, nil)
	if got.OwnerLastLoginAt != nil {
		t.Fatalf("OwnerLastLoginAt = %v, want nil", got.OwnerLastLoginAt)
	}
}

// UsableCPUs must be the PAID ceiling (Cores-HeadroomCores-FreePoolCores),
// not the raw CoresUsable (Cores-HeadroomCores) — the free pool is a
// separate, disjoint budget this loop must not treat as available to a
// paid-plan candidate landing there (plan.go's Node doc).
func TestToRebalanceNodeUsesPaidCPUCeiling(t *testing.T) {
	n := store.Node{ID: "na-1", Region: "na", State: "active"}
	snap := lifecycle.CapacitySnapshot{
		CoresUsable:   8,
		FreePoolCores: 2,
		RAMUsableMB:   16384,
	}
	got := toRebalanceNode(n, snap, 5000, 3, 1.5)
	if got.UsableCPUs != 6 {
		t.Fatalf("UsableCPUs = %v, want 6 (8 CoresUsable - 2 FreePoolCores)", got.UsableCPUs)
	}
	if got.UsableRAMMB != 16384 {
		t.Fatalf("UsableRAMMB = %v, want 16384 (the shared RAM ceiling, snap.RAMUsableMB)", got.UsableRAMMB)
	}
	if got.DemandRAMMB != 5000 || got.DemandCPUs != 3 {
		t.Fatalf("demand passed through unchanged: got ram=%d cpus=%v", got.DemandRAMMB, got.DemandCPUs)
	}
	if got.ID != "na-1" || got.Region != "na" || got.State != "active" {
		t.Fatalf("identity fields lost in translation: %+v", got)
	}
}

// The free pool is the OTHER admission ceiling (controller.go:651 checks a
// free-plan wake against Cap.FreePoolCores alone), so it has to reach the
// model from the same snapshot field, alongside its own demand — otherwise
// the loop judges a free-plan candidate on arithmetic that describes no gate
// this fleet has.
func TestToRebalanceNodeCarriesTheFreePoolCeiling(t *testing.T) {
	n := store.Node{ID: "na-1", Region: "na", State: "active"}
	snap := lifecycle.CapacitySnapshot{CoresUsable: 8, FreePoolCores: 2, RAMUsableMB: 16384}

	got := toRebalanceNode(n, snap, 5000, 3, 1.5)
	if got.UsableFreeCPUs != 2 {
		t.Fatalf("UsableFreeCPUs = %v, want 2 (snap.FreePoolCores, the free-plan ceiling admit() uses)", got.UsableFreeCPUs)
	}
	if got.DemandFreeCPUs != 1.5 {
		t.Fatalf("DemandFreeCPUs = %v, want 1.5 passed through unchanged", got.DemandFreeCPUs)
	}
}

// A node on a build older than the 2026-07-24 paid/free wire split reports
// both split components as proto3 zeros while still reporting real combined
// usage. That shape cannot be modelled honestly: the paid ceiling would
// compute as CoresUsable-0, too permissive on the node we understand least,
// and any free-plan server living there reads as demand against a zero pool —
// a permanent phantom breach that would have the loop evacuating real servers
// on the strength of a wire artifact. Such a node is skipped entirely, the
// same answer the loop already gives when a node's capacity is unavailable.
//
// A genuinely idle node reports all three as zero and is NOT stale — it is
// empty and must stay usable as a target. That precondition lives in
// api.StaleCapacityShape, shared with migrateCapacityGate so the two readings
// of the same wire defect cannot drift apart.
func TestRebalanceSnapshotUsableRejectsMissingPaidFreeSplit(t *testing.T) {
	cases := []struct {
		name string
		snap lifecycle.CapacitySnapshot
		want bool
	}{
		{
			name: "pre-2026-07-24 build: real usage, no split",
			snap: lifecycle.CapacitySnapshot{CoresUsable: 8, CoresUsed: 5},
			want: false,
		},
		{
			name: "idle node: all zero is empty, not stale",
			snap: lifecycle.CapacitySnapshot{CoresUsable: 8, CoresUsed: 0, FreePoolCores: 2},
			want: true,
		},
		{
			name: "current build reporting a real split",
			snap: lifecycle.CapacitySnapshot{CoresUsable: 8, CoresUsed: 5, PaidCoresUsed: 3, FreeCoresUsed: 2, FreePoolCores: 2},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rebalanceSnapshotUsable(tc.snap); got != tc.want {
				t.Fatalf("rebalanceSnapshotUsable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRebalanceBlockersDerivesFromServerFields(t *testing.T) {
	cases := []struct {
		name        string
		srv         store.Server
		hasDatabase bool
		want        struct{ db, net, port, installing bool }
	}{
		{
			name: "clean hibernated server",
			srv:  store.Server{State: "hibernated"},
			want: struct{ db, net, port, installing bool }{false, false, false, false},
		},
		{
			name:        "has database",
			srv:         store.Server{State: "hibernated"},
			hasDatabase: true,
			want:        struct{ db, net, port, installing bool }{true, false, false, false},
		},
		{
			name: "network member",
			srv:  store.Server{State: "hibernated", NetworkID: "net-1"},
			want: struct{ db, net, port, installing bool }{false, true, false, false},
		},
		{
			name: "external backend port",
			srv:  store.Server{State: "hibernated", ExternalBackendPort: 33000},
			want: struct{ db, net, port, installing bool }{false, false, true, false},
		},
		{
			// The port half of network membership blocks on its own: NetworkID
			// and NetworkPort are separate columns written by separate
			// statements, and the port is what the proxy actually dials
			// (whole-branch review, CRITICAL 1).
			name: "network port allocated without a network id",
			srv:  store.Server{State: "hibernated", NetworkPort: 34001},
			want: struct{ db, net, port, installing bool }{false, true, false, false},
		},
		{
			// install_failed is the NOT-awake state with genuinely unfinished,
			// partially-written disk state (plan.go's Blockers.Installing doc).
			name: "install_failed",
			srv:  store.Server{State: "install_failed"},
			want: struct{ db, net, port, installing bool }{false, false, false, true},
		},
		{
			// "installing" too, even though THIS loop never gets that far
			// (Eligible's isAwake check refuses it first as reasonRunning): the
			// derivation is shared with MigrateServer and StartServer's
			// reactive rescue, neither of which has that pre-filter.
			name: "installing",
			srv:  store.Server{State: "installing"},
			want: struct{ db, net, port, installing bool }{false, false, false, true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rebalanceBlockers(tc.srv, tc.hasDatabase)
			if got.HasDatabase != tc.want.db || got.InNetwork != tc.want.net ||
				got.HasExternalPort != tc.want.port || got.Installing != tc.want.installing {
				t.Fatalf("got %+v, want db=%v net=%v port=%v installing=%v",
					got, tc.want.db, tc.want.net, tc.want.port, tc.want.installing)
			}
		})
	}
}
