package store

import (
	"context"
	"testing"
	"time"
)

// timePlus returns now + n minutes (link-code expiry helper for tests).
func timePlus(n int) time.Time { return time.Now().Add(time.Duration(n) * time.Minute) }

// seedNotificationsAccount truncates the notifications + discord link tables
// (freshStore does not clear notifications) and returns the FK-valid "default"
// account id so reruns start clean.
func seedNotificationsAccount(t *testing.T, s *Store) string {
	t.Helper()
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, "TRUNCATE notifications, discord_links, discord_link_codes"); err != nil {
		t.Fatalf("truncate notification tables: %v", err)
	}
	return "default"
}

func TestNotificationsOutbox(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedNotificationsAccount(t, s)

	// Unlinked account: pending list is empty (INNER JOIN discord_links).
	if err := s.InsertNotification(ctx, Notification{AccountID: acc, Kind: "server_woke", ServerID: "s1", Payload: map[string]string{"hostname": "demo"}}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	pend, err := s.ListPendingNotifications(ctx, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(pend) != 0 {
		t.Fatalf("want 0 pending for unlinked account, got %d", len(pend))
	}

	// Link, then the row is deliverable.
	if err := s.CreateDiscordLinkCode(ctx, "AAAA-2345", acc, timePlus(10)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemDiscordLinkCode(ctx, "duser", "AAAA-2345"); err != nil {
		t.Fatal(err)
	}
	pend, err = s.ListPendingNotifications(ctx, 10)
	if err != nil || len(pend) != 1 {
		t.Fatalf("want 1 pending, got %d err %v", len(pend), err)
	}
	if pend[0].DiscordUserID != "duser" || pend[0].Kind != "server_woke" || pend[0].Payload["hostname"] != "demo" {
		t.Fatalf("bad pending row: %+v", pend[0])
	}
	if pend[0].ServerID != "s1" {
		t.Fatalf("server_id = %q, want s1", pend[0].ServerID)
	}

	// Mark delivered -> no longer pending.
	if err := s.MarkNotificationsDelivered(ctx, []int64{pend[0].ID}); err != nil {
		t.Fatal(err)
	}
	pend, _ = s.ListPendingNotifications(ctx, 10)
	if len(pend) != 0 {
		t.Fatalf("want 0 after delivery, got %d", len(pend))
	}
}

func TestNotificationsDedup(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedNotificationsAccount(t, s)
	n := Notification{AccountID: acc, Kind: "low_balance", DedupKey: "low_balance:" + acc + ":2026-06-14"}
	if err := s.InsertNotification(ctx, n); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertNotification(ctx, n); err != nil { // ON CONFLICT DO NOTHING
		t.Fatalf("dup insert should be a no-op error-free: %v", err)
	}
	// Link + count: exactly one row survived.
	if err := s.CreateDiscordLinkCode(ctx, "BBBB-2345", acc, timePlus(10)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemDiscordLinkCode(ctx, "du2", "BBBB-2345"); err != nil {
		t.Fatal(err)
	}
	pend, _ := s.ListPendingNotifications(ctx, 10)
	if len(pend) != 1 {
		t.Fatalf("dedup failed: %d rows", len(pend))
	}
	// Empty Payload marshals to {} and round-trips to an empty (non-nil) map.
	if pend[0].Payload == nil {
		t.Fatal("payload should decode to a non-nil empty map")
	}
}

func TestListPendingDeliveriesIncludesUnlinkedWithEmail(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedAccount(t, s) // unlinked account
	payload := map[string]string{"amountMicros": "5000000", "balanceMicros": "850000",
		"amountUsd": "5.00", "balanceUsd": "0.85"}
	if err := s.InsertNotification(ctx, Notification{AccountID: acc, Kind: "low_balance", ServerID: "", DedupKey: "low:" + acc, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListPendingDeliveries(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	var found *PendingDelivery
	for i := range rows {
		if rows[i].AccountID == acc {
			found = &rows[i]
		}
	}
	if found == nil {
		t.Fatal("unlinked account's row missing from deliveries")
	}
	if found.Email == "" {
		t.Fatal("email not joined")
	}
	if found.DiscordUserID != "" {
		t.Fatal("expected empty discord id for unlinked")
	}
	for k, v := range payload {
		if found.Payload[k] != v {
			t.Fatalf("payload round-trip: key %q = %q, want %q (full: %+v)", k, found.Payload[k], v, found.Payload)
		}
	}
}

func TestNotificationsMarkDeliveredEmpty(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	// No-op for an empty id slice (avoids a malformed ANY query).
	if err := s.MarkNotificationsDelivered(ctx, nil); err != nil {
		t.Fatalf("mark delivered empty: %v", err)
	}
}

func TestNotificationsDeleteOld(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	acc := seedNotificationsAccount(t, s)
	if err := s.InsertNotification(ctx, Notification{AccountID: acc, Kind: "server_woke"}); err != nil {
		t.Fatal(err)
	}
	// Nothing is older than 1 day; the row survives the prune.
	if err := s.DeleteOldNotifications(ctx, 1); err != nil {
		t.Fatalf("delete old: %v", err)
	}
	if err := s.CreateDiscordLinkCode(ctx, "CCCC-2345", acc, timePlus(10)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemDiscordLinkCode(ctx, "du3", "CCCC-2345"); err != nil {
		t.Fatal(err)
	}
	pend, _ := s.ListPendingNotifications(ctx, 10)
	if len(pend) != 1 {
		t.Fatalf("recent row must survive prune, got %d", len(pend))
	}
}
