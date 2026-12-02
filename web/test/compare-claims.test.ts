import { describe, it, expect } from "vitest";
import fs from "fs";
import path from "path";
import matter from "gray-matter";
import { RATE_PER_GB_HR, FLAT_PER_GB_MO } from "@/lib/pricing";

const DIR = path.join(process.cwd(), "content", "compare");

export function readCompareDocs() {
  return fs
    .readdirSync(DIR)
    .filter(f => f.endsWith(".md"))
    .map(f => {
      const { data, content } = matter(fs.readFileSync(path.join(DIR, f), "utf8"));
      return { file: f, data: data as Record<string, unknown>, body: content };
    });
}

// Tolerates both live phrasings: "$0.012/active GB-hour" and "$0.012 per active GB-hour".
const HOUR_RATE = /\$(\d+(?:\.\d+)?)\s*(?:\/|\s+per\s+)(?:active\s+)?GB-hour/g;
const FLAT_RATE = /\$(\d+(?:\.\d+)?)\s*(?:\/|\s+per\s+)GB-month/g;

describe("compare docs quote our real rates", () => {
  const docs = readCompareDocs();

  it("has docs to check", () => {
    expect(docs.length).toBeGreaterThanOrEqual(5);
  });

  for (const d of docs) {
    it(`${d.file}: every $/GB-hour equals RATE_PER_GB_HR`, () => {
      const hits = [...d.body.matchAll(HOUR_RATE)].map(m => parseFloat(m[1]));
      // Guard against a vacuous pass: a doc that stopped quoting the rate (or a regex
      // that stopped matching it) must fail loudly, not pass silently.
      expect(hits.length).toBeGreaterThanOrEqual(1);
      for (const v of hits) expect(v).toBe(RATE_PER_GB_HR);
    });

    it(`${d.file}: every $/GB-month equals FLAT_PER_GB_MO`, () => {
      const hits = [...d.body.matchAll(FLAT_RATE)].map(m => parseFloat(m[1]));
      expect(hits.length).toBeGreaterThanOrEqual(1);
      for (const v of hits) expect(v).toBe(FLAT_PER_GB_MO);
    });
  }
});

const MONTHS = "January|February|March|April|May|June|July|August|September|October|November|December";
// Matches "Checked July 2026" / "checked July 2026". Explicit month names so prose like
// "checked in code before it's allowed to start" (bisecthosting.md) can't false-positive.
const BODY_DATE = new RegExp(`checked\\s+(${MONTHS})\\s+(\\d{4})`, "i");

// gray-matter turns unquoted YAML dates into Date objects — mirror lib/content.ts's isoDate().
function iso(v: unknown): string {
  return v instanceof Date ? v.toISOString().slice(0, 10) : String(v);
}

describe("compare docs carry a checked-date that matches their frontmatter", () => {
  for (const d of readCompareDocs()) {
    it(`${d.file}: body's checked-date equals checked ?? updated ?? date`, () => {
      // `checked` is the day the competitor's sources were last re-opened;
      // `updated` moves with any copy edit (DocMeta.checked, lib/content.ts).
      // Pinning the stamp to `updated` forced a copy edit to re-date claims
      // nobody re-opened, or to leave the sitemap's lastModified stale.
      const stamp = iso(d.data.checked ?? d.data.updated ?? d.data.date);
      const expected = new Date(`${stamp}T00:00:00Z`).toLocaleString("en-US", {
        month: "long",
        year: "numeric",
        timeZone: "UTC",
      }); // e.g. "July 2026"

      // matchAll (not match) so a doc that grows a second, stale "Checked <Month> <Year>"
      // can't hide behind the first, correct one.
      const matches = [...d.body.matchAll(new RegExp(BODY_DATE.source, "gi"))];
      expect(matches.length, `${d.file} must state "Checked <Month> <Year>" next to its claims`).toBeGreaterThanOrEqual(1);
      for (const m of matches) {
        expect(`${m[1]} ${m[2]}`, `${d.file} has a stale checked-date: "${m[0]}"`).toBe(expected);
      }
    });
  }
});

describe("compare docs are wired up", () => {
  for (const d of readCompareDocs()) {
    it(`${d.file}: names the competitor in frontmatter`, () => {
      expect(d.data.competitor).toBeTruthy();
    });
  }
});

describe("the exaroton comparison sources its competitor claims", () => {
  const doc = readCompareDocs().find(d => d.file === "exaroton.md");

  it("has a doc for exaroton.md", () => {
    expect(doc).toBeDefined();
  });

  it("links to exaroton's own docs, not just to us", () => {
    const links = [...doc!.body.matchAll(/\]\((https?:\/\/[^)]+)\)/g)].map(m => m[1]);
    const theirs = new Set(links.filter(u => u.includes("exaroton.com")));
    // Distinct sources, not one URL repeated: pricing, allocated-resources,
    // AutoStart, AutoStop, waiting-lobby, homepage.
    expect(theirs.size).toBeGreaterThanOrEqual(5);
  });

  it("sources every competitor cell in the comparison table", () => {
    // Column 2 is the Exaroton column. Every claim we make about them must be
    // checkable from the row it sits in — that's what the intro promises.
    const rows = doc!.body
      .split("\n")
      .filter(l => l.startsWith("|") && !/^\|\s*-+/.test(l) && !/\|\s*Exaroton\s*\|/.test(l));
    expect(rows.length).toBeGreaterThanOrEqual(8);
    for (const row of rows) {
      const theirCell = row.split("|")[2] ?? "";
      expect(theirCell, `unsourced competitor claim: ${theirCell.trim()}`).toMatch(/\]\(https:\/\/[^)]*exaroton\.com/);
    }
  });

  it("does not self-label", () => {
    expect(doc!.body).not.toMatch(/\b(honest|transparen)\w*|the only host|no other host/i);
  });
});
