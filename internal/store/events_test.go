package store

import (
	"context"
	"testing"
)

func TestServerEventsRecordListPrune(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	// Record two events; IDs auto-generated when empty.
	if err := s.RecordServerEvent(ctx, ServerEvent{ServerID: "srv1", AccountID: "acc1", Kind: "state.running", Region: "na"}); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := s.RecordServerEvent(ctx, ServerEvent{ServerID: "srv1", AccountID: "acc1", Kind: "state.hibernated"}); err != nil {
		t.Fatalf("record 2: %v", err)
	}
	got, err := s.ListServerEvents(ctx, "srv1", 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("list: %v %+v", err, got)
	}
	// Newest first.
	if got[0].Kind != "state.hibernated" || got[1].Kind != "state.running" {
		t.Fatalf("order: %+v", got)
	}
	if got[0].ID == "" || got[0].CreatedAt.IsZero() {
		t.Fatalf("id/ts not set: %+v", got[0])
	}
	// Prune(90) removes nothing fresh.
	n, err := s.PruneServerEvents(ctx, 90)
	if err != nil || n != 0 {
		t.Fatalf("prune: %d %v", n, err)
	}
}

// TestPruneServerEventsDeletesStale verifies that stale rows are actually
// deleted, not just counted. A sign inversion in the WHERE clause would pass
// the basic test above (returns 0 on fresh rows) but fail to delete old ones.
func TestPruneServerEventsDeletesStale(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	// Record an event for "srvold".
	if err := s.RecordServerEvent(ctx, ServerEvent{ServerID: "srvold", AccountID: "acc1", Kind: "quota.stop"}); err != nil {
		t.Fatalf("record srvold: %v", err)
	}

	// Backdate it to 91 days ago so it qualifies for pruning at 90 days.
	_, err := s.pool.Exec(ctx, "UPDATE server_events SET created_at = now() - interval '91 days' WHERE server_id = $1", "srvold")
	if err != nil {
		t.Fatalf("backdate: %v", err)
	}

	// Prune(90) should delete the stale event and return count=1.
	n, err := s.PruneServerEvents(ctx, 90)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if n != 1 {
		t.Fatalf("prune count: got %d, want 1", n)
	}

	// Verify the event is actually gone.
	got, err := s.ListServerEvents(ctx, "srvold", 10)
	if err != nil {
		t.Fatalf("list after prune: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("stale event should be deleted, got %d rows: %+v", len(got), got)
	}
}

// TestServerEventExplicitID verifies that RecordServerEvent passes through
// an explicit ID without modification.
func TestServerEventExplicitID(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()

	const fixedID = "evt_fixed"
	if err := s.RecordServerEvent(ctx, ServerEvent{
		ID:        fixedID,
		ServerID:  "srv1",
		AccountID: "acc1",
		Kind:      "custom.event",
	}); err != nil {
		t.Fatalf("record with explicit ID: %v", err)
	}

	got, err := s.ListServerEvents(ctx, "srv1", 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 event, got %d", len(got))
	}
	if got[0].ID != fixedID {
		t.Fatalf("ID passthrough failed: got %q, want %q", got[0].ID, fixedID)
	}
}

func TestForensicRowsSurviveServerDelete(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	// Create a real server row (same pattern as other store_test.go cases),
	// attach an event + an audit row, then delete the server.
	srv, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601"})
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	srvID := srv.ID
	if err := s.RecordServerEvent(ctx, ServerEvent{ServerID: srvID, AccountID: "acc1", Kind: "quota.stop"}); err != nil {
		t.Fatalf("event: %v", err)
	}
	if err := s.InsertAudit(ctx, AuditEntry{ID: "aud1", ServerID: srvID, AccountID: "acc1", Action: "server.delete"}); err != nil {
		t.Fatalf("audit: %v", err)
	}
	if _, err := s.DeleteServer(ctx, srvID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if evs, _ := s.ListServerEvents(ctx, srvID, 10); len(evs) != 1 {
		t.Fatalf("events must survive delete: %+v", evs)
	}
	if aud, _ := s.ListAudit(ctx, srvID, 10); len(aud) != 1 {
		t.Fatalf("audit must survive delete: %+v", aud)
	}
	// And inserting audit AFTER the delete works now (the old FK made this fail).
	if err := s.InsertAudit(ctx, AuditEntry{ID: "aud2", ServerID: srvID, AccountID: "acc1", Action: "server.delete"}); err != nil {
		t.Fatalf("post-delete audit insert must succeed: %v", err)
	}
}

// TestErrorWritesRecordEvents verifies that the two central error setters
// (SetServerInstallError / SetServerStartError) also record forensic events
// when given a non-empty message, and record nothing when clearing ("").
func TestErrorWritesRecordEvents(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	srv, err := s.CreateServer(ctx, Server{ID: "s1", Hostname: "a.host", Container: "mc_s1", Addr: "127.0.0.1:25601"})
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	srvID := srv.ID
	if err := s.SetServerStartError(ctx, srvID, "OOM: container exited 137"); err != nil {
		t.Fatalf("set start error: %v", err)
	}
	if err := s.SetServerInstallError(ctx, srvID, "modpack fetch 404"); err != nil {
		t.Fatalf("set install error: %v", err)
	}
	// Clearing must NOT add events.
	if err := s.SetServerStartError(ctx, srvID, ""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	evs, err := s.ListServerEvents(ctx, srvID, 10)
	if err != nil || len(evs) != 2 {
		t.Fatalf("want 2 events: %v %+v", err, evs)
	}
	kinds := map[string]bool{evs[0].Kind: true, evs[1].Kind: true}
	if !kinds["error.start"] || !kinds["error.install"] {
		t.Fatalf("kinds: %+v", evs)
	}
	if evs[0].Detail == "" {
		t.Fatalf("detail must carry the message: %+v", evs[0])
	}
}
