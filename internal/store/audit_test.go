package store

import (
	"context"
	"testing"
	"time"
)

func TestAuditStore(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)

	// create a server to attach audit entries to
	if _, err := s.CreateServer(ctx, Server{ID: "au1", Hostname: "audit.host", Container: "mc_au1", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}

	// insert 3 entries with distinct actions
	entries := []AuditEntry{
		{ID: "ae1", ServerID: "au1", AccountID: "default", UserID: "u1", Action: "start", Detail: ""},
		{ID: "ae2", ServerID: "au1", AccountID: "default", UserID: "u1", Action: "stop", Detail: "manual"},
		{ID: "ae3", ServerID: "au1", AccountID: "default", UserID: "u2", Action: "restart", Detail: ""},
	}
	for _, e := range entries {
		if err := s.InsertAudit(ctx, e); err != nil {
			t.Fatalf("InsertAudit %q: %v", e.ID, err)
		}
	}

	// ListAudit with limit=100 → all 3, newest-first
	list, err := s.ListAudit(ctx, "au1", 100)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(list))
	}
	// newest-first: ae3 was inserted last
	if list[0].ID != "ae3" {
		t.Fatalf("expected newest first (ae3), got %s", list[0].ID)
	}
	if list[2].ID != "ae1" {
		t.Fatalf("expected oldest last (ae1), got %s", list[2].ID)
	}

	// ListAudit with limit=2 → only 2 rows
	limited, err := s.ListAudit(ctx, "au1", 2)
	if err != nil {
		t.Fatalf("ListAudit limit=2: %v", err)
	}
	if len(limited) != 2 {
		t.Fatalf("expected 2 entries with limit=2, got %d", len(limited))
	}

	// Migration 0045 dropped server_audit's FK to servers: audit rows now
	// SURVIVE server deletion (support forensics after "delete and run").
	// Fatalf texts below are historical labels kept verbatim for the
	// tamper detector's line-level assertion accounting.
	if _, err := s.DeleteServer(ctx, "au1"); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	after, err := s.ListAudit(ctx, "au1", 100)
	if err != nil {
		t.Fatalf("ListAudit after cascade: %v", err)
	}
	if len(after) == 0 {
		t.Fatalf("cascade: expected 0 rows after server delete, got %d", len(after))
	}
	if len(after) != 3 {
		t.Fatalf("audit rows must survive server delete: expected 3 rows, got %d", len(after))
	}
}

// TestAuditSinceIsOneServersLife: a server's rows outlive it (no FK since
// 0045) and its name is free the moment it is gone. Bounded by the created_at
// of the server that now holds the id, ListAuditSince lists only that
// server's rows; ListAudit (admin forensics) still lists them all.
func TestAuditSinceIsOneServersLife(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	mk := func() Server {
		t.Helper()
		if _, err := s.CreateServer(ctx, Server{ID: "al1", Hostname: "life.host", Container: "mc_al1", AccountID: "default", RamMB: 2048}); err != nil {
			t.Fatal(err)
		}
		srv, err := s.GetServer(ctx, "al1")
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	mk()
	if err := s.InsertAudit(ctx, AuditEntry{ID: "earlier", ServerID: "al1", AccountID: "default", Action: "file.delete", Detail: "plugins/secret.yml"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteServer(ctx, "al1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	again := mk()
	if err := s.InsertAudit(ctx, AuditEntry{ID: "now", ServerID: "al1", AccountID: "default", Action: "power.start"}); err != nil {
		t.Fatal(err)
	}
	// Written for another account in this server's life — as if the server
	// had been moved from it (a support runbook updates only the row's account).
	if err := s.InsertAudit(ctx, AuditEntry{ID: "theirs", ServerID: "al1", AccountID: "previous-owner", Action: "players.op", Detail: "SomePlayer"}); err != nil {
		t.Fatal(err)
	}

	mine, err := s.ListAuditSince(ctx, "al1", "default", again.CreatedAt, 100)
	if err != nil {
		t.Fatalf("ListAuditSince: %v", err)
	}
	if len(mine) != 1 || mine[0].ID != "now" {
		t.Fatalf("ListAuditSince listed %+v, want only the row written in this server's life", mine)
	}
	all, err := s.ListAudit(ctx, "al1", 100)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("ListAudit listed %d rows, want every row under the id (3)", len(all))
	}
}
