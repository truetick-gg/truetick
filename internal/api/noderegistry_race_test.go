package api

import (
	"context"
	"sync"
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

// TestNodeRegistryConcurrent verifies that concurrent SetNodeRegistry writes and
// ListRegions / nodesForRegion reads do not trigger the Go race detector.
// Before the nodeMu RWMutex fix this test would produce a DATA RACE.
// Run with: go test -race ./internal/api/ -run TestNodeRegistryConcurrent
func TestNodeRegistryConcurrent(t *testing.T) {
	rr := &regionRouter{snapshots: map[string]lifecycle.CapacitySnapshot{
		"na-1": {CoresUsable: 4, CoresUsed: 1},
		"eu-1": {CoresUsable: 4, CoresUsed: 2},
	}}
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

	// Seed an initial registry so readers have something from the start.
	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", Label: "North America (Canada)", State: "active"},
	})

	const iters = 500
	var wg sync.WaitGroup
	wg.Add(3)

	// Writer: calls SetNodeRegistry concurrently (simulates the node-down ticker).
	go func() {
		defer wg.Done()
		alt := [][]store.Node{
			{
				{ID: "na-1", Region: "na", Label: "North America (Canada)", State: "active"},
				{ID: "eu-1", Region: "eu", Label: "Europe (France)", State: "active"},
			},
			{
				{ID: "na-1", Region: "na", Label: "North America (Canada)", State: "active"},
			},
		}
		for i := 0; i < iters; i++ {
			svc.SetNodeRegistry(alt[i%2])
		}
	}()

	// Reader 1: calls ListRegions concurrently.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			_, _ = svc.ListRegions(context.Background(), &pb.ListRegionsRequest{})
		}
	}()

	// Reader 2: calls nodesForRegion concurrently (exercised by CreateServer
	// when registry is non-empty).
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			_ = svc.nodesForRegion("na")
			_ = svc.nodesForRegion("eu")
		}
	}()

	wg.Wait()
}

// TestNodeRegistryToPBConcurrent verifies that concurrent SetNodeRegistry writes
// and toPB reads on nodeByID do not trigger the race detector.
func TestNodeRegistryToPBConcurrent(t *testing.T) {
	rr := &regionRouter{snapshots: map[string]lifecycle.CapacitySnapshot{}}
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

	svc.SetNodeRegistry([]store.Node{
		{ID: "na-1", Region: "na", Label: "North America (Canada)", State: "active"},
	})

	const iters = 500
	var wg sync.WaitGroup
	wg.Add(2)

	// Writer: rotates registry.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			svc.SetNodeRegistry([]store.Node{
				{ID: "na-1", Region: "na", Label: "North America (Canada)", State: "active"},
			})
		}
	}()

	// Reader: calls toPB which reads nodeByID.
	go func() {
		defer wg.Done()
		srv := store.Server{ID: "s1", NodeID: "na-1", AccountID: "a", State: "hibernated"}
		for i := 0; i < iters; i++ {
			_ = svc.toPB(context.Background(), srv)
		}
	}()

	wg.Wait()
}
