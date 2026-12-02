import { describe, it, expect } from "vitest";
import { shouldShowEmpty, isLowBalance, LOW_BALANCE_MICROS, LOW_BALANCE_USD, forecastDaysLeft, forecastLine, freeHoursLine, spendCapLine } from "@/lib/walletUtils";

describe("shouldShowEmpty", () => {
  it("returns true for zero balance with no ledger entries (brand-new user)", () => {
    expect(shouldShowEmpty(0, 0)).toBe(true);
  });

  it("returns false for zero balance when there ARE ledger entries (spent down)", () => {
    expect(shouldShowEmpty(0, 3)).toBe(false);
  });

  it("returns false for positive balance with no ledger entries", () => {
    // edge case: shouldn't happen in practice but is not empty
    expect(shouldShowEmpty(1_000_000, 0)).toBe(false);
  });

  it("returns false for positive balance with ledger entries", () => {
    expect(shouldShowEmpty(5_000_000, 5)).toBe(false);
  });
});

describe("isLowBalance", () => {
  it("LOW_BALANCE_USD constant is $5", () => {
    expect(LOW_BALANCE_USD).toBe(5);
  });

  it("LOW_BALANCE_MICROS is 5 million (=$5)", () => {
    expect(LOW_BALANCE_MICROS).toBe(5_000_000);
  });

  it("returns true for zero balance", () => {
    expect(isLowBalance(0)).toBe(true);
  });

  it("returns true for balance just below threshold ($4.99)", () => {
    expect(isLowBalance(4_990_000)).toBe(true);
  });

  it("returns false for balance exactly at threshold ($5.00)", () => {
    expect(isLowBalance(5_000_000)).toBe(false);
  });

  it("returns false for balance above threshold ($10.00)", () => {
    expect(isLowBalance(10_000_000)).toBe(false);
  });
});

describe("forecastDaysLeft", () => {
  it("returns null below 3 active days (honest empty-state)", () => {
    expect(forecastDaysLeft(5_000_000, 700_000, 2)).toBeNull();
  });
  it("returns null on zero burn", () => {
    expect(forecastDaysLeft(5_000_000, 0, 7)).toBeNull();
  });
  it("computes days from real 7-day burn", () => {
    // $5 balance, $0.70/7days = $0.10/day -> 50 days
    expect(forecastDaysLeft(5_000_000, 700_000, 5)).toBeCloseTo(50, 5);
  });
});

describe("forecastLine", () => {
  it("zero balance with rich metering history -> honest zero-balance cause, not thin-data", () => {
    expect(forecastLine(0, { weeklyBurnMicros: 700_000, activeDays: 7 })).toBe(
      "Balance is $0. Top up to see a usage forecast.",
    );
  });

  it("thin data (< 3 active days) with positive balance -> thin-data empty-state", () => {
    expect(forecastLine(5_000_000, { weeklyBurnMicros: 700_000, activeDays: 2 })).toBe(
      "Usage forecast appears after 3+ days of metering.",
    );
  });

  it("null forecast (network fail) with positive balance -> thin-data empty-state", () => {
    expect(forecastLine(5_000_000, null)).toBe(
      "Usage forecast appears after 3+ days of metering.",
    );
  });

  it("healthy forecast -> ~50 days", () => {
    expect(forecastLine(5_000_000, { weeklyBurnMicros: 700_000, activeDays: 5 })).toContain(
      "~50 days",
    );
  });

  it("singular day -> ~1 day, not ~1 days", () => {
    const line = forecastLine(100_000, { weeklyBurnMicros: 700_000, activeDays: 5 });
    expect(line).toContain("~1 day");
    expect(line).not.toContain("1 days");
  });

  it("sub-day (< 1 day left) -> Less than a day", () => {
    expect(forecastLine(50_000, { weeklyBurnMicros: 700_000, activeDays: 5 })).toBe(
      "Less than a day left at your last-7-days usage.",
    );
  });
});

describe("freeHoursLine", () => {
  it("0 used -> full grant hours remaining", () => {
    expect(freeHoursLine(0, 72_000)).toBe("20 of 20 free hours left this month");
  });

  it("partial usage -> floors both remaining and total", () => {
    // 5h used of a 20h grant -> 15h remaining
    expect(freeHoursLine(5 * 3600, 72_000)).toBe("15 of 20 free hours left this month");
  });

  it("just-under exhausted (1 second remaining) -> sub-hour message, not '0 of 20'", () => {
    expect(freeHoursLine(72_000 - 1, 72_000)).toBe("Less than an hour of free hours left this month");
  });

  it("sub-hour with real minutes remaining (30 min left) -> sub-hour message", () => {
    expect(freeHoursLine(72_000 - 1800, 72_000)).toBe("Less than an hour of free hours left this month");
  });

  it("exhausted (used == grant) -> used-up message, mentions the 1st reset", () => {
    expect(freeHoursLine(72_000, 72_000)).toBe("Free hours used up. They reset on the 1st.");
  });

  it("exhausted (used > grant, defensive) -> used-up message", () => {
    expect(freeHoursLine(80_000, 72_000)).toBe("Free hours used up. They reset on the 1st.");
  });
});

describe("spendCapLine", () => {
  it("zero spend of a set cap", () => {
    expect(spendCapLine(0, 20_000_000)).toBe("$0.00 of $20.00 spent this month");
  });

  it("partial spend, rounds to cents", () => {
    expect(spendCapLine(7_500_000, 20_000_000)).toBe("$7.50 of $20.00 spent this month");
  });

  it("spend exactly at the cap boundary", () => {
    expect(spendCapLine(20_000_000, 20_000_000)).toBe("$20.00 of $20.00 spent this month");
  });

  it("spend over the cap (defensive — a tick can land after the cap gate fires)", () => {
    expect(spendCapLine(20_500_000, 20_000_000)).toBe("$20.50 of $20.00 spent this month");
  });

  it("sub-cent spend keeps microsToUsd's 4-decimal honesty (no false $0.00)", () => {
    expect(spendCapLine(5_000, 20_000_000)).toBe("$0.0050 of $20.00 spent this month");
  });
});
