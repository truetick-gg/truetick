import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import fs from "node:fs";
import path from "node:path";
import type { Metadata } from "next";
import type { ReactElement } from "react";

vi.mock("@/components/landing/HeroLive", () => ({ HeroLive: () => <div /> }));
// FreeRegions is an async server component reading the control plane; a
// sentinel stands in so the tests can see WHERE the pages put it.
vi.mock("@/components/landing/FreeRegions", () => ({ FreeRegions: () => <span>{" · REGIONS-FROM-API"}</span> }));
// /free reads its pools server-side (lib/api is server-only).
vi.mock("@/lib/api", () => ({
  getFreeAvailability: async () => ({
    regions: [
      { region: "eu", freeSlotsTotal: 2, freeSlotsOpen: 1, wakeSlots: 2 },
      { region: "na", freeSlotsTotal: 4, freeSlotsOpen: 4, wakeSlots: 4 },
    ],
  }),
}));
// The root layout carries the landing's own meta/OG text; next/font only
// exists inside a Next build.
vi.mock("next/font/google", () => {
  const font = () => ({ variable: "" });
  return { VT323: font, JetBrains_Mono: font, Manrope: font };
});
import Home from "@/app/(marketing)/page";
import Pricing, { metadata as pricingMeta } from "@/app/(marketing)/pricing/page";
import FreePage, { metadata as freeMeta } from "@/app/(marketing)/free/page";
import Developers, { metadata as devMeta } from "@/app/(marketing)/developers/page";
import CostPage, { metadata as costMeta } from "@/app/(marketing)/minecraft-server-cost/page";
import About, { metadata as aboutMeta } from "@/app/(marketing)/about/page";
import { metadata as rootMeta } from "@/app/layout";
import { PricingSection } from "@/components/landing/PricingSection";
import { benchRun } from "@/lib/bench";
import { IDLE_SLEEP_MINUTES } from "@/lib/pricing";
import { AWAKE_BILLING, FLAT_DAILY } from "./copy-rules";

// The free plan ended on 2026-11-05 (lib/pricing FREE_PLAN_ENDED). These tests
// cover the free plan's code path, which stays in place: run it with the
// switch off. The ended state is test/free-plan-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), FREE_PLAN_ENDED: false }));
// `screen` is needed by the fleet-chip case below.

// A duration in seconds as copy prints it: "~12 sec", "12s", "11.2 seconds",
// "a 12-second wake" (the hyphen and the singular got past the first version).
const SECONDS_FIGURE = /~?\s*\d+(?:\.\d+)?[\s-]*(?:s|sec|secs|seconds?)\b/gi;
// Words that turn a seconds figure into a claim about how long a server takes
// to come up.
const WAKE_WORDS = /\bwak(?:e|es|ing)\b|\bsleep|\bcold[- ]?start|\bfirst[- ]boot|\bboot/i;
// A boot time with no digit is still a boot time: four /compare tables said
// "cold start in the low tens of seconds". Table pipes end the window, so one
// cell can't borrow a duration from the next.
const VAGUE_BOOT = /\b(?:cold[- ]?starts?|wak(?:e|es|ing)|boots?|first[- ]boot)\b[^.|]{0,40}?\b(?:(?:low\s+)?tens\s+of\s+seconds|in\s+(?:a\s+few\s+)?seconds|seconds\s+to\s+ready)\b/i;
// A start-up time, with or without a digit and with no wake word near it: the
// closing CTA band said "Up in a minute." on /, /pricing and /developers,
// while the panel tells a new owner the very first boot "takes a few minutes"
// (HibernatedHero) and a modded server gets a 10-minute start window
// (lifecycle StartTimeoutModded). Nothing measures sign-up or create to
// running.
const READY_IN = /\b(?:up|live|ready|running|online)\s+in\s+(?:about\s+|around\s+|under\s+|less\s+than\s+|~\s*)?(?:(?:a|an|one|two|three|a\s+few|several|\d+(?:\.\d+)?)\s*)?(?:minutes?|mins?|seconds?|secs?|s|m)\b/i;
// "A core" per server is a number too. Admission reserves the RAM tier's
// baseline CPU share (lifecycle.CPUTiers), which is a whole core at one tier
// only; the landing FAQ said a sleeping server stops "burning a paid CPU
// core". Minecraft's own "one core, one tick" is about its main thread, not
// about what we reserve, and stays out.
const CORE_PER_SERVER = /\b(?:burn(?:s|ing)?|hold(?:s|ing)?|reserv(?:e|es|ed|ing)|occup(?:y|ies|ying)|ties\s+up|tying\s+up)\s+(?:a|one|its\s+own)\s+(?:(?:paid|whole|full|dedicated)\s+)?(?:CPU\s+)?cores?\b/i;

function around(text: string, at: number, radius: number): string {
  return text.slice(Math.max(0, at - radius), at + radius);
}

