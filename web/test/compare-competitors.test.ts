import { describe, it, expect } from "vitest";
import { getDoc } from "@/lib/content";

// Each new competitor page must: exist with a `competitor`, link to the competitor's
// own site (so a claim is checkable), and carry the "Checked <Month> <Year>" date the guard needs
// (compare-claims.test.ts pins that date to the frontmatter; here we pin the month the page was written).
function check(slug: string, domain: string, checked?: string) {
  const doc = getDoc("compare", slug);
  expect(doc, `content/compare/${slug}.md must exist`).toBeTruthy();
  // Default: the month of frontmatter `checked`. A literal "July 2026" here
  // contradicted compare-sources.test.ts, which fails any page whose sources
  // weren't re-opened in the last 90 days — and re-opening them moves the stamp.
  checked ??= new Date(`${doc!.checked}T00:00:00Z`).toLocaleString("en-US", {
    month: "long",
    year: "numeric",
    timeZone: "UTC",
  });
  expect(doc!.competitor, `${slug}: frontmatter needs competitor`).toBeTruthy();
  // must LINK the competitor's site (an <a href>), not merely mention the domain in prose —
  // the whole point of a compare page is that each claim is checkable at the source.
  expect(doc!.html, `${slug}: body must link ${domain} as a source`).toMatch(
    new RegExp(`href="https?://[^"]*${domain.replace(/\./g, "\\.")}`),
  );
  expect(doc!.html, `${slug}: body must state "Checked ${checked}"`).toMatch(new RegExp(`checked ${checked}`, "i"));
  // No self-labeling on these new money pages (copy-show-dont-tell). Scoped to the pages this branch
  // adds — the older compare pages use "Honestly," as a discourse marker, so a branch-wide guard
  // would false-positive there (backlog: a self-label-intent regex that tolerates the adverb).
  expect(doc!.html, `${slug}: must not self-label as honest/transparent/the only host`).not.toMatch(
    /\b(honest|transparen)\w*|the only host|no other host/i,
  );
}

describe("new competitor compare pages are sourced and dated", () => {
  it("hostinger", () => check("hostinger", "hostinger.com"));
  it("dathost", () => check("dathost", "dathost.com"));
  it("wisehosting", () => check("wisehosting", "wisehosting.com"));
  it("godlike", () => check("godlike", "godlike.host"));
  it("tickhosting", () => check("tickhosting", "tickhosting.com"));
});
