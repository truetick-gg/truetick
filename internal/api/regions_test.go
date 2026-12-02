package api

import (
	"context"
	"testing"
	"time"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// regionRouter extends fakeRouter with a controlled CapacityForNode that
// returns per-node snapshots for testing per-region capacity isolation.
type regionRouter struct {
	fakeRouter
	// snapshots maps nodeID → CapacitySnapshot. If missing, returns (zero, false).
	snapshots map[string]lifecycle.CapacitySnapshot
}

func (r *regionRouter) CapacityForNode(nodeID string) (lifecycle.CapacitySnapshot, bool) {
	snap, ok := r.snapshots[nodeID]
	return snap, ok
}

// newRegionSvc builds a service with the given nodes and per-node snapshots.
func newRegionSvc(nodes []store.Node, snaps map[string]lifecycle.CapacitySnapshot) *Service {
	rr := &regionRouter{snapshots: snaps}
	svc := NewService(
		&fakeCache{m: map[string]store.Server{}},
		&fakeCtl{},
		&fakeBilling{},
		&fakeProv{},
		&fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}},
		nil,
		&fakeBackupStore{},
		nil, nil, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "",
		nil, 0,
		rr,
	)
	svc.SetNodeRegistry(nodes)
	return svc
}

// TestListRegionsSingleNA: one active "na" node → one region entry, available=true,
// capacity from router.CapacityForNode("na-1").
func TestListRegionsSingleNA(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", Label: "North America (Canada)", State: "active"},
	}
	snap := lifecycle.CapacitySnapshot{CoresUsable: 8, CoresUsed: 2, RAMUsableMB: 16384, RAMUsedMB: 4096, ActiveServers: 2, CpusPerServer: 1}
	svc := newRegionSvc(nodes, map[string]lifecycle.CapacitySnapshot{"na-1": snap})

	resp, err := svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
	if err != nil {
		t.Fatalf("ListRegions: %v", err)
	}
	if len(resp.Regions) != 1 {
		t.Fatalf("want 1 region, got %d", len(resp.Regions))
	}
	r := resp.Regions[0]
	if r.Region != "na" {
		t.Errorf("region = %q, want na", r.Region)
	}
	if r.Label != "North America (Canada)" {
		t.Errorf("label = %q, want 'North America (Canada)'", r.Label)
	}
	if !r.Available {
		t.Error("want available=true for active node")
	}
	if r.Capacity == nil {
		t.Fatal("capacity must not be nil")
	}
	if r.Capacity.CoresUsable != 8 || r.Capacity.CoresUsed != 2 {
		t.Errorf("capacity mismatch: cores_usable=%v cores_used=%v", r.Capacity.CoresUsable, r.Capacity.CoresUsed)
	}
	if r.Capacity.RamUsableMb != 16384 || r.Capacity.RamUsedMb != 4096 {
		t.Errorf("capacity RAM mismatch: usable=%v used=%v", r.Capacity.RamUsableMb, r.Capacity.RamUsedMb)
	}
}

// TestListRegionsTwoRegions: two nodes, eu capacity comes from router.CapacityForNode("eu-1"),
// proving each region gets its own snapshot (not the global controller snapshot).
func TestListRegionsTwoRegions(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", Label: "North America (Canada)", State: "active"},
		{ID: "eu-1", Region: "eu", Label: "Europe (France)", State: "active"},
	}
	naSnap := lifecycle.CapacitySnapshot{CoresUsable: 8, CoresUsed: 1, RAMUsableMB: 16384, ActiveServers: 1}
	euSnap := lifecycle.CapacitySnapshot{CoresUsable: 4, CoresUsed: 3, RAMUsableMB: 8192, ActiveServers: 3}
	svc := newRegionSvc(nodes, map[string]lifecycle.CapacitySnapshot{
		"na-1": naSnap,
		"eu-1": euSnap,
	})

	resp, err := svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
	if err != nil {
		t.Fatalf("ListRegions: %v", err)
	}
	if len(resp.Regions) != 2 {
		t.Fatalf("want 2 regions, got %d: %+v", len(resp.Regions), resp.Regions)
	}
	// Sorted by region code: eu < na.
	eu := resp.Regions[0]
	na := resp.Regions[1]
	if eu.Region != "eu" || na.Region != "na" {
		t.Fatalf("wrong order: [0]=%q [1]=%q", eu.Region, na.Region)
	}
	if !eu.Available || !na.Available {
		t.Errorf("both should be available: eu=%v na=%v", eu.Available, na.Available)
	}
	// Prove per-region: EU gets its own distinct snapshot, not NA's.
	if eu.Capacity.CoresUsable != 4 {
		t.Errorf("eu capacity cores_usable = %v, want 4 (from eu-1 snapshot)", eu.Capacity.CoresUsable)
	}
	if na.Capacity.CoresUsable != 8 {
		t.Errorf("na capacity cores_usable = %v, want 8 (from na-1 snapshot)", na.Capacity.CoresUsable)
	}
	// eu has more used servers
	if eu.Capacity.ActiveServers != 3 {
		t.Errorf("eu active_servers = %v, want 3", eu.Capacity.ActiveServers)
	}
}

