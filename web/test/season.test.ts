import { describe, expect, it } from "vitest";
import { HALLOWEEN_END_MS, HALLOWEEN_START_MS, SEASON_SCRIPT, seasonAt } from "@/lib/season";

describe("seasonal window", () => {
  it("is open from Oct 31 00:00 UTC up to, not including, Nov 3 00:00 UTC", () => {
    expect(seasonAt(Date.parse("2026-10-30T23:59:59Z"))).toBeNull();
    expect(seasonAt(Date.parse("2026-10-31T00:00:00Z"))).toBe("halloween");
    expect(seasonAt(Date.parse("2026-11-02T23:59:59Z"))).toBe("halloween");
    expect(seasonAt(Date.parse("2026-11-03T00:00:00Z"))).toBeNull();
  });

  // The strip advertises HALLOWEEN26, created with expires_at 2026-11-03 00:00 UTC
  // (GetPromoForUpdate: expires_at > now()):
  // the skin must close the second after the code stops redeeming, not later.
  it("closes exactly when the promo code expires", () => {
    expect(HALLOWEEN_END_MS).toBe(Date.parse("2026-11-03T00:00:00Z"));
  });

  it("the inline head script applies the same window as seasonAt", () => {
    for (const now of [HALLOWEEN_START_MS - 1, HALLOWEEN_START_MS, HALLOWEEN_END_MS - 1, HALLOWEEN_END_MS]) {
      const attrs: Record<string, string> = {};
      const document = { documentElement: { setAttribute: (k: string, v: string) => { attrs[k] = v; } } };
      const DateStub = { now: () => now };
      new Function("document", "Date", SEASON_SCRIPT)(document, DateStub);
      expect(attrs["data-season"] ?? null).toBe(seasonAt(now));
    }
  });
});
