import { describe, it, expect } from "vitest";
import fs from "fs";
import path from "path";
import matter from "gray-matter";
import { RATE_PER_GB_HR } from "@/lib/pricing";
import { getDoc } from "@/lib/content";

// Rule 10 (CLAUDE.md): a claim about a competitor is only as good as the
// competitor's own page it links to, and only as fresh as the day somebody
// opened that page. The 2026-09-22 review (hon-03, ext-06) found four compare
// pages with no source link at all — one of them contradicted by the
// competitor's own homepage (Apex publishes "4 Dedicated vCores"; we said "not
// publicly specified") — and two more gone stale against the pages they cite.
// /compare/exaroton had already lived 15 days with three false claims taken
// from summaries instead of sources (2026-07-16). This file makes both halves
// mechanical: every competitor cell links the competitor's own site, and a
// page nobody has re-checked in 90 days turns this suite red.

const DIR = path.join(process.cwd(), "content", "compare");
const MAX_AGE_DAYS = 90;
// The 90-day age rule runs weekly in .github/workflows/content-freshness.yml
// (COMPARE_FRESHNESS=1), not in every CI run: CI gates Deploy, and a failure
// driven only by the calendar would stop every unrelated release on the day a
// page ages out (2026-10-17 for the pages checked 2026-07-18). Every run still
// requires a real checked date that is not in the future.
const ENFORCE_AGE = process.env.COMPARE_FRESHNESS === "1";
const DAY_MS = 24 * 60 * 60 * 1000;

type CompareDoc = { file: string; data: Record<string, unknown>; body: string };

function readDocs(): CompareDoc[] {
  return fs
    .readdirSync(DIR)
    .filter(f => f.endsWith(".md"))
    .map(f => {
      const { data, content } = matter(fs.readFileSync(path.join(DIR, f), "utf8"));
      return { file: f, data: data as Record<string, unknown>, body: content };
    });
}

// gray-matter turns unquoted YAML dates into Date objects — mirror lib/content.ts.
function iso(v: unknown): string {
  return v instanceof Date ? v.toISOString().slice(0, 10) : String(v ?? "");
}

function cells(line: string): string[] {
  return line.trim().replace(/^\|/, "").replace(/\|$/, "").split("|").map(c => c.trim());
}

// Every markdown table in the body: a header line, a |---| separator, then rows.
function tables(body: string): { header: string[]; rows: string[][] }[] {
  const lines = body.split("\n");
  const out: { header: string[]; rows: string[][] }[] = [];
  for (let i = 0; i + 1 < lines.length; i++) {
    if (!lines[i].startsWith("|") || !/^\|\s*:?-{3,}/.test(lines[i + 1])) continue;
    const rows: string[][] = [];
    let j = i + 2;
    for (; j < lines.length && lines[j].startsWith("|"); j++) rows.push(cells(lines[j]));
    out.push({ header: cells(lines[i]), rows });
    i = j - 1;
  }
  return out;
}

function links(md: string): string[] {
  return [...md.matchAll(/\]\(([^)\s]+)\)/g)].map(m => m[1]);
}

function isFirstParty(url: string, domains: string[]): boolean {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return false; // relative link = one of our own pages, never a source for THEIR claim
  }
  const host = u.hostname.toLowerCase();
  return u.protocol === "https:" && domains.some(d => host === d || host.endsWith(`.${d}`));
}

const docs = readDocs();

describe("compare pages source every competitor claim in the table", () => {
  it("finds the compare pages — an empty walk would pass everything below", () => {
    expect(docs.length).toBeGreaterThanOrEqual(5);
  });

  for (const d of docs) {
    it(`${d.file}: names the competitor's own domains in sourceDomains`, () => {
      const domains = d.data.sourceDomains;
      expect(Array.isArray(domains) && domains.length > 0, `${d.file} needs sourceDomains: [their-site.tld]`).toBe(true);
      for (const dom of domains as unknown[]) {
        // bare registrable domain — a scheme or path here would silently match nothing
        expect(String(dom)).toMatch(/^[a-z0-9-]+(\.[a-z0-9-]+)+$/);
      }
    });

    it(`${d.file}: every competitor cell links the competitor's own site`, () => {
      const domains = ((d.data.sourceDomains as unknown[]) ?? []).map(String);
      const competitor = String(d.data.competitor ?? "").toLowerCase();
      const table = tables(d.body).find(t => t.header.some(h => h.toLowerCase() === competitor));
      expect(table, `${d.file}: no table with a "${d.data.competitor}" column`).toBeDefined();
      const col = table!.header.findIndex(h => h.toLowerCase() === competitor);
      expect(table!.rows.length).toBeGreaterThanOrEqual(3);
      for (const row of table!.rows) {
        const cell = row[col] ?? "";
        const ls = links(cell);
        expect(ls.length, `${d.file}: unsourced competitor claim in "${row[0]}": ${cell}`).toBeGreaterThanOrEqual(1);
        for (const l of ls) {
          expect(isFirstParty(l, domains), `${d.file}: "${row[0]}" cites ${l}, which is not ${domains.join(" / ")}`).toBe(true);
        }
      }
    });
  }
});

