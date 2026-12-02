package backup

import (
	"testing"
	"time"
)

// A kept backup (Keep, ADR-0102 §4, R-N4 B9) is neither pruned nor counted:
// it sits in no bucket, so each bucket keeps its full count of the others.
// Keeping the 3 newest manual backups does not leave the 2 older ones to be
// pruned as "beyond the newest 3", and keeping an old daily one neither loses
// it to rotation nor changes which of the others stay.
func TestRetentionNeitherPrunesNorCountsAKeptBackup(t *testing.T) {
	day := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC) // a Thursday
	var daily, manual []Backup
	for i := 0; i < 9; i++ {
		daily = append(daily, at(KindAuto, day.AddDate(0, 0, -i)))
	}
	for i := 0; i < 5; i++ {
		manual = append(manual, at(KindManual, day.Add(-time.Duration(i)*time.Hour)))
	}
	keptAt := day
	daily[8].PinnedAt = &keptAt // the oldest daily
	for i := 0; i < 3; i++ {
		manual[i].PinnedAt = &keptAt // the 3 newest manual
	}
	rows := append(append([]Backup{}, daily...), manual...)

	stays := map[string]bool{}
	for _, b := range kept(DefaultRetention(7), rows) {
		stays[b.ID] = true
	}
	for _, b := range rows {
		if b.PinnedAt != nil && !stays[b.ID] {
			t.Errorf("rotation pruned kept backup %s", b.ID)
		}
	}
	// The manual bucket counts only the 2 not kept: both under its 3.
	for _, b := range manual[3:] {
		if !stays[b.ID] {
			t.Errorf("pruned %s — the kept manual backups took the bucket's slots", b.ID)
		}
	}
	// The daily bucket keeps its 7 newest of the others; the 8th of them is
	// in the same ISO week as the oldest of those 7, so no weekly slot either.
	for i, b := range daily[:8] {
		if want := i < 7; stays[b.ID] != want {
			t.Errorf("daily %s stays = %v, want %v", b.ID, stays[b.ID], want)
		}
	}
}
