import { describe, it, expect } from "vitest";
import { readFileSync } from "fs";
import { join } from "path";

// UI/UX audit 2026-09-23 (wave 2): on phones the fixed Support button
// (SupportWidget.module.css: right 18px, bottom 18px, 48px, z-index 190) sat on
// top of the right end of the two full-width sticky bars pinned to the bottom —
// Settings' save bar (≤600px) and Guided create's result card with "Craft
// server" (≤640px) — i.e. on top of Save and Craft. Both bars now keep their
// content clear of the button's corner on narrow screens.
describe("Support button clearance on narrow screens", () => {
  const css = readFileSync(join(__dirname, "..", "app/styles/components.css"), "utf8");
  const fab = readFileSync(join(__dirname, "..", "components/SupportWidget.module.css"), "utf8");

  it("the button is still where the clearance assumes (right 18px, 48px wide)", () => {
    expect(fab).toMatch(/right:\s*18px/);
    expect(fab).toMatch(/width:\s*48px/);
  });

  it("the save bar and the craft result reserve the button's corner at ≤640px", () => {
    const block = css.match(/@media \(max-width: 640px\) \{[^}]*\.savebar[^}]*\.craft-result[^}]*padding-right:\s*(\d+)px/);
    expect(block, "missing ≤640px padding-right rule for .savebar and .craft-result").toBeTruthy();
    expect(Number(block![1])).toBeGreaterThanOrEqual(18 + 48 + 8);
  });
});