describe("compare pages carry a real checked date (age: weekly, content-freshness.yml)", () => {
  for (const d of docs) {
    it(`${d.file}: checked is a real date${ENFORCE_AGE ? ` within the last ${MAX_AGE_DAYS} days` : ""}`, () => {
      const checked = iso(d.data.checked);
      expect(checked, `${d.file}: frontmatter needs checked: YYYY-MM-DD`).toMatch(/^\d{4}-\d{2}-\d{2}$/);
      const at = Date.parse(`${checked}T00:00:00Z`);
      expect(Number.isNaN(at)).toBe(false);
      // A day of slack for time zones: a check made this morning in Kyiv is
      // still "yesterday" in UTC.
      expect(at, `${d.file}: checked ${checked} is in the future`).toBeLessThanOrEqual(Date.now() + DAY_MS);
      if (!ENFORCE_AGE) return;
      const ageDays = Math.floor((Date.now() - at) / DAY_MS);
      expect(
        ageDays,
        `${d.file}: competitor claims last checked ${checked} (${ageDays} days ago). Re-open every source it links, ` +
          `fix what changed, then move checked (and the body's "Checked <Month> <Year>") to the day you did it`,
      ).toBeLessThanOrEqual(MAX_AGE_DAYS);
    });

    it(`${d.file}: the body's "Checked <Month> <Year>" is the checked month`, () => {
      const expected = new Date(`${iso(d.data.checked)}T00:00:00Z`).toLocaleString("en-US", {
        month: "long",
        year: "numeric",
        timeZone: "UTC",
      });
      const stamps = [...d.body.matchAll(/checked\s+(January|February|March|April|May|June|July|August|September|October|November|December)\s+(\d{4})/gi)];
      expect(stamps.length, `${d.file} must say "Checked <Month> <Year>" next to its claims`).toBeGreaterThanOrEqual(1);
      for (const m of stamps) expect(`${m[1]} ${m[2]}`, `${d.file}: "${m[0]}"`).toBe(expected);
    });

    it(`${d.file}: lib/content exposes checked, so the page can print it`, () => {
      const slug = String(d.data.slug ?? d.file.replace(/\.md$/, ""));
      expect(getDoc("compare", slug)?.checked).toBe(iso(d.data.checked));
    });
  }
});

// Our own side of the table has to trace to code too.
const usd = (gb: number, hours: number) => `$${(gb * hours * RATE_PER_GB_HR).toFixed(2)}`;

