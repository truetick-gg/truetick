import { describe, it, expect } from "vitest";
import fs from "fs";
import path from "path";
import { listDocs, type Collection } from "@/lib/content";
import { listPosts } from "@/lib/blog";
import { listCorePages } from "@/lib/cores";

// Measured on production 2026-08-12: 41 of 62 titles exceeded 60 characters and
// 30 descriptions were under 120 while 14 were over 160 — so the SERP either cut
// them or Google rewrote them. Fixed in the same pass; this pins it.
//
// The check exists because the failure is invisible: nothing errors, nothing
// looks wrong in the browser, and the page just quietly under-performs. While
// writing the fix I twice shipped a description at 161-168 chars without
// noticing, which is the argument for a test rather than for being careful.
const TITLE_TEMPLATE_SUFFIX = " — TrueTick".length; // app/layout.tsx metadata template
const TITLE_MAX = 60;
const DESC_MIN = 120;
const DESC_MAX = 160;

// Pack titles come from Modrinth and a few are long enough that "<name> Server
// Hosting — TrueTick" cannot fit 60 without mangling the pack name — which is the
// exact term people search. Those are excluded deliberately, not silently: the
// modpack-seo test pins their own, looser bound.
type Row = { id: string; title: string; description: string };

function contentRows(c: Collection): Row[] {
  return listDocs(c).map(d => ({
    id: `${c}/${d.slug}`,
    title: d.metaTitle ?? d.title,
    description: d.description,
  }));
}

const ROWS: Row[] = [
  ...contentRows("guides"),
  ...contentRows("compare"),
  // Help was left out until 2026-09-24, and five of its descriptions had drifted
  // to 174–233 chars (measured on prod) — the same invisible failure as above.
  ...contentRows("help"),
  ...listPosts().map(p => ({ id: `blog/${p.slug}`, title: p.metaTitle ?? p.title, description: p.description })),
  ...listCorePages().map(c => ({ id: `cores/${c.slug}`, title: c.metaTitle, description: c.description })),
];

describe("SERP snippet lengths", () => {
  it("covers every content document", () => {
    expect(ROWS.length).toBeGreaterThanOrEqual(17);
    // Guard against a loader returning empty objects, which would pass vacuously.
    expect(ROWS.every(r => r.title.length > 0 && r.description.length > 0)).toBe(true);
  });

  it("no title overflows the SERP once the brand template is appended", () => {
    const over = ROWS
      .map(r => ({ id: r.id, len: r.title.length + TITLE_TEMPLATE_SUFFIX }))
      .filter(x => x.len > TITLE_MAX);
    expect(over, `add or shorten metaTitle (budget: ${TITLE_MAX - TITLE_TEMPLATE_SUFFIX} chars)`).toEqual([]);
  });

  it("every description sits inside the snippet window", () => {
    const bad = ROWS
      .map(r => ({ id: r.id, len: r.description.length }))
      .filter(x => x.len < DESC_MIN || x.len > DESC_MAX);
    expect(bad, `descriptions must be ${DESC_MIN}–${DESC_MAX} chars`).toEqual([]);
  });

  it("the sitemap and the guides collection agree on the OOM guide", () => {
    // The phase-0 troubleshooting probe must actually be in the collection that
    // feeds the sitemap; a probe nobody can find measures nothing.
    const slugs = listDocs("guides").map(d => d.slug);
    expect(slugs).toContain("minecraft-server-out-of-memory");
    expect(fs.existsSync(path.join(process.cwd(), "content", "guides", "minecraft-server-out-of-memory.md"))).toBe(true);
  });
});
