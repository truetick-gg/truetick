package lifecycle

import (
	"context"
	"testing"
)

// TestFakeEngineCPUResources: Create with CPUShares persists it in the fake;
// UpdateResources changes the record in place (no recreate — id/env untouched);
// CPUResources reports the current values, and errors for a missing container.
func TestFakeEngineCPUResources(t *testing.T) {
	e := NewFakeEngine()
	spec := ContainerSpec{Name: "mc_x", Image: "img", MemoryMB: 2048, CPUs: 1.0, CPUShares: 1024}
	if err := e.Create(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	cpus, shares, err := e.CPUResources(context.Background(), "mc_x")
	if err != nil || cpus != 1.0 || shares != 1024 {
		t.Fatalf("got cpus=%v shares=%d err=%v", cpus, shares, err)
	}
	if err := e.UpdateResources(context.Background(), "mc_x", 2.0, 1024); err != nil {
		t.Fatal(err)
	}
	cpus, shares, _ = e.CPUResources(context.Background(), "mc_x")
	if cpus != 2.0 || shares != 1024 {
		t.Fatalf("update not applied: cpus=%v shares=%d", cpus, shares)
	}
	if _, _, err := e.CPUResources(context.Background(), "nope"); err == nil {
		t.Fatal("missing container must error")
	}
	// id/env unchanged by UpdateResources (no recreate).
	if got, ok := e.Created("mc_x"); !ok || got.Image != "img" || got.MemoryMB != 2048 {
		t.Fatalf("Create record mutated by UpdateResources: %+v ok=%v", got, ok)
	}
}
