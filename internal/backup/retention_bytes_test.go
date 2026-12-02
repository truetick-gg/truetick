package backup

import (
	"reflect"
	"testing"
	"time"
)

// sized is an automatic backup d days before newest, of size bytes.
func sized(newest time.Time, d int, size int64) Backup {
	b := at(KindAuto, newest.AddDate(0, 0, -d))
	b.SizeBytes = size
	return b
}

const gb = int64(1) << 30

// The maple case (ADR-0106): 34 GB archives under a 150 GB cap (3× a
// 50 GB disk) — of the 11 the buckets keep, the 4 newest fit.
func TestAutoBytesKeepsTheNewestThatFit(t *testing.T) {
	newest := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
	var rows []Backup
	for d := 0; d < 60; d++ {
		rows = append(rows, sized(newest, d, 34*gb))
	}
	p := DefaultRetention(7)
	p.AutoBytes = 150 * gb
	got := ids(kept(p, rows))
	want := ids([]Backup{sized(newest, 0, 0), sized(newest, 1, 0), sized(newest, 2, 0), sized(newest, 3, 0)})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kept %v, want %v", got, want)
	}
}

// The newest stays whatever its size: a world past the cap keeps one restore
// point, not none.
func TestAutoBytesNeverDropsTheNewest(t *testing.T) {
	newest := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
	rows := []Backup{sized(newest, 0, 200*gb), sized(newest, 1, 1*gb)}
	p := DefaultRetention(7)
	p.AutoBytes = 150 * gb
	if got, want := ids(kept(p, rows)), ids(rows[:1]); !reflect.DeepEqual(got, want) {
		t.Fatalf("kept %v, want %v", got, want)
	}
}

// Fewer backups than the daily count still answer to the cap; at exactly the
// cap they all stay.
func TestAutoBytesAppliesBelowTheDailyCount(t *testing.T) {
	newest := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
	rows := []Backup{sized(newest, 0, 50*gb), sized(newest, 1, 50*gb), sized(newest, 2, 50*gb), sized(newest, 3, 1)}
	p := DefaultRetention(7)
	p.AutoBytes = 150 * gb
	if got, want := ids(kept(p, rows)), ids(rows[:3]); !reflect.DeepEqual(got, want) {
		t.Fatalf("kept %v, want %v (150 GB is exactly the cap)", got, want)
	}
}

// Only automatic backups count, and only unkept ones: manual, scheduled,
// recovered, pre-op and kept backups neither count toward the cap nor go for it.
func TestAutoBytesTouchesOnlyAutomaticBackups(t *testing.T) {
	newest := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
	big := func(kind string, d int) Backup {
		b := at(kind, newest.AddDate(0, 0, -d))
		b.SizeBytes = 100 * gb
		return b
	}
	pinned := sized(newest, 5, 100*gb)
	pin := newest
	pinned.PinnedAt = &pin
	rows := []Backup{
		sized(newest, 0, 10*gb), sized(newest, 1, 10*gb),
		big(KindManual, 0), big(KindScheduled, 0), big(KindAdopted, 0), big(KindPreop, 0), pinned,
	}
	p := DefaultRetention(7)
	p.AutoBytes = 20 * gb
	if got := p.Prunable(rows); len(got) != 0 {
		t.Fatalf("pruned %v — want nothing: 20 GB of automatic backups is the cap", ids(got))
	}
	// A third daily backup takes the automatic ones over: the oldest goes.
	rows = append(rows, sized(newest, 2, 10*gb))
	if got, want := ids(p.Prunable(rows)), ids([]Backup{sized(newest, 2, 0)}); !reflect.DeepEqual(got, want) {
		t.Fatalf("pruned %v, want %v", got, want)
	}
}

// A cut that lands among the weekly backups counts only what the buckets
// keep: the other backups of a week, which the buckets prune anyway, do not
// move it. 60 days of 1 GB daily backups; the buckets keep 7 daily + 4 weekly
// = 11 GB; a 9 GB cap keeps the 7 daily and the 2 newest weekly. Legacy rows
// count as automatic.
func TestAutoBytesCutAmongTheWeeklies(t *testing.T) {
	newest := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC) // Thursday, as in the bucket test
	var rows []Backup
	for d := 0; d < 60; d++ {
		b := sized(newest, d, gb)
		if d%2 == 1 {
			b.Kind = KindLegacy
		}
		rows = append(rows, b)
	}
	byCount := kept(DefaultRetention(7), rows)
	if len(byCount) != 11 {
		t.Fatalf("buckets keep %d, want 11 (7 daily + 4 weekly)", len(byCount))
	}
	p := DefaultRetention(7)
	p.AutoBytes = 9 * gb
	got := kept(p, rows)
	sortNewestFirst(byCount)
	if want := ids(byCount[:9]); !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("kept %v, want the 7 daily and the 2 newest weekly %v", ids(got), want)
	}
}

// 0 is no cap: the buckets alone decide, as before ADR-0106.
func TestAutoBytesZeroIsNoCap(t *testing.T) {
	newest := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
	var rows []Backup
	for d := 0; d < 7; d++ {
		rows = append(rows, sized(newest, d, 1000*gb))
	}
	if got := DefaultRetention(7).Prunable(rows); len(got) != 0 {
		t.Fatalf("pruned %v with no cap", ids(got))
	}
}
