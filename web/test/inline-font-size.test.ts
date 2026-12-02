import { describe, it, expect } from "vitest";
import { readFileSync, readdirSync } from "fs";
import { join } from "path";

// UI/UX audit 2026-09-23, wave 4 (design system): type sizes lived as ~530
// inline `fontSize:` literals, so the scale drifted component by component.
// The 11–14px panel sizes are now tokens (--fs-2xs/xs/sm/md, tokens.css) with
// .fs-* classes (utilities.css). This ratchet only lets the inline count go
// down: a new inline size fails here — use a .fs-* class instead. Converting
// more fails it too until you lower BASELINE to the new count in the same
// commit, so the bar follows the code down and never loosens.
//
// The remaining inline sizes are mostly in files a help/landing screenshot
// depicts (content/*/_shots.json): converting them needs a retake, so they
// move with the next change that retakes those shots anyway.
//
// Cascade caveat: utilities is the last @layer, so a .fs-* class beats every
// LAYERED rule the way an inline style did — but not unlayered CSS. Every rule
// in app/styles/*.css is layered (test/css-layers.test.ts); the *.module.css
// files are not, so on an element that also carries a CSS-module class with a
// font-size, the module wins. Keep the inline size there.
const BASELINE = 156;

// `fontSize:`, `fontSize :`, `"fontSize":` and the `{ fontSize }` shorthand.
const INLINE = /\bfontSize\s*:|["']fontSize["']\s*:|[{,]\s*fontSize\s*[,}]/g;

const WEB = join(__dirname, "..");
function tsxFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    if (e.isDirectory()) return tsxFiles(p);
    return e.name.endsWith(".tsx") ? [p] : [];
  });
}

describe("inline fontSize ratchet", () => {
  const files = [...tsxFiles(join(WEB, "app")), ...tsxFiles(join(WEB, "components"))];
  const count = files.reduce((n, f) => n + (readFileSync(f, "utf8").match(INLINE)?.length ?? 0), 0);

  it(`has no more inline fontSize literals than the baseline (${BASELINE})`, () => {
    expect(count, `inline fontSize count ${count} > ${BASELINE}: use a .fs-* class (utilities.css) instead`).toBeLessThanOrEqual(BASELINE);
  });

  it("the baseline follows the count down", () => {
    expect(count, `inline fontSize count dropped to ${count}: lower BASELINE in this test to ${count}`).toBeGreaterThanOrEqual(BASELINE);
  });

  it("the .fs-* classes read the scale tokens", () => {
    const util = readFileSync(join(WEB, "app/styles/utilities.css"), "utf8");
    const tokens = readFileSync(join(WEB, "app/styles/tokens.css"), "utf8");
    for (const [cls, px] of [["2xs", 11], ["xs", 12], ["sm", 13], ["md", 14]] as const) {
      expect(util).toMatch(new RegExp(String.raw`\.fs-${cls}\s*\{\s*font-size:\s*var\(--fs-${cls}\);`));
      expect(tokens).toMatch(new RegExp(String.raw`--fs-${cls}:\s*${px}px;`));
    }
  });
});
