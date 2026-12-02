import { describe, it, expect } from "vitest";
import fs from "fs";
import path from "path";

// Guard for a defect measured on production 2026-08-12: 61 of the 62 sitemap
// URLs shipped with NO og:image, so every share on Discord/Reddit/HN/X unfurled
// as naked text. The cause was silent — Next drops the root file-convention card
// for any page that exports its own `openGraph` (see the comment in lib/og.ts) —
// so nothing failed, nothing warned, and it survived two prior SEO audits.
//
// This test reads the page sources, the same way claims-sentinel does, because
// the failure mode is a page forgetting to opt in rather than a wrong value.
const MARKETING = path.join(process.cwd(), "app", "(marketing)");

function pageFiles(dir: string, out: string[] = []): string[] {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) pageFiles(p, out);
    else if (e.name === "page.tsx") out.push(p);
  }
  return out;
}

describe("open graph image coverage", () => {
  const pages = pageFiles(MARKETING);

  it("finds the marketing pages", () => {
    // Sanity floor: if the glob silently matched nothing, every assertion below
    // would vacuously pass.
    expect(pages.length).toBeGreaterThanOrEqual(15);
  });

  it("every page that declares openGraph ships an image with it", () => {
    const offenders: string[] = [];
    for (const file of pages) {
      const src = fs.readFileSync(file, "utf8");
      if (!/openGraph\s*:/.test(src)) continue; // inherits the root card untouched
      const wrapped = /openGraph\s*:\s*og\(/.test(src);
      const explicit = /openGraph\s*:\s*\{[\s\S]*?\bimages\s*:/.test(src);
      // A sibling opengraph-image.tsx supplies the card for this segment, and the
      // page must then NOT declare `images` or it would win over the file.
      const ownCard = fs.existsSync(path.join(path.dirname(file), "opengraph-image.tsx"));
      if (!wrapped && !explicit && !ownCard) offenders.push(path.relative(MARKETING, file));
    }
    expect(offenders, "wrap openGraph in og() from @/lib/og, or add an opengraph-image.tsx to the segment").toEqual([]);
  });

  it("the four collection segments render a per-doc card", () => {
    for (const seg of ["compare", "guides", "blog", "modpacks"]) {
      const f = path.join(MARKETING, seg, "[slug]", "opengraph-image.tsx");
      expect(fs.existsSync(f), `${seg}/[slug] must have its own OG card`).toBe(true);
      // Those pages must not also declare images, or the file card is discarded.
      const page = fs.readFileSync(path.join(MARKETING, seg, "[slug]", "page.tsx"), "utf8");
      expect(/openGraph[\s\S]{0,400}?\bimages\s*:/.test(page), `${seg}/[slug] page must not set openGraph.images`).toBe(false);
    }
  });

  it("the brand image descriptor matches the route that renders it", async () => {
    const { OG_BRAND_IMAGE } = await import("@/lib/og");
    const route = fs.readFileSync(path.join(process.cwd(), "app", "opengraph-image.tsx"), "utf8");
    const m = /export const size = \{ width: (\d+), height: (\d+) \}/.exec(route);
    expect(m, "app/opengraph-image.tsx must export a literal size").toBeTruthy();
    expect(OG_BRAND_IMAGE.width).toBe(Number(m![1]));
    expect(OG_BRAND_IMAGE.height).toBe(Number(m![2]));
    expect(OG_BRAND_IMAGE.url).toBe("/opengraph-image");
  });
});
