import { describe, it, expect } from "vitest";
import { readFileSync, readdirSync } from "fs";
import { join } from "path";

// Every rule in app/styles/*.css lives inside a declared @layer. An unlayered
// rule beats EVERY layer, utilities included: until 2026-09-26 the tail of
// components.css (.bench-limits, .fm-*, .diag-*) sat after its @layer block
// had closed, so a .fs-* class on those elements silently lost. CSS modules
// (*.module.css) are out of scope — they are unlayered by construction.
const WEB = join(__dirname, "..");
const STYLES = join(WEB, "app/styles");

function topLevelBlocks(css: string): string[] {
  const src = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const out: string[] = [];
  let depth = 0;
  let start = 0;
  for (let i = 0; i < src.length; i++) {
    if (src[i] === "{") {
      if (depth === 0) out.push(src.slice(start, i).trim());
      depth++;
    } else if (src[i] === "}") {
      depth--;
      if (depth === 0) start = i + 1;
    }
  }
  return out;
}

describe("app/styles cascade layers", () => {
  const declared = (readFileSync(join(WEB, "app/globals.css"), "utf8").match(/^@layer ([^;{]+);/m)?.[1] ?? "")
    .split(",").map((s) => s.trim()).filter(Boolean);

  it("declares the layer order once in globals.css", () => {
    expect(declared).toContain("components");
    expect(declared[declared.length - 1]).toBe("utilities");
  });

  for (const file of readdirSync(STYLES).filter((f) => f.endsWith(".css"))) {
    it(`${file}: every top-level block is a declared @layer`, () => {
      const blocks = topLevelBlocks(readFileSync(join(STYLES, file), "utf8"));
      const stray = blocks.filter((b) => !/^@layer\s+[\w-]+$/.test(b));
      expect(stray, `rules outside any @layer in ${file}: ${stray.slice(0, 5).join(" | ")}`).toEqual([]);
      for (const b of blocks) {
        const name = b.replace(/^@layer\s+/, "");
        expect(declared, `${file} uses @layer ${name}, not declared in globals.css`).toContain(name);
      }
    });
  }
});

describe("long reading sits on the page colour", () => {
  it(".blog-prose paints an opaque backdrop over the grid and its twinkle cells", () => {
    const css = readFileSync(join(WEB, "app/styles/landing.css"), "utf8");
    expect(css).toMatch(/^\.blog-prose \{ background: var\(--bg\); margin-inline: -14px; padding-inline: 14px; \}/m);
  });
});
