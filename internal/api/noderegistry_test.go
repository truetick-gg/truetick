package api

import (
	"testing"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// Multi-node spec §2.1: SetNodeRegistry keeps EVERY active node of a region,
// sorted by node ID (today's code keeps only the first — the second box of
// a region is silently ignored). Inactive nodes excluded; nodeByID keeps all.
func TestSetNodeRegistryKeepsAllActiveNodesSorted(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-2", Region: "na", State: "active"},
		{ID: "na-1", Region: "na", State: "active"},
		{ID: "na-3", Region: "na", State: "dead"},
		{ID: "eu-1", Region: "eu", State: "active"},
	}
	svc := newRegionSvc(nodes, map[string]lifecycle.CapacitySnapshot{})

	na := svc.nodesForRegion("na")
	if len(na) != 2 || na[0].ID != "na-1" || na[1].ID != "na-2" {
		t.Fatalf("nodesForRegion(na) = %+v, want [na-1, na-2]", na)
	}

	eu := svc.nodesForRegion("eu")
	if len(eu) != 1 || eu[0].ID != "eu-1" {
		t.Fatalf("nodesForRegion(eu) = %+v, want [eu-1]", eu)
	}

	xx := svc.nodesForRegion("xx")
	if len(xx) != 0 {
		t.Fatalf("nodesForRegion(xx) = %+v, want empty", xx)
	}

	svc.nodeMu.RLock()
	byID := svc.nodeByID
	svc.nodeMu.RUnlock()
	for _, id := range []string{"na-1", "na-2", "na-3", "eu-1"} {
		if _, ok := byID[id]; !ok {
			t.Errorf("nodeByID missing %q, want all four nodes present (incl. dead na-3)", id)
		}
	}
}