// The sentence holding `at`: back to the previous ". " / "? " / "! " and on to
// the next sentence end. Capped at 200 characters each way, because jsdom runs
// adjacent elements together with no separator and a heading can end with no
// full stop at all.
function sentenceAt(text: string, at: number): string {
  const before = text.slice(Math.max(0, at - 200), at);
  const after = text.slice(at, at + 200);
  const start = Math.max(before.lastIndexOf(". "), before.lastIndexOf("? "), before.lastIndexOf("! "));
  const end = after.match(/[.!?](?:\s|$)/);
  return before.slice(start + 1) + (end ? after.slice(0, end.index! + 1) : after);
}

describe("landing honesty", () => {
  // These assert RULES, not today's wording. Three earlier tests on this branch
  // were written as denylists of the current correct output and would have gone
  // green forever the moment the thing they guarded changed.

  it("names no individual node — node ids rot with every onboarding", () => {
    const { container } = render(<Home />);
    // Not just the old "node na-1": any na-N / eu-N id at all. The fleet grows,
    // and /status is what counts it live.
    // Leading \b only. A trailing one is wrong: jsdom concatenates adjacent
    // elements' text with no separator, so "node na-1" beside the next element
    // becomes "na-1laggy" — digit-then-letter is not a word boundary, and the
    // id slips through. Requiring only a digit after the hyphen still catches
    // na-1, eu-4 and na-12, and "banana-1"/"Luna-1" cannot match because the
    // leading \b fails there.
    expect(container.textContent ?? "").not.toMatch(/\b(na|eu)-\d/i);
  });

  it("the fleet chip names both regions or neither, never one", () => {
    render(<Home />);
    const chip = screen.getAllByRole("link").find(a => a.getAttribute("href") === "/status");
    expect(chip, "no link to /status found — did the fleet chip change?").toBeTruthy();
    const text = chip!.textContent ?? "";
    // Word-agnostic: "Priority node in Canada" style rewrites must not slip past.
    const namesNA = /north america|canada|beauharnois|\bNA\b/i.test(text);
    const namesEU = /europe|france|gravelines|\bEU\b/i.test(text);
    if (namesNA || namesEU) {
      expect(namesNA && namesEU, `fleet chip names one region only: "${text}"`).toBe(true);
    }
  });

  // Oracle flipped 2026-09-23 (Test-Oracle-Change in that commit). This test
  // used to REQUIRE the "~12 sec" figure and only policed its label. The
  // figure was the defect: it was measured once on a Windows dev stand
  // (docs/research/a2-coldstart-results.md — Docker Desktop, heap 1G, no CPU
  // cap), wake time is not measured in production at all (perf-03), and the
  // few one-off prod readings in docs/ops/fleet.md spread 11-20s. So the page
  // sells wake-on-join without a number, and the labelling rule lives on for
  // every page in "every marketing page" below. When production measures a
  // wake p50, cite it here and relax this deliberately.
  it("sells wake-on-join without a wake time production hasn't measured", () => {
    const { container } = render(<Home />);
    const text = container.textContent ?? "";
    expect(text, "wake-on-join is real — the page should still say so").toMatch(/wake/i);
    for (const m of text.matchAll(SECONDS_FIGURE)) {
      const near = around(text, m.index!, 60);
      expect(near, `a wake time with no production measurement behind it: "${near}"`).not.toMatch(WAKE_WORDS);
    }
  });

  it("does not print a node count that would rot on the next node", () => {
    const { container } = render(<Home />);
    expect(container.textContent).not.toMatch(/\d+\s*nodes/i);
  });

  it("points the secondary CTA at a real live server page", () => {
    render(<Home />);
    expect(screen.getAllByRole("link").some(a => a.getAttribute("href")?.startsWith("/s/"))).toBe(true);
  });
});

// ---------------------------------------------------------------------------
// Every marketing page that sells the product: the rendered text (JSON-LD
// included — it renders as script text) plus the page's title/description/OG,
// which is what a search result or a shared link shows. "/" has no metadata of
// its own, so the root layout's is the landing's.
// ---------------------------------------------------------------------------

function metaText(m: Metadata): string {
  const og = (m.openGraph ?? {}) as { title?: unknown; description?: unknown };
  const tw = (m.twitter ?? {}) as { title?: unknown; description?: unknown };
  const str = (v: unknown) =>
    typeof v === "string" ? v
      : v && typeof v === "object" && "default" in v ? String((v as { default: unknown }).default)
      : "";
  // ". " between fields so no rule's sentence window runs from one into the next.
  return [m.title, m.description, og.title, og.description, tw.title, tw.description].map(str).join(". ");
}

async function marketingPages(): Promise<{ name: string; text: string }[]> {
  const pages: [string, ReactElement, Metadata][] = [
    ["/", <Home key="home" />, rootMeta],
    ["/free", await FreePage(), freeMeta],
    ["/pricing", <Pricing key="pricing" />, pricingMeta],
    ["/developers", <Developers key="dev" />, devMeta],
    // The SEO page for "how much does a Minecraft server cost" — the one that
    // kept "GB-hours you actually play" in its share card after the four pages
    // above were fixed. (/about has its own block below: see why there.)
    ["/minecraft-server-cost", <CostPage key="cost" />, costMeta],
  ];
  return pages.map(([name, el, meta]) => {
    const { container, unmount } = render(el);
    const text = `${container.textContent ?? ""}. ${metaText(meta)}`;
    unmount();
    return { name, text };
  });
}

