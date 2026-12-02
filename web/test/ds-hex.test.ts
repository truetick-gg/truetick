import fs from "fs";
import path from "path";
import { describe, it, expect } from "vitest";

// DS invariant: token colors only — raw hex lives exclusively in tokens.css.
// (rgba() shadows are allowed; the scan targets #hex literals.)
const HEX = /#[0-9a-fA-F]{3,8}\b/g;

const FILES = [
  "app/styles/landing.css",
  "app/(marketing)/page.tsx",
  "components/landing/Calculator.tsx",
];

// The list above named three files, and the drift went everywhere it did not
// look: the admin panel carried its own red (#e5484d) and amber (#f5a623) —
// close enough to --bad/--warn to read as a mistake, far enough to show three
// different reds on one screen — plus a #0a100c that was --well spelled out.
// A hardcoded file list draws the boundary at "where someone looked once",
// not at "where the rule has to hold", so this walks the panel's whole
// component tree instead.
const DIRS = ["components", "app/dashboard"];

// Files that legitimately cannot resolve a CSS variable, with the reason:
//   - the OG/badge renderers run in satori or serve standalone SVG to third
//     parties, both outside any stylesheet that defines the tokens;
//   - the pixel-art SVGs paint literal colors on purpose.
// Anything else in DIRS uses var(--token).
const ALLOW = new Set([
  "components/BrandMark.tsx",
  "components/icons/custom.tsx",
]);

const SCANNED = /\.(css|tsx|ts)$/;

function walk(dir: string, out: string[] = []): string[] {
  for (const e of fs.readdirSync(path.join(process.cwd(), dir), { withFileTypes: true })) {
    const rel = `${dir}/${e.name}`;
    if (e.isDirectory()) walk(rel, out);
    else if (SCANNED.test(e.name) && !ALLOW.has(rel)) out.push(rel);
  }
  return out;
}

describe("design-system: no raw hex outside tokens.css", () => {
  for (const rel of FILES) {
    it(`${rel} has no raw hex colors`, () => {
      const src = fs.readFileSync(path.join(process.cwd(), rel), "utf8");
      expect(src.match(HEX) ?? []).toEqual([]);
    });
  }

  for (const dir of DIRS) {
    it(`${dir}/** has no raw hex colors`, () => {
      const offenders: Record<string, string[]> = {};
      for (const rel of walk(dir)) {
        const hits = fs.readFileSync(path.join(process.cwd(), rel), "utf8").match(HEX);
        if (hits) offenders[rel] = hits;
      }
      expect(offenders).toEqual({});
    });
  }

  // The allowlist is the part that rots: a file that stops painting literal
  // colors, or gets deleted, should not keep a standing exemption nobody
  // rechecks. Each entry has to still exist and still contain hex to earn it.
  it("every allowlisted file still needs its exemption", () => {
    for (const rel of ALLOW) {
      const src = fs.readFileSync(path.join(process.cwd(), rel), "utf8");
      expect(src.match(HEX), `${rel} no longer has raw hex — drop it from ALLOW`).toBeTruthy();
    }
  });
});