describe("compare pages price our side from the code", () => {
  for (const d of docs) {
    it(`${d.file}: no "a few cents" — a five-hour week is priced from RATE_PER_GB_HR`, () => {
      // 2 GB is the smallest server (RAM_MIN, lib/createServer.ts); the meter
      // charges ramMB × 60 s × rate each minute it runs (internal/billing/meter.go),
      // so five awake hours cost exactly 2 × 5 × RATE_PER_GB_HR.
      expect(d.body).not.toMatch(/\bfew cents\b/i);
      const sentences = d.body.split(/(?<=[.!?])\s+/).filter(s => /five hours a week/i.test(s));
      for (const s of sentences) {
        expect(s, `${d.file}: price the five-hour week at 2 GB`).toContain(usd(2, 5));
        expect(s, `${d.file}: price the five-hour week at 4 GB`).toContain(usd(4, 5));
      }
    });

    it(`${d.file}: bills awake time, reserves a CPU share, and quotes no wake time`, () => {
      // Quoted text is the competitor's own words (BisectHosting's table says
      // "dedicated CPU cores"), so it is masked out: these rules police what WE
      // claim about us.
      const ours = d.body.replace(/“[^”]*”|"[^"\n]*"/g, "“…”");
      const RULES: { re: RegExp; why: string }[] = [
        // The same false claim comes in many shapes — "played hours", "the hours
        // it's actually played", "bills for what you actually play" — all seen
        // on these pages at once, so the net is cast wide on purpose.
        { re: /\b(?:hours?|time)\s+(?:that\s+)?(?:players|people|you)\s+(?:actually\s+)?play|\bplayed[\s-]hours?\b|\bhours\s+(?:[\w']+\s+){0,2}played\b|\b(?:bills?|billed|pay|paid|charged?)\s+(?:for|by)\s+(?:the\s+)?(?:hours|what)\s+(?:[\w']+\s+){0,3}play(?:ed)?\b|\bpay[- ]per[- ]play\b/i,
          why: "the meter charges every running server each tick (internal/billing/meter.go) — awake time, which runs on after the last player leaves until the server hibernates" },
        { re: /\bdedicated\s+(?:\w+\s+)?cores?\b|\bcores? (?:the platform|we) (?:refuses to share|don't share)\b/i,
          why: "admission reserves a CPU share per running server (lifecycle.CPUTiers; since model B a 2 GB server's baseline is a quarter core, docs/ops/fleet.md 2026-09-09) — never a whole core of its own" },
        { re: /\bcold[- ]start|\btens of seconds\b/i,
          why: "production does not measure wake time, and a first boot on a modpack takes minutes — sell wake-on-join without a number" },
      ];
      for (const { re, why } of RULES) {
        const hit = ours.match(re);
        expect(hit, `${d.file}: "${hit?.[0]}" — ${why}`).toBeNull();
      }
    });
  }

  it("a five-hour week is still priced somewhere — the rule above must not pass by deletion", () => {
    expect(docs.filter(d => /five hours a week/i.test(d.body)).length).toBeGreaterThanOrEqual(1);
  });
});

// What we say about ourselves outside the price has to trace to code too — and
// the SERP snippet (frontmatter description) is read more often than the body.
describe("compare pages describe our side as the code behaves", () => {
  for (const d of docs) {
    it(`${d.file}: free hours never run on into a bill — description and body`, () => {
      // A free-plan server accrues against the monthly grant and never touches
      // the wallet; when the grant runs out the meter hibernates it
      // (internal/billing/meter.go, free branch), and the owner is told it
      // sleeps until the 1st unless they switch it to a paid plan
      // (internal/email/freetier.go). Nothing bills it after its free hours.
      const text = `${String(d.data.description ?? "")}\n${d.body}`;
      const hit = text.match(/\bfree\b[^.;!?\n]*?\bthen\s+(?:it\s+)?(?:bills?|billed|charges?|charged|costs?|pays?)\b/i);
      expect(hit, `${d.file}: "${hit?.[0]}" — a free server whose hours run out sleeps until the 1st; it is never billed`).toBeNull();
    });

    it(`${d.file}: never says we hide a core count — the resize quote prints one`, () => {
      // The panel's resize quote prints the target size's guaranteed CPU as
      // "N CPU cores" (components/server/ResourcesPane.tsx, fed by
      // internal/api/resize.go → CPUTiers.CPUsForRAM).
      const hit = d.body.match(/\bwe\s+(?:don't|do not|never)\s+(?:print|show|list|publish|give)\s+(?:you\s+)?(?:a\s+|any\s+)?(?:core|cpu)\s+(?:count|number)/i);
      expect(hit, `${d.file}: "${hit?.[0]}" — the panel shows a size's reserved CPU when you resize`).toBeNull();
    });

    it(`${d.file}: sends no reader to the resize quote's CPU figure while it is rounded`, () => {
      // ResourcesPane prints quote.cpuCores.toFixed(1), and a 2 GB server's
      // baseline is 0.25 core (docs/ops/fleet.md, model B R3), so the quote
      // reads "0.3 CPU cores" — 20% above what admission reserves. B08
      // (fix/settings-properties-merge) prints the tier's own number; until
      // that lands, no page points readers at the rounded one (final review
      // copy:F16). The rule retires itself once the pane stops rounding.
      const pane = fs.readFileSync(path.join(process.cwd(), "components", "server", "ResourcesPane.tsx"), "utf8");
      if (!/cpuCores\.toFixed\(1\)/.test(pane)) return;
      const hit = d.body.match(/\bpanel\s+shows\b[^.]{0,60}\bCPU\b[^.]{0,40}\bresiz/i);
      expect(hit, `${d.file}: "${hit?.[0]}" — the resize quote rounds a 0.25-core tier to 0.3`).toBeNull();
    });

    it(`${d.file}: a dated exchange rate cites a page that keeps that date`, () => {
      // The ECB's "latest rates" page shows a different day after every fix, so
      // it stops proving a rate quoted "for <date>" the next working day; the
      // USD series page (and its usd.xml) keeps every past fix.
      expect(d.body).not.toMatch(/euro_reference_exchange_rates\/html\/index\.en\.html/);
    });
  }
});

describe("shockbyte.md takes its locations from their locations page", () => {
  // Checked 2026-09-23: shockbyte.com/faq still lists 15 locations and no South
  // America. Their Hardware & Locations page, shockbyte.com/hardware, lists 16
  // in four regions — São Paulo, Poland and Tokyo among them. A reader who
  // clicks through lands on the newer list, so our count, names and hardware
  // claims come from that page, never from the FAQ's copy of it.
  const LOCATIONS_PAGE = "https://shockbyte.com/hardware";
  const doc = docs.find(d => d.file === "shockbyte.md");

  it("has the page", () => {
    expect(doc).toBeDefined();
  });

  it("links every location or hardware claim to their locations page", () => {
    const claims = [...doc!.body.matchAll(/\[([^\]]+)\]\(([^)\s]+)\)/g)].filter(m =>
      /\blocations?\b|\bCPU\b|processor|North America|South America|Europe|Asia|Singapore|Tokyo|Mumbai|Melbourne|S[aã]o Paulo/i.test(m[1]),
    );
    expect(claims.length).toBeGreaterThanOrEqual(4);
    for (const m of claims) expect(m[2], `"${m[1]}"`).toBe(LOCATIONS_PAGE);
  });

  it("names every region that page lists", () => {
    for (const region of ["North America", "South America", "Europe", "Asia-Pacific"]) {
      expect(doc!.body, `shockbyte.md leaves out ${region}`).toContain(region);
    }
  });
});

describe("an in-our-favour bullet about the tick sources their side", () => {
  // Review 2026-09-23: "A tick number on your screen" sat under "Where the two
  // differ in our favour" on apex-hosting and tickhosting, implying the
  // competitor shows no tick number — which no page of theirs says either way.
  // A bullet in that list that brings up TPS, MSPT or a tick number has to link
  // the competitor's own page for their side, or it doesn't belong in the list.
  const SECTION = /^## Where the two differ in our favour\n([\s\S]*?)(?=^## )/m;
  const withSection = docs.filter(d => SECTION.test(d.body));

  it("finds the in-our-favour lists — an empty walk would pass everything below", () => {
    expect(withSection.length).toBeGreaterThanOrEqual(3);
  });

  for (const d of withSection) {
    it(`${d.file}: tick bullets in that list link the competitor`, () => {
      const domains = ((d.data.sourceDomains as unknown[]) ?? []).map(String);
      const bullets = d.body.match(SECTION)![1].split("\n").filter(l => l.startsWith("- "));
      for (const b of bullets.filter(l => /\b(?:TPS|MSPT|tick number)\b/i.test(l))) {
        expect(links(b).some(l => isFirstParty(l, domains)), `${d.file}: "${b.slice(0, 70)}…" sets our tick against theirs with no ${domains.join(" / ")} source`).toBe(true);
      }
    });
  }
});

describe("a re-check moves updated with checked", () => {
  for (const d of docs) {
    it(`${d.file}: updated (or date) is not earlier than checked`, () => {
      // The breadcrumb prints `checked`, so moving it changes the page. The
      // sitemap's lastModified, OG modifiedTime and JSON-LD dateModified all
      // read `updated ?? date` (app/sitemap.ts, compare/[slug]/page.tsx,
      // lib/jsonld.ts) and must not report a day older than the page's check.
      const modified = iso(d.data.updated ?? d.data.date);
      const checked = iso(d.data.checked);
      expect(modified >= checked, `${d.file}: checked ${checked} but updated/date ${modified} — move updated with checked`).toBe(true);
    });
  }
});
