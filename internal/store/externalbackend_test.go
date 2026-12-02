package store

import (
	"context"
	"errors"
	"testing"
)

// TestSetExternalBackendAllocatesLowestFreePort covers the core allocation
// contract (external-backend task-1 brief): the first enable in an empty
// range gets the lowest port in [portFrom,portTo], persisted through GetServer
// (not just the raw write return value — the "green tests mocking the bug"
// class this repo has hit before, guarded the same way
// TestAttachServerToNetworkAllocatesLowestFreePort is in networks_test.go).
func TestSetExternalBackendAllocatesLowestFreePort(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	srv := mkBackend(t, s, acc)

	port, err := s.SetExternalBackend(ctx, srv.ID, true, 33000, 33511)
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if port != 33000 {
		t.Fatalf("want lowest free port 33000, got %d", port)
	}
	got, err := s.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.ExternalBackendPort != 33000 {
		t.Fatalf("column not persisted: %d", got.ExternalBackendPort)
	}
}

// TestSetExternalBackendDisableClearsPort covers the disable branch: it
// clears the column back to 0 and is idempotent to call after enable.
func TestSetExternalBackendDisableClearsPort(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	srv := mkBackend(t, s, acc)

	if _, err := s.SetExternalBackend(ctx, srv.ID, true, 33000, 33511); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if port, err := s.SetExternalBackend(ctx, srv.ID, false, 33000, 33511); err != nil {
		t.Fatalf("disable: %v", err)
	} else if port != 0 {
		t.Fatalf("disable return = %d, want 0", port)
	}
	got, err := s.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if got.ExternalBackendPort != 0 {
		t.Fatalf("disable did not clear port: %d", got.ExternalBackendPort)
	}
}

// TestSetExternalBackendExhaustionIsSentinel covers the exhaustion error: once
// every port in [portFrom,portTo] is taken, the next enable must fail with
// ErrExternalPortsExhausted, never a raw constraint error, mirroring
// TestAttachServerToNetworkRangeExhausted's contract for network ports.
func TestSetExternalBackendExhaustionIsSentinel(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s)
	a := mkBackend(t, s, acc)
	b := mkBackend(t, s, acc)

	if _, err := s.SetExternalBackend(ctx, a.ID, true, 33000, 33000); err != nil {
		t.Fatalf("enable a: %v", err)
	}
	_, err := s.SetExternalBackend(ctx, b.ID, true, 33000, 33000) // range full
	if !errors.Is(err, ErrExternalPortsExhausted) {
		t.Fatalf("want ErrExternalPortsExhausted, got %v", err)
	}
}
