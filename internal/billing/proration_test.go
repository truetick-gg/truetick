package billing

import (
	"testing"
	"time"
)

// $3/GB-month in µ$ — the ADR-0012 default rate used across these tables.
const testFlatRate = int64(3_000_000)

func TestDailyMicros(t *testing.T) {
	cases := []struct {
		ramMB int
		want  int64
	}{
		{4096, 400_000}, // $0.40/day — doc'd exact case from flat.go
		{2048, 200_000},
		{8192, 800_000},
		{16384, 1_600_000},
		{32768, 3_200_000},
	}
	for _, c := range cases {
		if got := DailyMicros(c.ramMB, testFlatRate); got != c.want {
			t.Errorf("DailyMicros(%d) = %d, want %d", c.ramMB, got, c.want)
		}
	}
}

// FlatBiller.dailyMicros must produce identical numbers (one source of price).
func TestFlatBillerDailyMicrosDelegates(t *testing.T) {
	f := NewFlatBiller(nil, nil, testFlatRate)
	for _, ram := range []int{2048, 4096, 24576} {
		if f.dailyMicros(ram) != DailyMicros(ram, testFlatRate) {
			t.Errorf("dailyMicros(%d) diverges from DailyMicros", ram)
		}
	}
}

func TestProrateRemainderOfDay(t *testing.T) {
	noon := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	midnight := time.Date(2026, 7, 13, 0, 0, 0, 0, time.UTC)
	almostOver := time.Date(2026, 7, 13, 23, 59, 59, 0, time.UTC)
	cases := []struct {
		name     string
		old, new int
		now      time.Time
		want     int64
	}{
		// diff(4096→8192) = 400000 µ$/day
		{"noon = half the diff", 4096, 8192, noon, 200_000},
		{"day start = full diff", 4096, 8192, midnight, 400_000},
		{"last second = floor(400000*1/86400)", 4096, 8192, almostOver, 4},
		{"downsize = 0", 8192, 4096, noon, 0},
		{"no-op = 0", 4096, 4096, noon, 0},
		{"big jump at noon", 2048, 32768, noon, 1_500_000},
	}
	for _, c := range cases {
		if got := ProrateRemainderOfDay(c.old, c.new, testFlatRate, c.now); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

// Non-UTC input must not shift the day boundary: 02:00 Kyiv (UTC+3) = 23:00 UTC prev day.
func TestProrateRemainderOfDayNormalizesToUTC(t *testing.T) {
	kyiv := time.FixedZone("EEST", 3*3600)
	local := time.Date(2026, 7, 14, 2, 0, 0, 0, kyiv) // = 2026-07-13 23:00 UTC → 3600s left
	want := int64(400_000) * 3600 / 86400             // 16666 (floor)
	if got := ProrateRemainderOfDay(4096, 8192, testFlatRate, local); got != want {
		t.Errorf("got %d, want %d", got, want)
	}
}
