import { describe, it, expect } from "vitest";
import { listModpacks, getModpack, modpacksFetchedAt } from "@/lib/modpacks";

describe("modpacks loader", () => {
  it("lists the committed dataset (25-30 packs), sorted by downloads", () => {
    const packs = listModpacks();
    expect(packs.length).toBeGreaterThanOrEqual(25);
    expect(packs.length).toBeLessThanOrEqual(30);
    expect(packs[0].downloads).toBeGreaterThanOrEqual(packs[packs.length - 1].downloads);
    expect(packs.every(p => p.slug && p.title && p.modrinthUrl.includes(p.slug))).toBe(true);
  });
  it("getModpack finds by slug and nulls on unknown", () => {
    const first = listModpacks()[0];
    expect(getModpack(first.slug)?.title).toBe(first.title);
    expect(getModpack("definitely-not-a-pack")).toBeNull();
  });
  it("exposes fetchedAt ISO date", () => {
    expect(modpacksFetchedAt()).toMatch(/^\d{4}-\d{2}-\d{2}T/);
  });
});
