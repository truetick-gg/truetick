package lifecycle

import "sort"

// DiskTier maps a RAM ceiling (MB) to the disk-quota (MB) for servers up to that
// size. DiskTiers scales the per-server /data cap with the tier the customer
// bought instead of a flat global cap (revises ADR-0020 §3).
type DiskTier struct {
	RamMB  int
	DiskMB int64
}

// DiskTiers is a tier table. It MUST be sorted ascending by RamMB (use Sorted()).
// The zero value (nil) is valid and maps every server to the fallback.
type DiskTiers []DiskTier

// Sorted returns a copy sorted ascending by RamMB, as DiskForRAM requires.
func (t DiskTiers) Sorted() DiskTiers {
	out := append(DiskTiers(nil), t...)
	sort.Slice(out, func(i, j int) bool { return out[i].RamMB < out[j].RamMB })
	return out
}

// DiskForRAM returns the disk cap (MB) for a server of ramMB. Lookup is the same
// conservative round-up as CPUsForRAM: the first tier whose RamMB >= ramMB. A
// server larger than every tier gets max(topTier, fallback); an empty table →
// fallback.
func (t DiskTiers) DiskForRAM(ramMB int, fallback int64) int64 {
	for _, tier := range t { // assumes ascending RamMB
		if ramMB <= tier.RamMB {
			return tier.DiskMB
		}
	}
	if n := len(t); n > 0 && t[n-1].DiskMB > fallback {
		return t[n-1].DiskMB
	}
	return fallback
}
