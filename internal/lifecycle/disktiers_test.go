package lifecycle

import "testing"

func TestDiskForRAM(t *testing.T) {
	tiers := DiskTiers{
		{RamMB: 2048, DiskMB: 10240},
		{RamMB: 4096, DiskMB: 15360},
		{RamMB: 8192, DiskMB: 25600},
		{RamMB: 16384, DiskMB: 51200},
	}.Sorted()
	cases := []struct {
		ram      int
		fallback int64
		want     int64
	}{
		{2048, 10240, 10240},  // exact tier boundary
		{1024, 10240, 10240},  // below smallest -> first tier
		{3000, 10240, 15360},  // round-up to next tier
		{8192, 10240, 25600},  // exact
		{16384, 10240, 51200}, // top exact
		{32768, 10240, 51200}, // above all -> max(top, fallback) = top
		{32768, 99999, 99999}, // above all, fallback bigger -> fallback
	}
	for _, c := range cases {
		if got := tiers.DiskForRAM(c.ram, c.fallback); got != c.want {
			t.Errorf("DiskForRAM(%d, %d) = %d, want %d", c.ram, c.fallback, got, c.want)
		}
	}
	if got := DiskTiers(nil).DiskForRAM(4096, 12345); got != 12345 {
		t.Errorf("empty tiers must return fallback, got %d", got)
	}
}
