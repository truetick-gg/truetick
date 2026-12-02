package lifecycle

import "testing"

func TestCPUTiersForRAM(t *testing.T) {
	tiers := CPUTiers{ // intentionally unsorted to prove sorting/independence
		{RamMB: 8192, CPUs: 1.0},
		{RamMB: 2048, CPUs: 0.5},
		{RamMB: 4096, CPUs: 1.0},
		{RamMB: 16384, CPUs: 2.0},
		{RamMB: 24576, CPUs: 3.0},
		{RamMB: 32768, CPUs: 4.0},
	}.Sorted()
	const fb = 1.0
	cases := []struct {
		ram  int
		want float64
	}{
		{2048, 0.5},  // exact tier
		{4096, 1.0},  // exact tier
		{8192, 1.0},  // exact tier (plateau)
		{16384, 2.0}, // exact tier
		{1024, 0.5},  // below smallest → round up to 2GB tier
		{3072, 1.0},  // between 2GB and 4GB → round up to 4GB tier
		{6144, 1.0},  // between 4GB and 8GB → round up to 8GB tier
		{18432, 3.0}, // between 16GB and 24GB → round up to 24GB tier
		{24576, 3.0}, // exact
		{30720, 4.0}, // between 24GB and 32GB → round up to 32GB tier
		{32768, 4.0}, // exact top tier
		{40960, 4.0}, // above largest → top tier (> fallback)
	}
	for _, c := range cases {
		if got := tiers.CPUsForRAM(c.ram, fb); got != c.want {
			t.Errorf("CPUsForRAM(%d)=%v want %v", c.ram, got, c.want)
		}
	}
}

func TestCPUTiersNilUsesFallback(t *testing.T) {
	var tiers CPUTiers // nil
	if got := tiers.CPUsForRAM(2048, 1.0); got != 1.0 {
		t.Errorf("nil table: got %v want fallback 1.0", got)
	}
}

func TestCPUTiersAboveTopBelowFallback(t *testing.T) {
	// over-top returns max(topTier, fallback): top=0.5, fallback=1.0 → 1.0
	tiers := CPUTiers{{RamMB: 2048, CPUs: 0.5}}.Sorted()
	if got := tiers.CPUsForRAM(9999, 1.0); got != 1.0 {
		t.Errorf("over-top: got %v want 1.0", got)
	}
}

func TestBurstForRAMUsesColumnWhenPresent(t *testing.T) {
	tiers := CPUTiers{{RamMB: 4096, CPUs: 0.5, Burst: 2.0}, {RamMB: 8192, CPUs: 1.0}}.Sorted()
	if got := tiers.BurstForRAM(4096, 0.5, 2.0); got != 2.0 {
		t.Fatalf("burst column: got %v want 2.0", got)
	}
	// 8 GB tier has no column → baseline × factor (today's behaviour).
	if got := tiers.BurstForRAM(8192, 1.0, 2.0); got != 2.0 {
		t.Fatalf("factor fallback: got %v want 2.0", got)
	}
	// factor 0 and no column → 0 (model B off for that tier).
	if got := tiers.BurstForRAM(8192, 1.0, 0); got != 0 {
		t.Fatalf("off: got %v want 0", got)
	}
	// RAM above every tier: no column → factor fallback on the caller's baseline.
	if got := tiers.BurstForRAM(65536, 4.0, 2.0); got != 8.0 {
		t.Fatalf("above top: got %v want 8.0", got)
	}
}

func TestBurstForRAMAboveTopTier(t *testing.T) {
	// RAM above every tier mirrors CPUsForRAM's over-top clause: the top
	// tier's Burst column wins even when factor is 0 (the table alone arms
	// model B for a server larger than the table).
	withColumn := CPUTiers{{RamMB: 4096, CPUs: 0.5, Burst: 2.0}, {RamMB: 8192, CPUs: 1.0, Burst: 3.0}}.Sorted()
	if got := withColumn.BurstForRAM(65536, 4.0, 0); got != 3.0 {
		t.Errorf("above top with column: got %v want 3.0 (top tier Burst)", got)
	}
	// Top tier without a column → baseline × factor, as before.
	noColumn := CPUTiers{{RamMB: 4096, CPUs: 0.5, Burst: 2.0}, {RamMB: 8192, CPUs: 1.0}}.Sorted()
	if got := noColumn.BurstForRAM(65536, 4.0, 2.0); got != 8.0 {
		t.Errorf("above top without column: got %v want 8.0 (baseline x factor)", got)
	}
}
