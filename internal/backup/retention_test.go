package backup

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"
)

// at is a backup of kind taken at t, with an ID that sorts like its time.
func at(kind string, t time.Time) Backup {
	return Backup{ID: kind + "-" + t.UTC().Format("20060102T1504"), CreatedAt: t, Kind: kind}
}

func ids(rows []Backup) []string {
	out := make([]string, 0, len(rows))
	for _, b := range rows {
		out = append(out, b.ID)
	}
	sort.Strings(out)
	return out
}

// kept returns the rows Prunable does not return.
func kept(p Retention, rows []Backup) []Backup {
	drop := map[string]bool{}
	for _, b := range p.Prunable(rows) {
		drop[b.ID] = true
	}
	var out []Backup
	for _, b := range rows {
		if !drop[b.ID] {
			out = append(out, b)
		}
	}
	return out
}

// The daily sweep over 60 days: the 7 newest stay, plus the newest backup of
// each of the 4 ISO weeks before the week of the oldest of those 7.
func TestRetentionKeepsSevenDailyAndFourWeekly(t *testing.T) {
	// Thursday 2026-09-24, 04:00 UTC, and the 59 days before it.
	newest := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC)
	var rows []Backup
	for d := 0; d < 60; d++ {
		rows = append(rows, at(KindAuto, newest.AddDate(0, 0, -d)))
	}
	got := ids(kept(DefaultRetention(7), rows))
	want := ids([]Backup{
		// daily: 09-18 (Fri, ISO week 38) … 09-24 (Thu, week 39)
		at(KindAuto, newest), at(KindAuto, newest.AddDate(0, 0, -1)), at(KindAuto, newest.AddDate(0, 0, -2)),
		at(KindAuto, newest.AddDate(0, 0, -3)), at(KindAuto, newest.AddDate(0, 0, -4)), at(KindAuto, newest.AddDate(0, 0, -5)),
		at(KindAuto, newest.AddDate(0, 0, -6)),
		// weekly: the Sundays ending ISO weeks 37, 36, 35, 34 — week 38 is
		// the oldest daily's own week and gets no weekly of its own
		at(KindAuto, time.Date(2026, 9, 13, 4, 0, 0, 0, time.UTC)),
		at(KindAuto, time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC)),
		at(KindAuto, time.Date(2026, 8, 30, 4, 0, 0, 0, time.UTC)),
		at(KindAuto, time.Date(2026, 8, 23, 4, 0, 0, 0, time.UTC)),
	})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kept %v\nwant %v", got, want)
	}
}

// A burst of one kind never evicts another — the reason for buckets: under
// one shared pool of 7, ten "Back up now" clicks left no daily backup at all.
func TestRetentionBucketsAreIndependent(t *testing.T) {
	day := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC)
	var rows []Backup
	for d := 0; d < 7; d++ {
		rows = append(rows, at(KindAuto, day.AddDate(0, 0, -d)))
	}
	for m := 0; m < 10; m++ {
		rows = append(rows, at(KindManual, day.Add(time.Duration(m+1)*time.Minute)))
	}
	for s := 0; s < 30; s++ {
		rows = append(rows, at(KindScheduled, day.Add(-time.Duration(s)*time.Hour)))
	}
	p := DefaultRetention(7)
	count := map[string]int{}
	for _, b := range kept(p, rows) {
		count[b.Kind]++
	}
	if count[KindAuto] != 7 || count[KindManual] != 3 || count[KindScheduled] != 7 {
		t.Fatalf("kept %v, want 7 auto, 3 manual, 7 scheduled", count)
	}
	// And within a bucket the newest are the ones kept.
	for _, b := range p.Prunable(rows) {
		if b.Kind == KindManual && b.CreatedAt.After(day.Add(7*time.Minute)) {
			t.Fatalf("dropped %s, one of the 3 newest manual backups", b.ID)
		}
	}
}

// Legacy rows were taken by any path before kinds were recorded; they count
// as automatic, the kind most of them are.
func TestRetentionCountsLegacyAsAutomatic(t *testing.T) {
	day := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC)
	var rows []Backup
	for d := 0; d < 5; d++ {
		rows = append(rows, at(KindAuto, day.AddDate(0, 0, -d)))
	}
	for d := 5; d < 9; d++ {
		rows = append(rows, at(KindLegacy, day.AddDate(0, 0, -d)))
	}
	rows = append(rows, Backup{ID: "no-kind", CreatedAt: day.AddDate(0, 0, -9)}) // before the column existed in memory
	got := ids(DefaultRetention(7).Prunable(rows))
	// 10 automatic-bucket rows: the 7 newest are daily (09-18 … 09-24, down to
	// Friday of ISO week 38); 09-16 and 09-17 are in week 38 too, and 09-15
	// ("no-kind", Tuesday of week 38) as well — no week before 38 has a row.
	want := ids([]Backup{at(KindLegacy, day.AddDate(0, 0, -7)), at(KindLegacy, day.AddDate(0, 0, -8)), {ID: "no-kind"}})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pruned %v, want %v", got, want)
	}
}

