package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"mchost/internal/backup"
)

// Keep (R-N4 B9): SetBackupPinned writes pinned_at for the server's own
// backup only, reads back through every getter, and a kept snapshot is not
// the TTL janitor's.
func TestSetBackupPinned(t *testing.T) {
	ctx := context.Background()
	s := freshStore(t)
	for _, id := range []string{"kp1", "kp2"} {
		if _, err := s.CreateServer(ctx, Server{ID: id, Hostname: id + ".host", Container: "mc_" + id, AccountID: "default", RamMB: 2048}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	for _, b := range []backup.Backup{
		{ID: "daily", ServerID: "kp1", CreatedAt: now.Add(-time.Hour), SizeBytes: 5, Kind: backup.KindAuto},
		{ID: "snap", ServerID: "kp1", CreatedAt: now.Add(-80 * time.Hour), SizeBytes: 5, Kind: backup.KindPreop, Reason: "restore", ExpiresAt: &past},
		{ID: "theirs", ServerID: "kp2", CreatedAt: now.Add(-time.Hour), SizeBytes: 5, Kind: backup.KindManual},
	} {
		if err := s.InsertBackup(ctx, b); err != nil {
			t.Fatalf("insert %s: %v", b.ID, err)
		}
	}
	at := now.Add(-time.Second)
	if err := s.SetBackupPinned(ctx, "kp1", "daily", &at); err != nil {
		t.Fatal(err)
	}
	b, err := s.GetBackup(ctx, "daily")
	if err != nil || b.PinnedAt == nil || !b.PinnedAt.Equal(at) {
		t.Fatalf("daily: %+v %v, want pinned_at %v", b, err, at)
	}
	rows, err := s.ListBackups(ctx, "kp1")
	if err != nil || len(rows) != 2 || rows[0].ID != "daily" || rows[0].PinnedAt == nil || rows[1].PinnedAt != nil {
		t.Fatalf("list: %+v %v, want daily kept and snap not", rows, err)
	}
	// Another server's backup, or none: not found, nothing written.
	for _, c := range []struct{ server, id string }{{"kp1", "theirs"}, {"kp1", "nope"}, {"kp2", "daily"}} {
		if err := s.SetBackupPinned(ctx, c.server, c.id, &at); !errors.Is(err, backup.ErrNotFound) {
			t.Fatalf("pin %s/%s: %v, want backup.ErrNotFound", c.server, c.id, err)
		}
	}
	if b, _ := s.GetBackup(ctx, "theirs"); b.PinnedAt != nil {
		t.Fatal("another server's backup was kept")
	}
	// A kept snapshot past its 72 hours is not the janitor's; unkept, it is.
	if err := s.SetBackupPinned(ctx, "kp1", "snap", &at); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListExpiredSnapshots(ctx, now); err != nil || len(got) != 0 {
		t.Fatalf("expired while kept: %+v %v, want none", got, err)
	}
	if err := s.SetBackupPinned(ctx, "kp1", "snap", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListExpiredSnapshots(ctx, now); err != nil || len(got) != 1 || got[0].ID != "snap" || got[0].PinnedAt != nil {
		t.Fatalf("expired once unkept: %+v %v, want snap", got, err)
	}
}
