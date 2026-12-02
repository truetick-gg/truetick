import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";

// FIX 4 (A1 must-fix, free-funnel review): freeJsonLd() used to hardcode "20
// active hours" / "2 GB" in its description strings instead of interpolating
// FREE_GRANT_HOURS/FREE_RAM_GB — both of which lib/jsonld.ts already imports
// for the shared OFFERS list. A hardcoded value would silently drift from the
// real operator-configured grant the moment FreeGrantHours (or the RAM pin)
// changes. This test proves interpolation, not just that the CURRENT numbers
// (20/2) happen to appear — by swapping the constants via vi.doMock and
// checking the description follows.
describe("freeJsonLd — interpolates the real grant constants (not hardcoded)", () => {
  beforeEach(() => {
    vi.resetModules();
  });
  afterEach(() => {
    vi.doUnmock("@/lib/pricing");
    vi.resetModules();
  });

  it("description reflects FREE_GRANT_HOURS/FREE_RAM_GB even when they differ from today's 20/2", async () => {
    vi.doMock("@/lib/pricing", async (importOriginal) => {
      const actual = await importOriginal<typeof import("@/lib/pricing")>();
      return { ...actual, FREE_GRANT_HOURS: 42, FREE_RAM_GB: 7 };
    });
    const { freeJsonLd } = await import("@/lib/jsonld");
    const json = JSON.stringify(freeJsonLd());
    expect(json).toContain("42 active hours");
    expect(json).toContain("7 GB RAM");
    // The old hardcoded numbers must NOT survive once the constants change —
    // that's the whole point of interpolating instead of hardcoding.
    expect(json).not.toContain("20 active hours");
    expect(json).not.toContain("2 GB RAM");
  });

  it("with the real (unmocked) constants, the description matches the live 20h/2GB grant", async () => {
    const { freeJsonLd } = await import("@/lib/jsonld");
    const { FREE_GRANT_HOURS, FREE_RAM_GB } = await import("@/lib/pricing");
    const json = JSON.stringify(freeJsonLd());
    expect(json).toContain(`${FREE_GRANT_HOURS} active hours`);
    expect(json).toContain(`${FREE_RAM_GB} GB RAM`);
    // Honesty (rule 5): still no fabricated rating/uptime on the free Offer.
    expect(json).not.toMatch(/aggregateRating|ratingValue/i);
  });
});
