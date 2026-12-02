package assistant

import "testing"

// Opus 5.5 prices from the pricing page opened 2026-09-22, µ$ per 1M tokens.
var opus55 = Prices{InputPerMTok: 4_000_000, OutputPerMTok: 20_000_000, CacheWritePerMTok: 5_000_000, CacheReadPerMTok: 200_000}

func TestCostIsExactForWholeMillions(t *testing.T) {
	got := opus55.Cost(Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheWriteTokens: 1_000_000, CacheReadTokens: 1_000_000})
	if want := int64(4_000_000 + 20_000_000 + 5_000_000 + 200_000); got != want {
		t.Fatalf("cost = %d, want %d", got, want)
	}
}

// One cache-read token costs 0.2 µ$; we never round a charge down to zero —
// under-counting our own spend is the lie this ledger exists to prevent.
func TestCostRoundsUpNeverDown(t *testing.T) {
	if got := opus55.Cost(Usage{CacheReadTokens: 1}); got != 1 {
		t.Fatalf("cost of one cache-read token = %d, want 1 (rounded up)", got)
	}
	if got := opus55.Cost(Usage{}); got != 0 {
		t.Fatalf("empty usage = %d, want 0", got)
	}
}

func TestBudgetClampsShareOfConsumption(t *testing.T) {
	b := BudgetPolicy{CoefBps: 500, MinMicros: 500_000, MaxMicros: 5_000_000, FreeMicros: 200_000}
	cases := []struct {
		name        string
		consumption int64
		freeOnly    bool
		want        int64
	}{
		{"new paid account gets the floor", 0, false, 500_000},
		{"5% of $40", 40_000_000, false, 2_000_000},
		{"cap at $5", 400_000_000, false, 5_000_000},
		{"free-only account gets the free budget", 0, true, 200_000},
	}
	for _, c := range cases {
		if got := b.MonthBudget(c.consumption, c.freeOnly); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}