// Each rule names the code or record the copy has to agree with.
const RULES: { re: RegExp; why: string }[] = [
  { re: /\bSLA\b/,
    why: "there is no support SLA (/contact records the founder decision to state no response time)" },
  { re: /\b(?:100|a hundred|hundreds)\b[^.]{0,40}\bcores?\b/i,
    why: "no source for a servers-per-core density; the one we measured is lib/bench's 1 vs 3 servers on a thread" },
  { re: /\bdedicated\s+cores?\b/i,
    why: "a 2 GB server reserves a 0.25-core baseline that can burst to 1.0 best-effort (model B, docs/ops/fleet.md 2026-09-09) — never a whole core" },
  { re: /\bdedicated\s+(?:cpus?|processors?|threads?)\b(?!\s+share)/i,
    why: "admission reserves a CPU share per server (lifecycle.CPUTiers), not a whole CPU — say 'share'" },
  { re: /\bdedicated\s+(?:\d+\s*GB\s+)?servers?\b/i,
    why: "'dedicated server' means a whole machine; ours is a container on a shared node" },
  { re: /\b(?:hours?|time)\s+(?:that\s+)?(?:players|people|you)\s+(?:actually\s+)?play/i,
    why: "billing is awake time (internal/billing/meter.go charges every running server each tick), players or not" },
  { re: /\bonly\s+while\s+(?:players|people|you(?:'re| are)?)\b[^.]{0,30}?\b(?:on|online|play(?:ing)?|test(?:ing)?)\b/i,
    why: "a server stays awake — and billed or counted — for the idle timeout after the last player leaves" },
  { re: /\b(?:pay|spend|billed|charged)\b[^.]{0,20}\bwhile\s+(?:players|people)\s+(?:are\s+)?(?:play|on)/i,
    why: "billing is awake time, not play time" },
  { re: /\bplayed[\s-]hours?\b|\bpay[- ]per[- ]play\b/i,
    why: "billing is per awake minute (60s meter tick), not per played hour" },
  { re: /\bno\s+(?:automatic\s+)?overdraft\b/i,
    why: "wallet debits have no floor (query.sql DebitWallet); a charge can take the balance below zero by one billing step per running server" },
  // One step is the usual overshoot, not a ceiling: if the enforce-stop's
  // Hibernate fails, the server keeps running and the next 60 s tick charges
  // again (billing/meter.go), and flat.go ignores its Hibernate error, so a
  // flat server still up at the next UTC day is charged that day too.
  { re: /\bat\s+most\s+(?:one|a\s+single)\s+(?:billing\s+step|minute|day|charge)\b/i,
    why: "the one-step overdraft holds only while the enforce-stop succeeds — a failed Hibernate leaves the server running and billed" },
  { re: /\bon\s+(?:every|each)\s+save\b|\bedit,\s+save\b|\bevery\s+time\s+you\s+save\b/i,
    why: "truetick dev watches the built jar (cli/src/commands/dev.ts), not your source files" },
  { re: /\bwithin\s+(?:a\s+few\s+)?seconds\b|\btakes?\s+(?:just\s+)?(?:a\s+few|several)\s+(?:seconds|minutes)\b/i,
    why: "a duration nobody has measured in production" },
  { re: VAGUE_BOOT,
    why: "production does not measure wake or boot time (perf-03) — no duration, with or without a digit" },
  { re: READY_IN,
    why: "nothing measures sign-up or create to running, and the panel says a first boot takes a few minutes (HibernatedHero) — no start-up time, with or without a digit" },
  { re: CORE_PER_SERVER,
    why: "admission reserves the RAM tier's baseline CPU share (lifecycle.CPUTiers), a whole core at one tier only — 'a core' per server doesn't trace" },
  { re: /\b(?:TPS|Discord)\s+alerts?\b|\balerts?\b[^.]{0,40}\bDiscord\b/i,
    why: "alerts are opt-in through the owner's own Discord webhook, not a plan perk, and a server whose core reports no live tick metrics (a Velocity proxy, Vanilla/Fabric before 1.20.3) gets no TPS alert — a blanket alert promise is false" },
  // The whole play-time family, shared with the markdown and docs guards
  // (test/copy-rules.ts). The billing entries above were its first members.
  ...AWAKE_BILLING,
  // Flat billed per UTC day it runs, never a fixed monthly price (copy:F8).
  ...FLAT_DAILY,
];

describe("every marketing page", () => {
  it("breaks none of the copy rules — page text, JSON-LD and metadata", async () => {
    for (const { name, text } of await marketingPages()) {
      for (const { re, why } of RULES) {
        const hit = text.match(re);
        expect(hit, `${name}: "${hit ? around(text, hit.index!, 70) : ""}" — ${why}`).toBeNull();
      }
    }
  });

  it("prints no wake time — and never a cold start or first boot beside a seconds figure", async () => {
    for (const { name, text } of await marketingPages()) {
      for (const m of text.matchAll(SECONDS_FIGURE)) {
        const near = around(text, m.index!, 60);
        expect(near, `${name}: a boot/wake time production hasn't measured: "${near}"`).not.toMatch(WAKE_WORDS);
      }
    }
  });

  it("states a servers-per-core density only as the one we measured", async () => {
    // lib/bench is the only density measurement we have (1 vs 3 servers on a
    // pinned thread). Any "N servers ... core/thread" figure must be one of its
    // arms; "dozens"/"hundreds" never are.
    const measured = new Set(benchRun.arms.map(a => a.servers));
    const WORDS: Record<string, number> = { one: 1, two: 2, three: 3, four: 4, five: 5, six: 6, seven: 7, eight: 8, nine: 9, ten: 10 };
    const DENSITY = /\b(\d+|one|two|three|four|five|six|seven|eight|nine|ten|a dozen|dozens|a hundred|hundreds)\s+(?:[a-z]+\s+){0,2}?servers?\b[^.]{0,40}?\b(?:cores?|threads?)\b/gi;
    for (const { name, text } of await marketingPages()) {
      for (const m of text.matchAll(DENSITY)) {
        const word = m[1].toLowerCase();
        const n = /^\d+$/.test(word) ? Number(word) : WORDS[word];
        expect(n !== undefined && measured.has(n), `${name}: unmeasured density "${m[0]}"`).toBe(true);
      }
    }
  });

  it("describes auto top-up as the email link it is, never as an automatic charge", async () => {
    // internal/billing/autotopup.go EmailLinkExecutor only queues an
    // autotopup_link email; content/help/wallet-billing.md: "This never
    // charges your card automatically."
    for (const { name, text } of await marketingPages()) {
      for (const m of text.matchAll(/auto[- ]top[- ]?up/gi)) {
        const after = text.slice(m.index!, m.index! + 250);
        expect(after, `${name}: auto top-up without saying it never charges on its own: "${after}"`)
          .toMatch(/never charges|does(?:n'?t| not) charge|without charging/i);
      }
    }
  });

  it("states the idle timeout as the default it is — owners set their own per server", async () => {
    // IDLE_SLEEP_MINUTES mirrors the platform default idleTimeout. Owners set
    // 0-1440 min per server (internal/api SetServerProperties; 0 = default;
    // ServerSettings "Hibernate after N minutes empty"), so a bare "sleeps 8
    // minutes after the last player leaves" is false for every server that
    // set its own.
    const IDLE = new RegExp(`\\b${IDLE_SLEEP_MINUTES}[\\s-]*(?:minutes?|mins?)\\b`, "gi");
    for (const { name, text } of await marketingPages()) {
      for (const m of text.matchAll(IDLE)) {
        const sentence = sentenceAt(text, m.index!);
        expect(sentence, `${name}: the idle timeout stated as fixed: "${sentence}"`).toMatch(/\bdefault\b/i);
      }
    }
  });
});

// The landing's share card is an image, so its words never reach the DOM a
// render test sees — read them from the route that draws it.
describe("landing share card", () => {
  it("states billing the way the page does", () => {
    const src = fs.readFileSync(path.join(process.cwd(), "app", "opengraph-image.tsx"), "utf8");
    for (const { re, why } of RULES) expect(src.match(re), why).toBeNull();
    // An empty server is billed until it falls asleep (idle timeout), and a
    // flat one is never asleep — "$0" belongs to sleep, not to empty.
    expect(src).not.toMatch(/\$0\s+(?:when|while)\s+empty/i);
  });
});

// The description a browser shows when someone installs the site. It carried
// the same "pay-per-played-hour" line jsonld.ts's Organization did.
describe("install manifest", () => {
  it("describes billing as awake time", () => {
    const manifest = JSON.parse(fs.readFileSync(path.join(process.cwd(), "app", "manifest.webmanifest"), "utf8"));
    const text = `${manifest.name}. ${manifest.short_name}. ${manifest.description}`;
    for (const { re, why } of AWAKE_BILLING) expect(text.match(re), why).toBeNull();
  });
});

// /about is not in marketingPages(): it says "There is no uptime SLA", a true
// denial that the blanket SLA rule there cannot tell from a promise. The rules
// that do apply to it run here.
describe("/about", () => {
  it("describes billing as awake time, like every other page", () => {
    const { container } = render(<About />);
    const text = `${container.textContent ?? ""}. ${metaText(aboutMeta)}`;
    for (const { re, why } of AWAKE_BILLING) {
      const hit = text.match(re);
      expect(hit, `/about: "${hit ? around(text, hit.index!, 70) : ""}" — ${why}`).toBeNull();
    }
  });

  it("states the idle timeout as the default it is", () => {
    const { container } = render(<About />);
    const text = container.textContent ?? "";
    for (const m of text.matchAll(new RegExp(`\\b${IDLE_SLEEP_MINUTES}[\\s-]*(?:minutes?|mins?)\\b`, "gi"))) {
      const sentence = sentenceAt(text, m.index!);
      expect(sentence, `/about: the idle timeout stated as fixed: "${sentence}"`).toMatch(/\bdefault\b/i);
    }
  });

  it("describes /status's number the way /status does — unreserved CPU, not free capacity", () => {
    // /status shows CoresUsable − CoresUsed summed over every node: free-pool
    // cores and per-node leftovers a paid server can't use included, so the
    // page itself says it is not free capacity (status-page.test.tsx).
    const { container } = render(<About />);
    expect(container.textContent).not.toMatch(/free capacity/i);
  });

  it("scopes /status's number to the nodes that answer, as /status does", () => {
    // A node that is down or slower than the capacity read's deadline is left
    // out of the sum (internal/api/fleetstats.go), so "all nodes" overstates it.
    const { container } = render(<About />);
    const text = (container.textContent ?? "").replace(/\s+/g, " ");
    expect(text).toMatch(/unreserved on the nodes answering now/i);
    expect(text).not.toMatch(/all nodes/i);
  });
});

// Blog posts, /compare pages, guides and help articles are markdown under
// content/, published as they are written. Nine /compare pages told readers we
// bill "by the hour you're actually playing".
describe("published markdown (content/)", () => {
  const ROOT = path.join(process.cwd(), "content");
  const files: string[] = [];
  const walk = (dir: string) => {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) walk(p);
      else if (e.name.endsWith(".md")) files.push(p);
    }
  };
  walk(ROOT);
  // As a reader meets it: emphasis markers gone, a hard-wrapped sentence one
  // sentence (the frontmatter title and description are included — they are
  // the search snippet).
  const read = (f: string) => fs.readFileSync(f, "utf8").replace(/\*/g, "").replace(/\s+/g, " ");

  it("finds the markdown — an empty walk would pass everything below", () => {
    for (const dir of ["blog", "compare", "guides", "help"]) {
      expect(files.some(f => f.includes(path.join("content", dir))), `no markdown under content/${dir}`).toBe(true);
    }
  });

  it("ties billing to awake time, never to play", () => {
    for (const f of files) {
      const text = read(f);
      for (const { re, why } of AWAKE_BILLING) {
        const hit = text.match(re);
        expect(hit, `${path.relative(ROOT, f)}: "${hit ? around(text, hit.index!, 70) : ""}" — ${why}`).toBeNull();
      }
    }
  });

  it("bills flat per UTC day it runs, never as a fixed monthly price", () => {
    for (const f of files) {
      const text = read(f);
      for (const { re, why } of FLAT_DAILY) {
        const hit = text.match(re);
        expect(hit, `${path.relative(ROOT, f)}: "${hit ? around(text, hit.index!, 70) : ""}" — ${why}`).toBeNull();
      }
    }
  });

  it("states a servers-per-core density only as the one we measured", () => {
    // The pages' rule (lib/bench: 1 vs 3 servers on a thread), plus the
    // reversed order the blog used — "the same CPU core to dozens of
    // customers". A word like "several" names no number and passes.
    const measured = new Set(benchRun.arms.map(a => a.servers));
    const WORDS: Record<string, number> = { one: 1, two: 2, three: 3, four: 4, five: 5, six: 6, seven: 7, eight: 8, nine: 9, ten: 10 };
    const N = String.raw`(\d+|one|two|three|four|five|six|seven|eight|nine|ten|a dozen|dozens|a hundred|hundreds)`;
    const DENSITY = [
      new RegExp(String.raw`\b${N}\s+(?:[a-z]+\s+){0,2}?servers?\b[^.]{0,40}?\b(?:cores?|threads?)\b`, "gi"),
      new RegExp(String.raw`\b(?:cores?|threads?)\b[^.]{0,20}?\bto\s+${N}\s+(?:of\s+)?(?:[a-z]+\s+)?(?:customers|servers|tenants|people)\b`, "gi"),
    ];
    for (const f of files) {
      const text = read(f);
      for (const re of DENSITY) {
        for (const m of text.matchAll(re)) {
          const word = m[1].toLowerCase();
          const n = /^\d+$/.test(word) ? Number(word) : WORDS[word];
          expect(n !== undefined && measured.has(n), `${path.relative(ROOT, f)}: unmeasured density "${m[0]}"`).toBe(true);
        }
      }
    }
  });

  it("quotes no boot or wake time production hasn't measured (blog, compare, guides)", () => {
    // help/ is left out on purpose: wake-hibernate.md carries the one dated,
    // conditioned production measurement we stand behind, next to the 20 s
    // login hold, which is a code constant rather than a wake time.
    const published = files.filter(f => !f.includes(path.join("content", "help")));
    expect(published.length).toBeGreaterThan(0);
    for (const f of published) {
      const text = read(f);
      for (const m of text.matchAll(SECONDS_FIGURE)) {
        const near = around(text, m.index!, 60);
        expect(near, `${path.relative(ROOT, f)}: a boot/wake time production hasn't measured: "${near}"`).not.toMatch(WAKE_WORDS);
      }
      const vague = text.match(VAGUE_BOOT);
      expect(vague, `${path.relative(ROOT, f)}: "${vague ? around(text, vague.index!, 70) : ""}" — a boot time production hasn't measured`).toBeNull();
    }
  });
});

// The rules' reach, pinned on the forms that got past an earlier version: a
// guard proves itself only on the text it happens to meet, so the escapes
// live here as fixtures, and a later narrowing turns this red.
describe("the copy rules themselves", () => {
  it("SECONDS_FIGURE reads a hyphenated duration — 'a 12-second wake'", () => {
    for (const s of ["a 12-second wake", "wakes in ~12 sec", "an 11.2-seconds boot", "12s to ready"]) {
      expect([...s.matchAll(SECONDS_FIGURE)].length, s).toBeGreaterThan(0);
    }
  });

  it("the billing rules catch the sentence that survived in docs.truetick.gg", () => {
    const survivor = "a community SMP only pays while people are actually playing";
    expect(AWAKE_BILLING.some(({ re }) => re.test(survivor))).toBe(true);
    // and leave the true form alone
    const truth = "a community SMP pays while its server is awake — including the idle wait before it sleeps";
    expect(AWAKE_BILLING.filter(({ re }) => re.test(truth)).map(r => String(r.re))).toEqual([]);
  });

  it("the billing rules catch the create form's play-time estimate and tag", () => {
    // The panel's create form priced metered "at ~5 h/day of play" and tagged
    // it "PAY PER PLAY" (final review copy:F7); the meter bills hours awake.
    for (const s of ["4 GB at ~5 h/day of play", "PAY PER PLAY", "20 hours of play a month"]) {
      expect(AWAKE_BILLING.some(({ re }) => re.test(s)), s).toBe(true);
    }
    for (const s of ["4 GB at ~5 h/day awake", "PAY WHILE AWAKE", "Pay only for active GB-hours. Sleeps when empty, and sleeping is free."]) {
      expect(AWAKE_BILLING.filter(({ re }) => re.test(s)).map(r => String(r.re)), s).toEqual([]);
    }
  });

  it("the idle rule catches 'idle = … = free' with a term in between, and leaves the idle timeout alone", () => {
    // `truetick init --create` printed "idle = scale-to-zero = free" (delta
    // review F7): the middle term kept it out of reach of `idle\s*[=-]\s*free`.
    // An idle server is billed until its idle timeout puts it to sleep.
    for (const s of [
      "You are billed only while it is awake; idle = scale-to-zero = free. Remove it any time with `truetick down`.",
      "idle = asleep = free",
      "Idle = free",
    ]) expect(AWAKE_BILLING.some(({ re }) => re.test(s)), s).toBe(true);
    for (const s of [
      "You are billed only while it is awake: it sleeps once it has been empty for its idle timeout, and asleep costs nothing.",
      "idle timeout = 8 min by default; asleep = $0",
    ]) expect(AWAKE_BILLING.filter(({ re }) => re.test(s)).map(r => String(r.re)), s).toEqual([]);
  });

  it("FLAT_DAILY catches flat sold as a fixed monthly price, and leaves the per-day truth and a competitor's quote alone", () => {
    for (const s of [
      "while flat is a fixed $3 per GB of RAM per month whether anyone's online or not.", // COST_FAQ
      "On flat, you pay $3.00 per GB of RAM per month whether or not anyone plays.",      // PRICING_FAQ
      "flat charges a fixed monthly rate for a server that stays up around the clock",     // a guide
      "Flat charges $3.00 per GB of RAM per month and keeps the server up permanently.",  // /pricing
      "flat is what a fixed 24/7 plan for the same RAM costs regardless of whether anyone's online.", // /minecraft-server-cost
      "flat billing runs once a day, for servers that ran that day",                       // help: wallet-billing
      "flat pays a fixed monthly price whether it ticks or not",                           // a panel comment
    ]) expect(FLAT_DAILY.some(({ re }) => re.test(s)), s).toBe(true);
    for (const s of [
      "servers on exaroton don't have a fixed monthly price",                              // quoted on /compare/exaroton
      "Flat charges $3.00 per GB of RAM a month, billed per UTC day the server runs — a day it stays stopped isn't charged — and keeps the server up around the clock while it runs.",
      "switch a server to the flat plan and it's billed a fixed daily charge for each day it runs", // docs.truetick.gg
      "Automatic backups run once a day per server, whether it's running or sleeping",
    ]) expect(FLAT_DAILY.filter(({ re }) => re.test(s)).map(r => String(r.re)), s).toEqual([]);
  });

  it("FLAT_DAILY's 'once' rule reads a word between 'per' and 'day' — 'once per calendar day'", () => {
    // help: change-ram-plan said flat is "billed once per calendar day (UTC)"
    // — in the article that explains the prorated charge a mid-day upsize adds
    // on top of the day's price (internal/api/resize.go).
    for (const s of [
      "Flat is different: it's billed once per calendar day (UTC), charged the first time the server runs that day.",
      "flat is charged once each UTC calendar day",
    ]) expect(FLAT_DAILY.some(({ re }) => re.test(s)), s).toBe(true);
    for (const s of [
      "Flat is different: it's billed per UTC day it runs — the day's price is charged the first time the hourly billing sweep finds the server running that day.",
      "Automatic backups run once per calendar day for each server.",
    ]) expect(FLAT_DAILY.filter(({ re }) => re.test(s)).map(r => String(r.re)), s).toEqual([]);
  });

  it("VAGUE_BOOT catches a boot time with no digit, and leaves 'depends on' alone", () => {
    expect(VAGUE_BOOT.test("Scale-to-zero with wake-on-join; cold start in the low tens of seconds")).toBe(true);
    expect(VAGUE_BOOT.test("Scale-to-zero with wake-on-join; how long a wake takes depends on the core, mods and world")).toBe(false);
  });

  it("the billing rules catch the negated claim — time nobody plays is not free, only sleep is", () => {
    // Each of these was published. The first rule suggested for the family
    // put \s+ before "'s", so it could never match "nobody's" — the form four
    // /compare pages used — and a scan with it reported them clean.
    for (const s of [
      "so the hours nobody plays are hours you are not billed for",                    // /pricing
      "A sleeping server accrues nothing at all, so a week nobody plays costs nothing", // PRICING_FAQ
      "we don't charge for the hours nobody's playing",                                // /compare/shockbyte
      "You're not paying a flat tax for hours nobody's online",                        // /compare/apex-hosting
      "sleeps the server to $0 when nobody's on",                                      // /compare/hostinger
      "sleeps at $0 cost when nobody's connected",                                     // a guide
      "you pay for runtime, not for a box sitting idle",                               // docs.truetick.gg
      "time no one is on",
      "it's free while no one is playing",
      "pay-for-play hosting",
      "| Pay for idle time? | Yes — plans are billed monthly | Only on the flat plan; the metered plan bills $0 while the server is asleep |", // four /compare tables
      "Idle days on a flat server are skipped — you are billed for days the server actually ran.",                  // docs.truetick.gg billing
    ]) expect(AWAKE_BILLING.some(({ re }) => re.test(s)), s).toBe(true);
    // and leave the true forms alone: asleep is unbilled, a flat competitor
    // does bill an empty server, and their free tier does go offline
    for (const s of [
      "The hours it spends asleep are hours you are not billed for; the wait before it sleeps (8 minutes by default) is billed like any other awake minute.",
      "a flat rate that keeps billing while nobody's on",
      "a free server doesn't stay online when nobody is playing",
      "Metered is $0.012 per GB-hour while the server is awake",
      "| Pay for idle time? | Yes — plans are billed monthly | Metered: only the idle wait before it sleeps (a delay you set per server), then $0 while asleep. Flat: every day it runs |",
      "A day a flat server stays stopped isn't charged; a day it runs is, whether or not anyone plays.",
    ]) expect(AWAKE_BILLING.filter(({ re }) => re.test(s)).map(r => String(r.re)), s).toEqual([]);
  });

  it("READY_IN catches a start-up time with no digit — 'Up in a minute'", () => {
    for (const s of ["Up in a minute.", "Spin up in ~a minute.", "running in under a minute", "live in 60 seconds", "ready in about 2 minutes", "up in seconds"]) {
      expect(READY_IN.test(s), s).toBe(true);
    }
    // a retry hint is not a claim about how fast a server comes up
    for (const s of ["Stats are temporarily unavailable — reload in a minute.", "try again in a minute", "backups run in the background"]) {
      expect(READY_IN.test(s), s).toBe(false);
    }
  });

  it("CORE_PER_SERVER catches a core per server, and leaves Minecraft's single thread alone", () => {
    for (const s of ["your server hibernates instead of burning a paid CPU core 24/7", "each server holds a whole core", "reserves one dedicated core"]) {
      expect(CORE_PER_SERVER.test(s), s).toBe(true);
    }
    for (const s of ["Minecraft runs the whole world on a single thread: one core, one tick.", "instead of holding its paid CPU share 24/7"]) {
      expect(CORE_PER_SERVER.test(s), s).toBe(false);
    }
  });
});

// Plan cards are the one place a buyer compares plans line by line, so a perk
// printed on one card reads as missing from the others. Each rule below names
// the code the card has to agree with.
describe("plan cards", () => {
  function planCard(container: HTMLElement, name: string): string {
    const heading = Array.from(container.querySelectorAll(".price h2, .price h3"))
      .find(h => h.textContent === name);
    expect(heading, `plan card "${name}" not found — did the plan name change?`).toBeTruthy();
    return heading!.closest(".price")!.textContent ?? "";
  }

  it("the Flat card claims no priority placement — create places flat and metered alike", () => {
    // internal/api/service.go pickNodeForCreate: every non-free plan gets the
    // same least-RAM spread; nothing anywhere ranks flat servers first.
    const { container } = render(<PricingSection />);
    expect(planCard(container, "Flat 24/7")).not.toMatch(/priority|prioriti[sz]ed/i);
  });

  it("no card sells Discord alerts as a plan perk — the Alerts tab has no plan check", () => {
    // SetServerAlertWebhook takes any plan and the Alerts tab renders for every
    // plan, so an alert line on one card misstates the others. (Nor is it a
    // perk to extend to every card: a server whose core reports no live tick
    // metrics — a Velocity proxy, Vanilla/Fabric before 1.20.3 — gets no TPS
    // alert on any plan.)
    const { container } = render(<PricingSection />);
    for (const p of container.querySelectorAll(".price")) {
      expect(p.textContent ?? "").not.toMatch(/alert/i);
    }
  });

  it("no card promises staffed support — there is no SLA and no on-call rota", () => {
    // /contact: "There is no support SLA"; the founder decision recorded there
    // is to state no response time at all.
    const { container } = render(<PricingSection />);
    for (const p of container.querySelectorAll(".price")) {
      expect(p.textContent ?? "").not.toMatch(/on[- ]call|engineer|\bSLA\b|24\/7 support/i);
    }
  });

  it("the Free card names no region of its own — only what the live slot supplies", () => {
    // Which regions run a free pool is operator config read live by
    // FreeRegions (GetFreeAvailability); a region typed into the card went
    // stale the day NA got a pool.
    const bare = render(<PricingSection />);
    expect(planCard(bare.container, "Free")).not.toMatch(/\b(EU|NA)\b|europe|north america|canada|france/i);
    bare.unmount();
    const withSlot = render(<PricingSection freeRegions={<span>{" · XX-FROM-API"}</span>} />);
    expect(planCard(withSlot.container, "Free")).toContain("XX-FROM-API");
  });

  it("the note under the cards scopes each paid plan's billing to that plan", () => {
    // It said "you pay metered for active GB-hours" under all four cards, Flat
    // and Free included: flat bills per UTC day it runs (internal/billing/
    // flat.go) and free never touches the wallet (final review copy:F7).
    const { container } = render(<PricingSection />);
    const note = Array.from(container.querySelectorAll("p")).find(p => /not a quote/i.test(p.textContent ?? ""));
    expect(note, "the pricing estimate note is gone").toBeTruthy();
    const text = note!.textContent ?? "";
    expect(text).not.toMatch(/you pay metered/i);
    expect(text).toMatch(/Metered bills active GB-hours/);
    expect(text).toMatch(/Flat bills each UTC day a server runs/);
  });

  it("the landing and /pricing hand the Free card the live regions", () => {
    for (const [name, page] of [["/", <Home key="h" />], ["/pricing", <Pricing key="p" />]] as const) {
      const { container, unmount } = render(page);
      expect(planCard(container, "Free"), `${name}: Free card lacks the live regions`).toContain("REGIONS-FROM-API");
      unmount();
    }
  });
});

// Panel copy sits in TSX string literals and JSX text, so none of the scans
// above ever read it: the create form tagged metered "PAY PER PLAY" and priced
// it "at ~5 h/day of play" while the landing said "Pay while it's awake"
// (final review copy:F7). This reads the source with comments stripped — a
// comment that quotes a retired phrase is history, not copy.
describe("panel copy (components/, lib/createServer.ts)", () => {
  const files: string[] = [];
  const walk = (dir: string) => {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) walk(p);
      else if (/\.tsx?$/.test(e.name)) files.push(p);
    }
  };
  walk(path.join(process.cwd(), "components"));
  files.push(path.join(process.cwd(), "lib", "createServer.ts"));
  // Block comments (JSX's {/* */} included), then line comments not preceded
  // by ":" (so "https://" in a string survives).
  const stripComments = (src: string) =>
    src.replace(/\/\*[\s\S]*?\*\//g, " ").replace(/(^|[^:])\/\/[^\n]*/g, "$1");

  it("has panel copy to check", () => {
    expect(files.length).toBeGreaterThan(50);
    expect(files.some(f => f.endsWith(path.join("createServer", "PlanCards.tsx")))).toBe(true);
  });

  it("ties billing to awake time, never to play — and flat to the days it runs", () => {
    for (const f of files) {
      const text = stripComments(fs.readFileSync(f, "utf8")).replace(/\s+/g, " ");
      for (const { re, why } of [...AWAKE_BILLING, ...FLAT_DAILY]) {
        const hit = text.match(re);
        expect(hit, `${path.relative(process.cwd(), f)}: "${hit ? around(text, hit.index!, 70) : ""}" — ${why}`).toBeNull();
      }
    }
  });
});
