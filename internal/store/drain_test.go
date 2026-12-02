package store

import (
	"context"
	"testing"
)

func TestSetServerNodeAndListByNode(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	// na-1 is seeded by migrations. Insert na-2 so the FK accepts it.
	if err := s.UpsertNode(ctx, Node{
		ID: "na-2", Region: "na", Label: "na-2", Kind: "local",
		Endpoint: "127.0.0.1:9091", PublicHost: "na2.example.com", State: "active",
	}); err != nil {
		t.Fatalf("UpsertNode na-2: %v", err)
	}

	// Create a server on na-1 (freshStore resets servers; uses seeded 'default' account).
	srv, err := s.CreateServer(ctx, Server{
		ID:        "drain-s1",
		Hostname:  "drain-s1.na.truetick.gg",
		Container: "mc_drain-s1",
		Addr:      "127.0.0.1:25701",
		AccountID: "default",
		NodeID:    "na-1",
		RamMB:     2048,
	})
	if err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	if srv.NodeID != "na-1" {
		t.Fatalf("precondition: NodeID = %q, want na-1", srv.NodeID)
	}

	// Reassign to na-2.
	if err := s.SetServerNode(ctx, srv.ID, "na-2"); err != nil {
		t.Fatalf("SetServerNode: %v", err)
	}

	// Server should appear under na-2.
	got, err := s.ListServersByNode(ctx, "na-2")
	if err != nil {
		t.Fatalf("ListServersByNode(na-2): %v", err)
	}
	found := false
	for _, sv := range got {
		if sv.ID == srv.ID {
			found = true
			if sv.NodeID != "na-2" {
				t.Fatalf("NodeID = %q, want na-2", sv.NodeID)
			}
		}
	}
	if !found {
		t.Fatalf("server %s not listed under na-2 after reassignment", srv.ID)
	}

	// Server should no longer appear under na-1.
	old, err := s.ListServersByNode(ctx, "na-1")
	if err != nil {
		t.Fatalf("ListServersByNode(na-1): %v", err)
	}
	for _, sv := range old {
		if sv.ID == srv.ID {
			t.Fatal("server still listed under na-1 after reassignment")
		}
	}
}
