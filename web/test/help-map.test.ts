import { describe, it, expect } from "vitest";
import { HELP_BY_SECTION } from "@/lib/helpMap";
import { listDocs } from "@/lib/content";
import { SECTION_IDS } from "@/components/server/ServerSections";

describe("help map", () => {
  it("points every entry at an article that exists", () => {
    const slugs = new Set(listDocs("help").map(d => d.slug));
    for (const [section, slug] of Object.entries(HELP_BY_SECTION)) {
      expect(slug, `section "${section}" has no slug`).toBeTruthy();
      expect(slugs.has(slug as string), `section "${section}" → missing /help/${slug}`).toBe(true);
    }
  });

  // Every mapped section must be a section the server page actually renders —
  // an entry for a section id that does not exist would render no "?" anywhere
  // and nobody would notice. Checked against SECTION_IDS imported from
  // ServerSections.tsx (the same array page.tsx's `ServerSection.id` field is
  // type-checked against), not a hand-copied literal — a stray or renamed key
  // here fails whether or not it happens to match a list someone remembered
  // to update by hand.
  it("only maps section ids the server page renders", () => {
    for (const id of Object.keys(HELP_BY_SECTION)) {
      expect(SECTION_IDS as readonly string[], `"${id}" is not a section on the server page`).toContain(id);
    }
  });

  // Every section on the server page must offer a "?" — a section without one
  // is a dead end for the reader standing exactly where the question arises.
  //
  // This must be checked against SECTION_IDS (imported from
  // ServerSections.tsx), never a literal re-typed here: a hand-copied list
  // cannot fail in the one direction this test exists for. SECTION_IDS is
  // the same array page.tsx's `ServerSection.id` field is type-checked
  // against (ServerSections.tsx), so growing it is the only way a new
  // section id can exist at all, and growing it is what this test actually
  // reacts to — this test's own failure is what makes a 13th section with
  // no map entry impossible to ship, not just a symptom caught after the fact.
  //
  // What this test does NOT need to check anymore: whether the "?" actually
  // renders on the real page. Until the whole-branch review on this branch,
  // ServerSections took a per-section `helpSlug?: string` prop that page.tsx
  // set by hand on each of the twelve section literals — so a 13th section
  // could add its forced HELP_BY_SECTION entry (this test would pass, tsc
  // would pass) and STILL render no link, just by forgetting the one-line
  // `helpSlug: HELP_BY_SECTION.foo` wiring in page.tsx. That prop is gone:
  // ServerSections now derives the slug unconditionally from `s.id` through
  // this same total HELP_BY_SECTION map, so there is no per-section wiring
  // left to forget. This test proves the map is total; the render being
  // unconditional (see ServerSections.tsx and server-sections-help.test.tsx)
  // is what proves that totality actually reaches the page.
  //
  // Earlier history: Task 10's on-disk brief carried a version of this test
  // with a hand-copied SECTION_IDS literal that excluded "network" as a
  // deliberate gap, per Task 8's ruling that no article covered the proxy
  // Network tab. That ruling was superseded in Task 9 (commit f0e5da1f):
  // server-networks.md was written for exactly that tab and helpMap.ts was
  // updated to `network: "server-networks"` — see that file's own header
  // comment and the Task 9 report.
  it("covers every section id the server page renders", () => {
    for (const id of SECTION_IDS) {
      expect(HELP_BY_SECTION[id], `section "${id}" has no help slug`).toBeTruthy();
    }
  });
});