func TestRetentionPerKindCounts(t *testing.T) {
	day := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		kind string
		keep int
	}{{KindManual, 3}, {KindScheduled, 7}, {KindAdopted, 3}} {
		var rows []Backup
		for i := 0; i < 12; i++ {
			rows = append(rows, at(c.kind, day.Add(-time.Duration(i)*time.Hour)))
		}
		k := kept(DefaultRetention(7), rows)
		if len(k) != c.keep {
			t.Errorf("%s: kept %d of 12, want %d", c.kind, len(k), c.keep)
			continue
		}
		for _, b := range k {
			if b.CreatedAt.Before(day.Add(-time.Duration(c.keep-1) * time.Hour)) {
				t.Errorf("%s: kept %s, not one of the %d newest", c.kind, b.ID, c.keep)
			}
		}
	}
}

// A snapshot taken before an operation lives out its TTL outside rotation
// (ADR-0102 §5, B5): however many there are, and whatever else is taken, the
// retention never removes one — the TTL janitor does. Before B5 the newest 3
// were kept by count.
func TestRetentionNeverRotatesASnapshotTakenBeforeAnOperation(t *testing.T) {
	day := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC)
	var rows []Backup
	for i := 0; i < 12; i++ {
		rows = append(rows, at(KindPreop, day.Add(-time.Duration(i)*time.Hour)))
	}
	for i := 0; i < 20; i++ {
		rows = append(rows, at(KindManual, day.Add(time.Duration(i)*time.Minute)))
	}
	for _, b := range DefaultRetention(7).Prunable(rows) {
		if b.Kind == KindPreop {
			t.Fatalf("rotation dropped snapshot %s — only its TTL may", b.ID)
		}
	}
}

// The reaper's last backup is the copy the reap email promises; rotation never
// takes it, however many there are.
func TestRetentionNeverDropsAReapedBackup(t *testing.T) {
	day := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC)
	var rows []Backup
	for i := 0; i < 20; i++ {
		rows = append(rows, at(KindReaped, day.AddDate(0, 0, -i)))
	}
	if got := DefaultRetention(7).Prunable(rows); len(got) != 0 {
		t.Fatalf("pruned %d reaped backups, want none", len(got))
	}
}

// Prunable does not depend on the order the store returned, and does not
// reorder the caller's slice.
func TestRetentionIgnoresInputOrder(t *testing.T) {
	day := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC)
	var rows []Backup
	for i := 0; i < 40; i++ {
		kind := []string{KindAuto, KindManual, KindScheduled, KindLegacy}[i%4]
		rows = append(rows, at(kind, day.Add(-time.Duration(i)*7*time.Hour)))
	}
	reversed := make([]Backup, len(rows))
	for i, b := range rows {
		reversed[len(rows)-1-i] = b
	}
	before := fmt.Sprint(reversed)
	p := DefaultRetention(7)
	if a, b := ids(p.Prunable(rows)), ids(p.Prunable(reversed)); !reflect.DeepEqual(a, b) {
		t.Fatalf("result depends on input order:\n%v\n%v", a, b)
	}
	if fmt.Sprint(reversed) != before {
		t.Fatal("Prunable reordered the caller's slice")
	}
}

// Nothing is dropped while every bucket is under its count — a new server's
// first backups all stay.
func TestRetentionKeepsEverythingUnderTheCounts(t *testing.T) {
	day := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC)
	rows := []Backup{
		at(KindAuto, day), at(KindAuto, day.AddDate(0, 0, -1)),
		at(KindManual, day.Add(time.Hour)), at(KindScheduled, day.Add(2*time.Hour)),
		at(KindPreop, day.Add(3*time.Hour)), at(KindAdopted, day.Add(4*time.Hour)),
		at(KindReaped, day.Add(5*time.Hour)),
	}
	if got := DefaultRetention(7).Prunable(rows); len(got) != 0 {
		t.Fatalf("pruned %v from a server under every count", ids(got))
	}
}