// TestListRegionsDownNode: a node whose CapacityForNode errors → available=false,
// capacity should be a non-nil zero-value response.
func TestListRegionsDownNode(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", Label: "North America (Canada)", State: "active"},
	}
	// na-1 not in snaps map → CapacityForNode returns (zero, false).
	svc := newRegionSvc(nodes, map[string]lifecycle.CapacitySnapshot{})

	resp, err := svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
	if err != nil {
		t.Fatalf("ListRegions: %v", err)
	}
	if len(resp.Regions) != 1 {
		t.Fatalf("want 1 region, got %d", len(resp.Regions))
	}
	r := resp.Regions[0]
	if r.Available {
		t.Error("want available=false for down node (CapacityForNode returned false)")
	}
	if r.Capacity == nil {
		t.Error("capacity must not be nil (zero-value response expected)")
	}
	// All capacity values should be zero.
	if r.Capacity.CoresUsable != 0 || r.Capacity.CoresUsed != 0 {
		t.Errorf("down node capacity should be zero, got %+v", r.Capacity)
	}
}

// TestListRegionsEmptyRegistryDevFallback: when nodeRegistry is nil/empty (dev path),
// ListRegions returns a single default region so the panel still works.
func TestListRegionsEmptyRegistryDevFallback(t *testing.T) {
	// Build service with no nodes — nodeRegistry will be empty.
	rr := &regionRouter{snapshots: map[string]lifecycle.CapacitySnapshot{}}
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 2, CoresUsed: 1}}
	svc := NewService(
		&fakeCache{m: map[string]store.Server{}},
		ctl,
		&fakeBilling{},
		&fakeProv{},
		&fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}},
		nil,
		&fakeBackupStore{},
		nil, nil, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "",
		nil, 0,
		rr,
	)
	// SetNodeRegistry with empty slice — nodeRegistry is set but empty.
	svc.SetNodeRegistry([]store.Node{})

	resp, err := svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
	if err != nil {
		t.Fatalf("ListRegions (dev): %v", err)
	}
	if len(resp.Regions) != 1 {
		t.Fatalf("dev fallback: want 1 region, got %d", len(resp.Regions))
	}
	r := resp.Regions[0]
	if r.Region != "na" {
		t.Errorf("dev fallback region = %q, want na", r.Region)
	}
	if !r.Available {
		t.Error("dev fallback: want available=true")
	}
	// Capacity comes from local ctl.CapacitySnapshot() in the dev path.
	if r.Capacity == nil || r.Capacity.CoresUsable != 2 {
		t.Errorf("dev fallback: capacity = %+v, want cores_usable=2", r.Capacity)
	}
	// No store.Node row exists in this path — free_available must be the honest
	// zero value (false), never guessed true.
	if r.FreeAvailable {
		t.Error("dev fallback: want free_available=false (no node row to read)")
	}
}

// TestToPBRegionFromNodeByID: toPB on a server with NodeID "na-1" → Region "na",
// NodeLabel from the node's Label field.
func TestToPBRegionFromNodeByID(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", Label: "North America (Canada)", State: "active"},
	}
	svc := newRegionSvc(nodes, map[string]lifecycle.CapacitySnapshot{})

	srv := store.Server{ID: "s1", NodeID: "na-1", AccountID: "a", State: "hibernated"}
	out := svc.toPB(context.Background(), srv)
	if out.Region != "na" {
		t.Errorf("region = %q, want na", out.Region)
	}
	if out.NodeLabel != "North America (Canada)" {
		t.Errorf("node_label = %q, want 'North America (Canada)'", out.NodeLabel)
	}
}

