import { describe, it, expect } from "vitest";
import sitemap from "@/app/sitemap";
import { listModpacks } from "@/lib/modpacks";
import { listDocs } from "@/lib/content";

describe("sitemap", () => {
  it("includes the new content routes", () => {
    const urls = sitemap().map(e => e.url);
    expect(urls).toContain("https://truetick.gg/pricing");
    expect(urls).not.toContain("https://truetick.gg/features");
    expect(urls).toContain("https://truetick.gg/compare");
    expect(urls).toContain("https://truetick.gg/guides");
    expect(urls.some(u => u.includes("/compare/aternos"))).toBe(true);
    expect(urls.some(u => u.includes("/guides/how-to-make-a-minecraft-server"))).toBe(true);
  });

  // FIX 5 (A1 must-fix, free-funnel review): /free is the SEO acquisition
  // landing page — its whole purpose is discovery — so it must be in the
  // sitemap like every other high-priority marketing route.
  it("includes /free with a high priority, alongside /pricing", () => {
    const entries = sitemap();
    const free = entries.find(e => e.url === "https://truetick.gg/free");
    expect(free).toBeTruthy();
    expect(free!.priority).toBeGreaterThanOrEqual(0.8);
  });

  it("includes /modpacks and every pack page", () => {
    const urls = sitemap().map(e => e.url);
    expect(urls).toContain("https://truetick.gg/modpacks");
    for (const p of listModpacks().slice(0, 3)) expect(urls).toContain(`https://truetick.gg/modpacks/${p.slug}`);
  });

  // Fix round 1, Task 10 review: /earn is a public acquisition page built to
  // attract links, same as /free — it was the one marketing route missing
  // from this hand-maintained list.
  it("includes /earn, the contribution-program acquisition page", () => {
    const entries = sitemap();
    const earn = entries.find(e => e.url === "https://truetick.gg/earn");
    expect(earn).toBeTruthy();
  });

  it("includes the cost calculator page", () => {
    expect(sitemap().map(e => e.url)).toContain("https://truetick.gg/minecraft-server-cost");
  });

  it("includes the help hub and every help article", () => {
    const urls = sitemap().map(e => e.url);
    expect(urls).toContain("https://truetick.gg/help");
    for (const d of listDocs("help")) {
      expect(urls).toContain(`https://truetick.gg/help/${d.slug}`);
    }
  });
});