// ISO weeks run across the new year: week 1 of 2027 starts on Monday
// 2027-01-04, so 2026-12-28 … 2027-01-03 is ISO week 53 of 2026.
func TestRetentionWeeksCrossTheYear(t *testing.T) {
	newest := time.Date(2027, 1, 20, 4, 0, 0, 0, time.UTC) // Wednesday, ISO 2027-W03
	var rows []Backup
	for d := 0; d < 45; d++ {
		rows = append(rows, at(KindAuto, newest.AddDate(0, 0, -d)))
	}
	var weekly []string
	for _, b := range kept(DefaultRetention(7), rows) {
		if b.CreatedAt.Before(newest.AddDate(0, 0, -6)) {
			y, w := b.CreatedAt.ISOWeek()
			weekly = append(weekly, fmt.Sprintf("%d-W%02d", y, w))
		}
	}
	sort.Strings(weekly)
	// The oldest daily is 2027-01-14 (Thursday, W02); the weekly ones are the
	// four ISO weeks before W02, across the year boundary.
	want := []string{"2026-W51", "2026-W52", "2026-W53", "2027-W01"}
	if !reflect.DeepEqual(weekly, want) {
		t.Fatalf("weekly weeks %v, want %v", weekly, want)
	}
}

// Weeks are UTC weeks whatever zone the times arrive in (pgx hands timestamptz
// back in time.Local). At +14h a backup taken Sunday 23:30 UTC is Monday
// local — a different ISO week — so a week computed in the local zone would
// pick other weekly backups.
func TestRetentionWeeksAreUTCWhateverTheZone(t *testing.T) {
	newest := time.Date(2026, 9, 24, 23, 30, 0, 0, time.UTC)
	far := time.FixedZone("UTC+14", 14*3600)
	var inUTC, inFar []Backup
	for d := 0; d < 60; d++ {
		b := at(KindAuto, newest.AddDate(0, 0, -d))
		inUTC = append(inUTC, b)
		b.CreatedAt = b.CreatedAt.In(far)
		inFar = append(inFar, b)
	}
	p := DefaultRetention(7)
	if a, b := ids(kept(p, inUTC)), ids(kept(p, inFar)); !reflect.DeepEqual(a, b) {
		t.Fatalf("kept depends on the zone:\nUTC    %v\nUTC+14 %v", a, b)
	}
	for _, b := range kept(p, inFar) {
		if b.CreatedAt.Before(newest.AddDate(0, 0, -6)) && b.CreatedAt.UTC().Weekday() != time.Sunday {
			t.Fatalf("weekly backup %s is a %s in UTC, want the Sunday that ends its UTC week", b.ID, b.CreatedAt.UTC().Weekday())
		}
	}
}

// Two backups of a kind taken in the same second: which one stays does not
// depend on the order the store returned them in.
func TestRetentionBreaksTiesTheSameWayEveryTime(t *testing.T) {
	day := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC)
	rows := []Backup{
		{ID: "m-a", CreatedAt: day, Kind: KindManual},
		{ID: "m-b", CreatedAt: day, Kind: KindManual}, // same second as m-a, at the edge of the 3 kept
		{ID: "m-new1", CreatedAt: day.Add(2 * time.Minute), Kind: KindManual},
		{ID: "m-new2", CreatedAt: day.Add(time.Minute), Kind: KindManual},
	}
	reversed := []Backup{rows[3], rows[2], rows[1], rows[0]}
	p := DefaultRetention(7)
	a, b := ids(p.Prunable(rows)), ids(p.Prunable(reversed))
	if !reflect.DeepEqual(a, b) || len(a) != 1 {
		t.Fatalf("pruned %v and %v for the same rows in two orders, want one and the same row", a, b)
	}
}

// Weekly keeps the 4 most recent weeks that HAVE an automatic backup: weeks in
// which every attempt failed do not use up a slot (ADR-0102, B3 note).
func TestRetentionWeeklySkipsWeeksWithoutABackup(t *testing.T) {
	newest := time.Date(2026, 9, 24, 4, 0, 0, 0, time.UTC) // Thursday, ISO week 39
	var rows []Backup
	for d := 0; d < 70; d++ {
		ts := newest.AddDate(0, 0, -d)
		if _, w := ts.ISOWeek(); w == 36 || w == 37 {
			continue // two weeks without a backup
		}
		rows = append(rows, at(KindAuto, ts))
	}
	var weeks []int
	for _, b := range kept(DefaultRetention(7), rows) {
		if b.CreatedAt.Before(newest.AddDate(0, 0, -6)) {
			_, w := b.CreatedAt.ISOWeek()
			weeks = append(weeks, w)
		}
	}
	sort.Ints(weeks)
	if want := []int{32, 33, 34, 35}; !reflect.DeepEqual(weeks, want) {
		t.Fatalf("weekly weeks %v, want %v (the oldest daily is in week 38; 37 and 36 have none)", weeks, want)
	}
}
