package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"mchost/internal/backup"
)

func TestBackupStore(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "bs1", Hostname: "b.host", Container: "mc_bs1", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertBackup(ctx, backup.Backup{ID: "b1", ServerID: "bs1", CreatedAt: time.Unix(100, 0), SizeBytes: 10, Path: "/x/b1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertBackup(ctx, backup.Backup{ID: "b2", ServerID: "bs1", CreatedAt: time.Unix(200, 0), SizeBytes: 20, Path: "/x/b2"}); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListBackups(ctx, "bs1")
	if err != nil || len(list) != 2 || list[0].ID != "b2" { // newest-first
		t.Fatalf("list: %+v %v", list, err)
	}
	got, err := s.GetBackup(ctx, "b1")
	if err != nil || got.SizeBytes != 10 {
		t.Fatalf("get: %+v %v", got, err)
	}
	if err := s.DeleteBackup(ctx, "b1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetBackup(ctx, "b1"); err == nil {
		t.Fatal("expected not found after delete")
	}
	// cascade: deleting the server removes its backups
	if _, err := s.DeleteServer(ctx, "bs1"); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.ListBackups(ctx, "bs1"); len(l) != 0 {
		t.Fatalf("cascade: %d backups remain", len(l))
	}
}

// Every backup says which path took it (R-N4 B1, ADR-0089 D05): the panel
// labels each row, and per-kind retention buckets (ADR-0102 B3) will read it.
// A row written
// without a kind — rows from before the column, and the test-only
// backup.Manager.Create path — reads back as legacy rather than failing the
// insert and losing the row.
func TestBackupStoreKeepsKindAndReason(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "bk1", Hostname: "bk.host", Container: "mc_bk1", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []backup.Backup{
		{ID: "k-auto", ServerID: "bk1", CreatedAt: time.Unix(100, 0), SizeBytes: 1, Kind: backup.KindAuto},
		{ID: "k-pre", ServerID: "bk1", CreatedAt: time.Unix(200, 0), SizeBytes: 1, Kind: backup.KindPreop, Reason: "version-change"},
		{ID: "k-none", ServerID: "bk1", CreatedAt: time.Unix(300, 0), SizeBytes: 1},
	} {
		if err := s.InsertBackup(ctx, b); err != nil {
			t.Fatalf("insert %s: %v", b.ID, err)
		}
	}
	want := map[string][2]string{
		"k-auto": {backup.KindAuto, ""},
		"k-pre":  {backup.KindPreop, "version-change"},
		"k-none": {backup.KindLegacy, ""},
	}
	list, err := s.ListBackups(ctx, "bk1")
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %+v %v", list, err)
	}
	for _, b := range list {
		if w := want[b.ID]; b.Kind != w[0] || b.Reason != w[1] {
			t.Fatalf("%s: kind/reason = %q/%q, want %q/%q", b.ID, b.Kind, b.Reason, w[0], w[1])
		}
	}
	got, err := s.GetBackup(ctx, "k-pre")
	if err != nil || got.Kind != backup.KindPreop || got.Reason != "version-change" {
		t.Fatalf("get: %+v %v", got, err)
	}
	if err := s.InsertBackup(ctx, backup.Backup{ID: "k-bad", ServerID: "bk1", CreatedAt: time.Unix(400, 0), Kind: "nightly"}); err == nil {
		t.Fatal("an unknown kind must be refused by the table's CHECK")
	}
}

// The TTL janitor's work list (ADR-0102 §5, B5): snapshots taken before an
// operation whose 72 hours have run out. A preop row recorded before snapshots
// carried expires_at (B1–B4) is dated from its creation, so none is immortal;
// other kinds, live snapshots and pinned ones are never listed.
func TestListExpiredSnapshots(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	if _, err := s.CreateServer(ctx, Server{ID: "ex1", Hostname: "ex.host", Container: "mc_ex1", AccountID: "default", RamMB: 2048}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Minute), now.Add(time.Hour)
	for _, b := range []backup.Backup{
		{ID: "gone", ServerID: "ex1", CreatedAt: now.Add(-73 * time.Hour), Kind: backup.KindPreop, Reason: "restore", ExpiresAt: &past},
		{ID: "live", ServerID: "ex1", CreatedAt: now.Add(-time.Hour), Kind: backup.KindPreop, Reason: "restore", ExpiresAt: &future},
		{ID: "old-null", ServerID: "ex1", CreatedAt: now.Add(-80 * time.Hour), Kind: backup.KindPreop, Reason: "version-change"},
		{ID: "new-null", ServerID: "ex1", CreatedAt: now.Add(-10 * time.Hour), Kind: backup.KindPreop, Reason: "version-change"},
		{ID: "pinned", ServerID: "ex1", CreatedAt: now.Add(-90 * time.Hour), Kind: backup.KindPreop, ExpiresAt: &past},
		{ID: "daily", ServerID: "ex1", CreatedAt: now.Add(-200 * time.Hour), Kind: backup.KindAuto, ExpiresAt: &past},
		// expires_at decides wherever it is set, whatever created_at says.
		{ID: "old-but-kept", ServerID: "ex1", CreatedAt: now.Add(-100 * time.Hour), Kind: backup.KindPreop, ExpiresAt: &future},
		{ID: "new-but-due", ServerID: "ex1", CreatedAt: now.Add(-2 * time.Hour), Kind: backup.KindPreop, ExpiresAt: &past},
	} {
		if err := s.InsertBackup(ctx, b); err != nil {
			t.Fatalf("insert %s: %v", b.ID, err)
		}
	}
	if _, err := s.pool.Exec(ctx, "UPDATE backups SET pinned_at = now() WHERE id = 'pinned'"); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListExpiredSnapshots(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, b := range got {
		ids = append(ids, b.ID)
	}
	if want := []string{"old-null", "gone", "new-but-due"}; strings.Join(ids, " ") != strings.Join(want, " ") { // oldest first
		t.Fatalf("expired = %v, want %v", ids, want)
	}
	// expires_at reads back.
	b, err := s.GetBackup(ctx, "live")
	if err != nil || b.ExpiresAt == nil || !b.ExpiresAt.Equal(future) {
		t.Fatalf("live: %+v %v, want expires_at %v", b, err, future)
	}
	if b, _ := s.GetBackup(ctx, "new-null"); b.ExpiresAt != nil {
		t.Fatalf("new-null: expires_at %v, want NULL", b.ExpiresAt)
	}
}