// TestListRegionsFreeAvailable: free_available mirrors node.FreePoolCores > 0,
// independent of Available (which tracks reachability, not the free-pool
// budget) — a node can be up but have no free pool configured, or vice versa
// is impossible but the fields must not be conflated in the mapping code.
func TestListRegionsFreeAvailable(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", State: "active", FreePoolCores: 2},
		{ID: "eu-1", Region: "eu", State: "active", FreePoolCores: 0},
	}
	snaps := map[string]lifecycle.CapacitySnapshot{
		"na-1": {CoresUsable: 8},
		"eu-1": {CoresUsable: 8},
	}
	svc := newRegionSvc(nodes, snaps)

	resp, err := svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
	if err != nil {
		t.Fatalf("ListRegions: %v", err)
	}
	if len(resp.Regions) != 2 {
		t.Fatalf("want 2 regions, got %d", len(resp.Regions))
	}
	// Sorted by region code: eu < na.
	eu, na := resp.Regions[0], resp.Regions[1]
	if eu.Region != "eu" || na.Region != "na" {
		t.Fatalf("wrong order: [0]=%q [1]=%q", eu.Region, na.Region)
	}
	if eu.FreeAvailable {
		t.Error("eu FreeAvailable = true, want false (FreePoolCores == 0)")
	}
	if !na.FreeAvailable {
		t.Error("na FreeAvailable = false, want true (FreePoolCores == 2)")
	}
	// Both nodes are reachable/active regardless of free-pool state.
	if !eu.Available || !na.Available {
		t.Errorf("both should be available: eu=%v na=%v", eu.Available, na.Available)
	}
}

// TestListRegionsLocalDiskPopulated: the LOCAL node's region (identified via
// SetLocalNodeID, mirroring cfg.NodeID in main.go) gets real disk numbers from
// the SAME probe GetCapacity uses (s.freeDiskFn/s.totalDiskFn over s.dataRoot).
// A REMOTE region's capacity comes from lifecycle.CapacitySnapshot over the
// router, which carries no disk fields at all — its disk must stay 0 (honest
// "—" in the panel), never fabricated.
func TestListRegionsLocalDiskPopulated(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", State: "active"},
		{ID: "eu-1", Region: "eu", State: "active"},
	}
	snaps := map[string]lifecycle.CapacitySnapshot{
		"na-1": {CoresUsable: 8},
		"eu-1": {CoresUsable: 4},
	}
	svc := newRegionSvc(nodes, snaps)
	svc.SetLocalNodeID("na-1")
	svc.freeDiskFn = func(string) (int64, error) { return 1000, nil }
	svc.totalDiskFn = func(string) (int64, error) { return 5000, nil }

	resp, err := svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
	if err != nil {
		t.Fatalf("ListRegions: %v", err)
	}
	var na, eu *pb.RegionInfo
	for _, r := range resp.Regions {
		switch r.Region {
		case "na":
			na = r
		case "eu":
			eu = r
		}
	}
	if na == nil || eu == nil {
		t.Fatalf("expected both na and eu regions, got %+v", resp.Regions)
	}
	if na.Capacity.DiskTotalMb != 5000 || na.Capacity.DiskFreeMb != 1000 {
		t.Errorf("local (na) disk = free=%d total=%d, want free=1000 total=5000", na.Capacity.DiskFreeMb, na.Capacity.DiskTotalMb)
	}
	if eu.Capacity.DiskTotalMb != 0 || eu.Capacity.DiskFreeMb != 0 {
		t.Errorf("remote (eu) disk = free=%d total=%d, want 0/0 (router carries no disk fields for any node)", eu.Capacity.DiskFreeMb, eu.Capacity.DiskTotalMb)
	}
}

