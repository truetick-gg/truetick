package servermove

import (
	"context"
	"io"
	"reflect"
	"testing"
	"time"
)

// R-N4 B6 (ADR-0102 §6): each copied archive takes the time of its import as
// its mtime on the target, and the offsite mirror takes the newest by mtime —
// so a move copies the snapshots taken before operations first, then the rest
// oldest to newest: the newest backup is the newest file there.
func TestStreamOrder(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 9, 25, h, 0, 0, 0, time.UTC) }
	in := []BackupRef{ // newest first, as the central list comes
		{ID: "manual-12", Kind: "manual", CreatedAt: at(12)},
		{ID: "snap-11", Kind: "preop", CreatedAt: at(11)},
		{ID: "auto-10", Kind: "auto", CreatedAt: at(10)},
		{ID: "snap-9", Kind: "preop", CreatedAt: at(9)},
		{ID: "legacy-8", Kind: "legacy", CreatedAt: at(8)},
	}
	var got []string
	for _, r := range streamOrder(in) {
		got = append(got, r.ID)
	}
	want := []string{"snap-9", "snap-11", "legacy-8", "auto-10", "manual-12"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if in[0].ID != "manual-12" {
		t.Fatal("streamOrder reordered its input in place")
	}
}

func TestMoveCopiesBackupsInStreamOrder(t *testing.T) {
	var order []string
	d := okDeps(&order)
	d.ListBackups = func(context.Context, string) ([]BackupRef, error) {
		return []BackupRef{
			{ID: "new", Kind: "manual", CreatedAt: time.Unix(300, 0)},
			{ID: "snap", Kind: "preop", CreatedAt: time.Unix(200, 0)},
			{ID: "old", Kind: "auto", CreatedAt: time.Unix(100, 0)},
		}, nil
	}
	var imported []string
	d.ImportBackup = func(_ context.Context, _, _, backupID string, r io.Reader) error {
		imported = append(imported, backupID)
		_, err := io.Copy(io.Discard, r)
		return err
	}
	if err := New(d, NewInflight()).Move(context.Background(), "s1", "na-1", "na-2"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if want := []string{"snap", "old", "new"}; !reflect.DeepEqual(imported, want) {
		t.Fatalf("imported %v, want %v — the newest backup last, so it is the newest file on the target", imported, want)
	}
}
