import { describe, it, expect } from "vitest";
import { readFileSync, existsSync } from "node:fs";
import { resolve } from "node:path";

// The EMERALD promo (30 % off with The Daily Emerald) is withdrawn from the site
// (founder, 2026-11-09): every account is free until December 1 instead, so a
// 30 % code would be a worse offer than the one already applied. The strip
// that advertised it must not come back on any surface it used to sit on.
describe("no EMERALD on the site", () => {
  it("the strip component is gone", () => {
    expect(existsSync(resolve(__dirname, "../components/EmeraldStrip.tsx"))).toBe(false);
  });
  it("the marketing pages, the panel and /signup do not render it", () => {
    for (const f of ["app/(marketing)/layout.tsx", "app/dashboard/layout.tsx", "app/signup/page.tsx"]) {
      const src = readFileSync(resolve(__dirname, "..", f), "utf8");
      expect(src).not.toContain("EmeraldStrip");
      expect(src).not.toContain("EMERALD");
    }
  });
});