// TestListRegionsEmptyRegistryDevFallbackDisk: in the dev/legacy single-node
// fallback, the one synthetic "na" region IS the local node by construction
// (there is no registry to disambiguate) — it must get real disk numbers too.
func TestListRegionsEmptyRegistryDevFallbackDisk(t *testing.T) {
	rr := &regionRouter{snapshots: map[string]lifecycle.CapacitySnapshot{}}
	ctl := &fakeCtl{snap: lifecycle.CapacitySnapshot{CoresUsable: 2, CoresUsed: 1}}
	svc := NewService(
		&fakeCache{m: map[string]store.Server{}},
		ctl,
		&fakeBilling{},
		&fakeProv{},
		&fakeMetrics{},
		&fakeAuth{users: map[string]store.User{}},
		nil,
		&fakeBackupStore{},
		nil, nil, &fakeMembers{},
		0, 0, 0, "", nil, nil, false, "",
		nil, 0,
		rr,
	)
	svc.SetNodeRegistry([]store.Node{})
	svc.freeDiskFn = func(string) (int64, error) { return 2000, nil }
	svc.totalDiskFn = func(string) (int64, error) { return 9000, nil }

	resp, err := svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
	if err != nil {
		t.Fatalf("ListRegions (dev): %v", err)
	}
	if len(resp.Regions) != 1 {
		t.Fatalf("dev fallback: want 1 region, got %d", len(resp.Regions))
	}
	r := resp.Regions[0]
	if r.Capacity.DiskFreeMb != 2000 || r.Capacity.DiskTotalMb != 9000 {
		t.Errorf("dev fallback disk = free=%d total=%d, want free=2000 total=9000", r.Capacity.DiskFreeMb, r.Capacity.DiskTotalMb)
	}
}

