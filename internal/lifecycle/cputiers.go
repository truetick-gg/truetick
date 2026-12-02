package lifecycle

import "sort"

// CPUTier maps a RAM ceiling (MB) to the guaranteed cpu BASELINE for servers
// up to that size (CPUs — the name is historical; admission sums it, the
// container gets it as cpu.weight ∝ CPUs) and, optionally, the burst CAP the
// container may reach while its neighbours are idle (Burst; 0 = no column,
// caller derives baseline × burstFactor). Model B, spec 2026-09-09 §3.1.
type CPUTier struct {
	RamMB int
	CPUs  float64
	Burst float64
}

// CPUTiers is a tier table. It MUST be sorted ascending by RamMB (use Sorted()).
// The zero value (nil) is valid and maps every server to the fallback.
type CPUTiers []CPUTier

// Sorted returns a copy sorted ascending by RamMB, as CPUsForRAM requires.
func (t CPUTiers) Sorted() CPUTiers {
	out := append(CPUTiers(nil), t...)
	sort.Slice(out, func(i, j int) bool { return out[i].RamMB < out[j].RamMB })
	return out
}

// CPUsForRAM returns the guaranteed cpus for a server of ramMB. Lookup is
// conservative round-up: the first tier whose RamMB >= ramMB. A server larger
// than every tier gets max(topTier, fallback); an empty table → fallback.
func (t CPUTiers) CPUsForRAM(ramMB int, fallback float64) float64 {
	for _, tier := range t { // assumes ascending RamMB
		if ramMB <= tier.RamMB {
			return tier.CPUs
		}
	}
	if n := len(t); n > 0 && t[n-1].CPUs > fallback {
		return t[n-1].CPUs
	}
	return fallback
}

// BurstForRAM returns the burst cap for a server of ramMB whose baseline the
// caller already resolved (CPUsForRAM): the matching tier's Burst column when
// it carries one, otherwise baseline×factor — which is today's behaviour, and
// 0 (model B off) when factor is 0. Lookup mirrors CPUsForRAM (first tier with
// RamMB >= ramMB), including over the top: a server larger than every tier
// takes the top tier's Burst column when it carries one, else baseline×factor.
func (t CPUTiers) BurstForRAM(ramMB int, baseline, factor float64) float64 {
	for _, tier := range t { // assumes ascending RamMB
		if ramMB <= tier.RamMB {
			if tier.Burst > 0 {
				return tier.Burst
			}
			return baseline * factor
		}
	}
	if n := len(t); n > 0 && t[n-1].Burst > 0 {
		return t[n-1].Burst
	}
	return baseline * factor
}