func TestRegionDefaultLabel(t *testing.T) {
	cases := map[string]string{"na": "NA", "eu": "EU", "apac": "apac"}
	for in, want := range cases {
		if got := regionDefaultLabel(in); got != want {
			t.Errorf("regionDefaultLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestToPBNodeLabelFallbackOnEmpty(t *testing.T) {
	// Node has an EMPTY stored Label → toPB must fall back to regionDefaultLabel(region).
	nodes := []store.Node{{ID: "eu-1", Region: "eu", Label: "", State: "active"}}
	svc := newRegionSvc(nodes, map[string]lifecycle.CapacitySnapshot{})
	out := svc.toPB(context.Background(), store.Server{ID: "s1", NodeID: "eu-1", AccountID: "a", State: "hibernated"})
	if out.Region != "eu" {
		t.Errorf("region = %q, want eu", out.Region)
	}
	if out.NodeLabel != "EU" {
		t.Errorf("node_label = %q, want EU (regionDefaultLabel fallback)", out.NodeLabel)
	}
}

// TestListRegionsAggregatesTwoNodes: a two-node "na" region sums capacity
// snapshots field-by-field (region view; per-node telemetry stays available
// via each node's own GetCapacity) — proving ListRegions no longer reports
// nodes[0] alone. available=true because at least one node is reachable
// (CapacityForNode ok) and active; freeAvailable=true because at least one
// node has FreePoolCores>0 (na-1 pool 0 + na-2 pool 1.0 -> true); label comes
// from the first (ID-sorted) node.
func TestListRegionsAggregatesTwoNodes(t *testing.T) {
	nodes := []store.Node{
		{ID: "na-1", Region: "na", Label: "NA-1", State: "active", FreePoolCores: 0},
		{ID: "na-2", Region: "na", Label: "NA-2", State: "active", FreePoolCores: 1.0},
	}
	naSnap1 := lifecycle.CapacitySnapshot{CoresUsable: 8, CoresUsed: 2, RAMUsableMB: 16384, RAMUsedMB: 4096, ActiveServers: 2, CpusPerServer: 1}
	naSnap2 := lifecycle.CapacitySnapshot{CoresUsable: 4, CoresUsed: 1, RAMUsableMB: 8192, RAMUsedMB: 2048, ActiveServers: 1, CpusPerServer: 1}
	svc := newRegionSvc(nodes, map[string]lifecycle.CapacitySnapshot{
		"na-1": naSnap1,
		"na-2": naSnap2,
	})

	resp, err := svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
	if err != nil {
		t.Fatalf("ListRegions: %v", err)
	}
	if len(resp.Regions) != 1 {
		t.Fatalf("want 1 region, got %d: %+v", len(resp.Regions), resp.Regions)
	}
	r := resp.Regions[0]
	if !r.Available {
		t.Error("want available=true (both nodes reachable and active)")
	}
	if r.Capacity.CoresUsable != 12 || r.Capacity.CoresUsed != 3 {
		t.Errorf("summed cores: usable=%v used=%v, want 12/3", r.Capacity.CoresUsable, r.Capacity.CoresUsed)
	}
	if r.Capacity.RamUsableMb != 24576 || r.Capacity.RamUsedMb != 6144 {
		t.Errorf("summed ram: usable=%v used=%v, want 24576/6144", r.Capacity.RamUsableMb, r.Capacity.RamUsedMb)
	}
	if r.Capacity.ActiveServers != 3 {
		t.Errorf("summed active_servers = %v, want 3", r.Capacity.ActiveServers)
	}
	if !r.FreeAvailable {
		t.Error("want free_available=true (na-2 has FreePoolCores=1.0)")
	}
	if r.Label != "NA-1" {
		t.Errorf("label = %q, want NA-1 (first ID-sorted node's label)", r.Label)
	}
	// CpusPerServer is a per-server constant, not additive — must equal single-node value.
	if r.Capacity.CpusPerServer != 1 {
		t.Errorf("cpus_per_server = %v, want 1 (per-server constant, not summed)", r.Capacity.CpusPerServer)
	}
}

// TestListRegionsMarksUnreachable: the region picker must neither wait on a
// node that does not answer nor count it. Every node is read in parallel under
// one shared deadline (capacityFanoutTimeout); a node with no answer by then is
// unreachable. A region none of whose nodes answered is marked available=false
// with zero capacity; a region with a silent node beside an answering one
// stays available and reports only what was measured.
//
// The nodes used to be read one after another with no deadline, so a single
// silent node held the whole create page.
func TestListRegionsMarksUnreachable(t *testing.T) {
	withCapacityFanoutTimeout(t, 250*time.Millisecond)
	nodes := []store.Node{
		{ID: "eu-1", Region: "eu", State: "active"}, // never answers
		{ID: "na-1", Region: "na", State: "active"}, // never answers
		{ID: "na-2", Region: "na", State: "active"}, // answers
	}
	rr := newSlowCapacityRouter(t, map[string]lifecycle.CapacitySnapshot{
		"na-2": {CoresUsable: 6.5, CoresUsed: 1, RAMUsableMB: 59488, RAMUsedMB: 4096, ActiveServers: 1, CpusPerServer: 1},
	}, "eu-1", "na-1")
	svc := regionSvcWithRouter(rr, nodes)

	type result struct {
		resp *pb.ListRegionsResponse
		err  error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		resp, err := svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
		done <- result{resp, err}
	}()
	var got result
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ListRegions is still waiting on nodes that never answer after 5s — there is no shared deadline")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("ListRegions took %v under a 250ms capacity deadline", took)
	}
	if got.err != nil {
		t.Fatalf("ListRegions: %v", got.err)
	}
	if len(got.resp.Regions) != 2 {
		t.Fatalf("want 2 regions, got %+v", got.resp.Regions)
	}
	eu, na := got.resp.Regions[0], got.resp.Regions[1]
	if eu.Region != "eu" || na.Region != "na" {
		t.Fatalf("wrong order: [0]=%q [1]=%q", eu.Region, na.Region)
	}
	if eu.Available {
		t.Error("eu: no node answered, want available=false")
	}
	if eu.Capacity == nil || eu.Capacity.CoresUsable != 0 || eu.Capacity.RamUsableMb != 0 {
		t.Errorf("eu capacity = %+v, want the zero value — nothing was measured", eu.Capacity)
	}
	if !na.Available {
		t.Error("na: na-2 answered and is active, want available=true")
	}
	if na.Capacity.CoresUsable != 6.5 || na.Capacity.CoresUsed != 1 || na.Capacity.RamUsableMb != 59488 || na.Capacity.ActiveServers != 1 {
		t.Errorf("na capacity = %+v, want na-2's reading alone", na.Capacity)
	}
	if na.Capacity.CpusPerServer != 1 {
		t.Errorf("na cpus_per_server = %v, want 1 from na-2", na.Capacity.CpusPerServer)
	}
}

// TestToPBRegionFallbackConvention: when NodeID is not in nodeByID (e.g. dev node),
// toPB falls back to extracting region from the NodeID convention ("na-1" → "na").
func TestToPBRegionFallbackConvention(t *testing.T) {
	svc := newRegionSvc([]store.Node{}, map[string]lifecycle.CapacitySnapshot{})

	srv := store.Server{ID: "s1", NodeID: "eu-2", AccountID: "a", State: "hibernated"}
	out := svc.toPB(context.Background(), srv)
	if out.Region != "eu" {
		t.Errorf("fallback region = %q, want eu", out.Region)
	}
	if out.NodeLabel != "" {
		t.Errorf("fallback node_label = %q, want empty", out.NodeLabel)
	}
}
