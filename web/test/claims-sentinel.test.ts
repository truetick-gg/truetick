import { describe, it, expect } from "vitest";
import fs from "fs";
import path from "path";
import { FREE_REAP_AFTER_DAYS, FREE_REAP_WARN_DAYS, FREE_REAP_RULE } from "@/lib/free-reap";
import { FREE_PLAN_ENDED } from "@/lib/pricing";

// Phrases that were false when we shipped them, and cost us. Each one traces to
// an incident, not to taste:
//   - per-second/GB-second metering: we meter on a 60s tick (internal/billing/meter.go
//     Run/cost + meterInterval "60s"). Lived on /compare/exaroton for 15 days.
//   - "support message away" about resizing: self-service resize shipped v2026.07.14;
//     the claim outlived it on 30 modpack URLs.
//   - the derived tick rate: until honest-tick-metrics (ADR-0060) the panel
//     computed TPS as min(target, 1000/avgMspt) and the copy said so. The
//     formula is gone — a server measured at 17.55 TPS printed 20.0 under it —
//     so any copy still describing our tick rate as derived from tick time is
//     now a false claim about OUR OWN behaviour, the worst kind. The guard that
//     used to REQUIRE that wording (mspt-honesty.test.ts) was re-aimed in the
//     same commit; this one forbids its return.
const FORBIDDEN: { re: RegExp; why: string }[] = [
  { re: /\bper-second\s+(metering|billing)\b/i, why: "we meter on a 60-second tick, not per second (internal/billing/meter.go)" },
  { re: /\bgb-seconds?\b/i, why: "GB-second implies per-second resolution; the meter ticks every 60s" },
  { re: /\bgigabyte-seconds?\b/i, why: "GB-second implies per-second resolution; the meter ticks every 60s" },
  { re: /\bпосекундн/i, why: "мы метрим 60-секундным тиком, не посекундно" },
  // The panel's own billing, told backwards (review 2026-09-22, onb-07/hon-06/
  // diag-14/jobs-03/bill-08). Flat is charged per UTC day it runs and a
  // fully stopped day is free (internal/billing/flat.go), so "stopping doesn't
  // reduce it" talked flat owners out of the one thing that saves them money;
  // a plan switch writes immediately (SetServerPlan), there is no billing
  // cycle; and a never-booted server is not necessarily "preparing" anything
  // (bake.go skips unfunded/unverified/over-quota servers).
  { re: /\bstopping\b[^.]{0,30}\bdoesn['’]t reduce\b/i,
    why: "flat is billed per UTC day it runs — a day it stays stopped isn't charged (internal/billing/flat.go), so stopping does reduce a flat bill" },
  { re: /\bmonthly price is the same\b/i,
    why: "a stopped flat server is not charged for a day it stays stopped (internal/billing/flat.go) — the price does change" },
  { re: /\bnext billing cycle\b/i,
    why: "a plan switch takes effect when it's confirmed (internal/api/service.go SetServerPlan) — the platform has no billing cycle to wait for" },
  { re: /\bPreparing (?:your )?world\b/i,
    why: "baked_at NULL means only 'not booted yet': background generation is conditional (internal/lifecycle/bake.go) and a world can be imported before the first boot" },
  { re: /support message away/i, why: "self-service resize shipped v2026.07.14 — resizing is not a support request" },
  { re: /(?:TPS\/MSPT|MSPT)[^.]{0,50}\b(?:always|all the time)\b|\b(?:always|all the time)\b[^.]{0,50}(?:TPS\/MSPT|MSPT)/i,
    why: "tick metrics still aren't universal: Vanilla/Fabric report them only from Minecraft 1.20.3 (ADR-0057) and a Velocity proxy has no world tick at all — never 'always visible' / 'all the time'" },
  // One scoped form of this IS true and is exempted — but not by a lookahead
  // here. See EXEMPT_PHRASES below: the exact phrase is masked out of the text
  // before matching, so this pattern stays absolute and a second universal in
  // the same sentence still gets caught.
  { re: /(?:TPS\/MSPT|MSPT)[^.]{0,25}\bon every\b/i,
    why: "tick metrics still aren't universal: pre-1.20.3 Vanilla/Fabric report none and a Velocity proxy has no world tick — never 'on every dashboard/core'" },
  // The same absolute with "server" as the universe, which nothing above
  // covered: a promo shot said "Every server shows its own live graph" and no
  // pattern saw it — "live graph" is not one of the metric words above. It was
  // found by hand, one line below a claim a pattern DID catch, and the twin of
  // a claim we just fixed by hand is exactly what a guard is for. A proxy shows
  // no tick graph (Dashboard.tsx's PROXY_TICK_NOTE) and neither does
  // Vanilla/Fabric below 1.20.3. Both directions, because copy writes it both
  // ways.
  // Scoped to the SHOWING sense on purpose. "a node-level dashboard can look
  // healthy while every server on it ticks at 14 TPS" (content/blog/
  // what-is-tps-and-mspt.md) is a true sentence about an oversold node, and a
  // pattern that reddens it would be teaching people to route around the
  // guard. What is false is the claim that we DISPLAY a metric for every
  // server, in either word order.
  { re: /\bevery server\b[^.]{0,15}\b(?:shows?|gets?|has|have|displays?)\b[^.]{0,30}\b(?:TPS|MSPT|tick metrics|tick graph|live graph)\b|\b(?:TPS|MSPT|tick metrics|tick graph|live graph)\b[^.]{0,30}\b(?:on|for) every server\b/i,
    why: "a proxy has no world tick and pre-1.20.3 Vanilla/Fabric report none — we do not show tick metrics for 'every server'; scope it the way the rest of the copy does ('for every core that reports them')" },
  { re: /\bderiv\w*\b[^.]{0,60}\b(?:tick time|tick rate|MSPT)\b/i,
    why: "TPS is no longer derived from tick time — it is counted off the world's own tick counter (ADR-0060). min(target, 1000/avgMspt) printed 20.0 on a server measured at 17.55" },
  { re: /\b(?:TPS|tick rate)\b[^.]{0,60}\bderiv/i,
    why: "TPS is no longer derived from anything — it is measured (ADR-0060)" },
  { re: /\blabelled as derived\b/i,
    why: "the panel's 'derived from tick time' note is gone with the formula (ADR-0060)" },
  // The claim form the FINAL review found in six places: naming Paper/Purpur as
  // a core we count the tick counter on, with no version floor attached. It is
  // false below Minecraft 1.20.3 and reachable today — collector.go's flavorFor
  // sends PAPER/PURPUR to "paper" (their own /tps, TPS_SOURCE_CORE, no counter)
  // whenever tickCommandAvailable(version) is false, and web/lib/minecraft.ts's
  // version list is the live Mojang release manifest, so 1.20.1 is one dropdown
  // pick away.
  //
  // The tempered class is the whole rule: `(?!1\.20\.3)[^.]` walks from a core
  // name to "tick counter" but refuses to cross the floor or a sentence end. So
  // the house form ("On Paper, Purpur, Vanilla and Fabric FROM MINECRAFT 1.20.3
  // the rate is counted off the world's own tick counter") passes, and dropping
  // the four words that make it true turns it red. 120 characters is the
  // measured budget: the longest true span between a core name and the counter
  // phrase in the corpus today is under 90.
  //
  // What it does NOT catch, stated so nobody mistakes green for proof: an
  // ANAPHOR. web/app/(marketing)/free/page.tsx said "on Paper and Purpur. On
  // Vanilla it works from Minecraft 1.20.3. On all three we count the world's
  // own tick counter" — the same false claim, with the core names two sentences
  // away behind "all three", and no regex resolves that. It was found by hand
  // and fixed by rewriting it INTO this pattern's reach; a reviewer must still
  // read the sentence.
  { re: /\b(?:Paper|Purpur)\b(?:(?!1\.20\.3)[^.]){0,120}?\btick counter\b/i,
    why: "Paper/Purpur are counted off the world tick counter only FROM Minecraft 1.20.3 — below it flavorFor routes them to their own /tps (TPS_SOURCE_CORE). Name the floor in the same clause as the cores, the way the landing page and web/README do" },
  // ModsManager.tsx's provenance() labels state a mechanism ("the latest
  // compatible build is installed on start") instead of promising an outcome,
  // on purpose: an unpinned version can also resolve to a build that fails to
  // start — a CurseForge plugin with no matching version once killed a
  // production server before Java came up. "Auto-updates"/"stays up to date"
  // tells only the half of that story that sounds good. Until this rule, the
  // only thing stopping the phrasing from coming back was one local test in
  // mods-manager.test.tsx, which guards ModsManager and nothing else this
  // phrase could appear in (landing copy, docs, FAQ).
  { re: /\bauto-updat\w*\b|\bupdates? itself\b|\bautomatically updat\w*\b|\bstays? up to date\b/i,
    why: "an unpinned catalog install can also resolve to a build that fails to start (a CurseForge plugin with no matching version once killed a production server before Java came up) — promising it auto-updates or stays up to date tells only half of that" },
  // /free sold "a dedicated core that's yours alone" in its title, lead and
  // cards, and outreach copy repeated it. Admission reserves a CPU SHARE per
  // server (the tier's baseline, lifecycle.CPUTiers) — since model B R3
  // (docs/ops/fleet.md, 2026-09-09) 0.25 core for a 2 GB server, bursting
  // best-effort to 1.0. Removed 2026-09-23 (B16).
  { re: /\bdedicated\s+cores?\b/i,
    why: "a server gets a reserved CPU share (its tier's baseline — 0.25 core at 2 GB since model B R3), never a whole dedicated core" },
  // The same claim with a word in the gap, which the rule above cannot see:
  // /compare/aternos kept "20 hours a month on a dedicated EU core" and "capped
  // hours, dedicated everything" after /free and the Free card had dropped
  // "dedicated core" (found in B16's second review round). "dedicated to the
  // core …" is an idiom, not a claim, and stays out.
  { re: /\bdedicated\s+(?!to\b)(?:[\w-]+\s+){1,2}cores?\b|\bdedicated\s+everything\b/i,
    why: "a server gets a reserved CPU share (its tier's baseline — 0.25 core at 2 GB since model B R3), never a whole dedicated core, whatever word sits in between" },
  // /developers, the dev-loop post and outreach copy promised a redeploy "on
  // every save". truetick dev watches the BUILT jar (cli/src/commands/dev.ts,
  // project.artifact); saving a source file does nothing until a build runs.
  { re: /\bon\s+(?:every|each)\s+save\b/i,
    why: "truetick dev redeploys when the built jar changes, not when a source file is saved (cli/src/commands/dev.ts)" },
  // /pricing's FAQ priced flat as "RAM × month", while flat is charged the
  // monthly rate ÷ 30 for each UTC day it runs (internal/billing/proration.go
  // DailyMicros, flat.go) and a stopped day costs nothing; the landing FAQ said
  // "we bill active GB-hours" under every plan (delta review F9). Only a
  // sentence that scopes the GB-hours to metered may say it.
  { re: /\bRAM\s*[×x*]\s*(?:a\s+|the\s+|one\s+|per\s+)?months?\b/i,
    why: "flat is charged per UTC day it runs — the monthly rate ÷ 30 for each day, a day it stays stopped isn't charged (internal/billing/proration.go DailyMicros) — never RAM × month" },
  { re: /(?<!\bmetered\b[^.]{0,80})\bwe\s+(?:bill|charge)\s+(?:for\s+)?(?:the\s+|your\s+)?active\s+GB-hours?\b(?![^.]{0,60}\bmetered\b)/i,
    why: "only metered bills active GB-hours; flat is billed per UTC day it runs (internal/billing/flat.go) and free never draws on the wallet — scope the GB-hours to metered" },
  // The note under the calculator on the landing and /minecraft-server-cost,
  // and under /pricing's flat price table, said "final billing is metered per
  // active GB-hour" (delta review F9, round 1). 0358d149 had already given the
  // pricing cards one rule per paid plan.
  { re: /\bfinal\s+billing\s+is\s+metered\b/i,
    why: "only metered bills per active GB-hour; flat is billed per UTC day it runs (internal/billing/flat.go) — name each paid plan's rule: \"Metered bills active GB-hours; Flat bills each UTC day a server runs.\"" },
  // The Settings help said alerts go out only "on a node that sends alerts
  // (not every node does yet …)" after B12 made control compute the owner's
  // alerts for servers on every node (internal/clustersvc/controlserver.go
  // SetAlerter, SetStartHooks). 8e2a0750 dropped one such qualifier and missed
  // its twin a few paragraphs down (delta review F3).
  { re: /\bnodes?\s+that\s+(?:sends?|posts?|fires?)\s+(?:owner\s+|Discord\s+)?alerts?\b|\balerts?\b[^.]{0,80}\bnot\s+(?:yet\s+)?(?:on\s+)?every\s+node\b|\bnot\s+(?:yet\s+)?(?:on\s+)?every\s+node\b[^.]{0,60}\balerts?\b/i,
    why: "the owner's alerts are computed on control for servers on every node (internal/clustersvc/controlserver.go SetAlerter, SetStartHooks) — the only limit is live tick metrics: a Velocity proxy and Vanilla/Fabric before 1.20.3 report none" },
];

// PUBLISHED_ROOTS is every place we publish words to somebody outside this
// repo. It has grown twice under review, both times because a claim survived
// in a surface nobody had thought of as "copy":
//
//   - docs-site (docs.truetick.gg) held the worst instance of the retired
//     claim — /guides/agents told agents to RESTART a server on
//     `m.tps < 18`, which on an unmeasured sample restarts a healthy one —
//     and the banned "per GB-second" phrasing from the 15-day incident.
//   - The three package READMEs are the npm landing pages for @truetick/sdk,
//     @truetick/cli and @truetick/mcp. sdk/README.md was carrying an ungated
//     `.tps` print, a `metrics.series` field its own types do not define, and
//     a stale field list — the same items already fixed twice elsewhere.
//
// The pattern in both cases is that the guard certified the surface it
// happened to look at. A README published to a registry is copy; treat any
// new publishing target the same way.
// Roots outside web/ must not be "inert" in scripts/ci-verified-on-develop.sh,
// or CI on main would skip this test on a promote that only changed them.
const PUBLISHED_ROOTS = [
  path.join(process.cwd(), "content"),
  path.join(process.cwd(), "app", "(marketing)"),
  path.join(process.cwd(), "lib"),        // faq-data.ts — where the twin resize claim lived
  path.join(process.cwd(), "components"), // landing/** renders on the marketing pages
  path.join(process.cwd(), "app", "llms.txt"), // crawler-facing, was unguarded
  path.join(process.cwd(), "app", "dashboard"), // in-panel copy (e.g. "start the server to see live metrics")
  path.join(process.cwd(), "..", "docs-site", "pages"), // docs.truetick.gg — public developer docs
  path.join(process.cwd(), "..", "sdk", "README.md"),   // npm landing page for @truetick/sdk
  path.join(process.cwd(), "..", "cli", "README.md"),   // npm landing page for @truetick/cli
  path.join(process.cwd(), "..", "mcp", "README.md"),   // npm landing page for @truetick/mcp
  path.join(process.cwd(), "..", "cli", "src"),         // what the CLI prints (init's cost notice, errors)
  path.join(process.cwd(), "..", "mcp", "src"),         // tool descriptions an agent reads and repeats
  path.join(process.cwd(), "README.md"),                // the repo's most-opened README
  path.join(process.cwd(), "..", "tickwait", "README.md"), // TickWait's page on GitHub, Modrinth, Hangar
];

// Every root, named. Five of these could be deleted with the suite still green
// until this existed, INCLUDING app/(marketing) — the most-visited surface we
// have — because the coverage assertions only ever pinned whichever roots the
// previous round had just added. A walk nobody asserts is a walk that shrinks
// by accident.
const REQUIRED_ROOT_MARKERS: [label: string, marker: string][] = [
  ["marketing content", path.join("web", "content")],
  ["marketing routes", path.join("web", "app", "(marketing)")],
  ["faq-data and lib copy", path.join("web", "lib")],
  ["landing components", path.join("web", "components")],
  ["llms.txt", path.join("web", "app", "llms.txt")],
  ["in-panel copy", path.join("web", "app", "dashboard")],
  ["developer docs", path.join("docs-site", "pages")],
  ["@truetick/sdk README", path.join("sdk", "README.md")],
  ["@truetick/cli README", path.join("cli", "README.md")],
  ["@truetick/mcp README", path.join("mcp", "README.md")],
  ["web README", path.join("web", "README.md")],
  // The CLI's terminal output and the MCP server's tool descriptions ship in
  // npm tarballs that can't be replaced once published. `truetick init
  // --create` printed "idle = scale-to-zero = free" while only cli/README.md
  // was walked (delta review F7).
  ["CLI output", path.join("cli", "src")],
  ["MCP tool text", path.join("mcp", "src")],
  // The TickWait plugin's README is its public page on GitHub, Modrinth and
  // Hangar (ADR-0105) — copy that leaves the repo like the npm READMEs above.
  ["TickWait README", path.join("tickwait", "README.md")],
];

// walkDocs collects .md/.mdx/.ts/.tsx under each root. A root may be a single
// FILE (the READMEs above), which is why this stats rather than assuming a
// directory — silently skipping a file-shaped root is how a widened walk ends
// up not actually widening anything.
function walkDocs(roots: string[], exts: RegExp): string[] {
  const out: string[] = [];
  const visit = (p: string) => {
    if (!fs.existsSync(p)) return;
    if (fs.statSync(p).isDirectory()) {
      for (const e of fs.readdirSync(p)) visit(path.join(p, e));
    } else if (exts.test(path.basename(p))) {
      out.push(p);
    }
  };
  roots.forEach(visit);
  return out;
}

function copyFiles(): string[] {
  return walkDocs(PUBLISHED_ROOTS, /\.(md|mdx|tsx?)$/);
}

// EXEMPT_PHRASES are the scoped forms that read like an absolute but are true,
// masked out before matching. Today there is one: two notes say MSPT is real
// "on every tick-live point", which holds because MSPT and the live flag are
// set from ONE tickStats result (internal/serverstats/collector.go — `sample.
// MSPT, sample.MSPTp95 = res.MSPT, res.P95` immediately followed by `sample.
// TickStatus, sample.TargetTPS, sample.TickLive = res.Status, res.Target,
// true`), and a response with no mean errors out (parse.go, "no mean tick time
// in %q") before either is set. Wherever a point IS tick-live, MSPT is real on
// it.
//
// Masking rather than a lookahead in the pattern, for two reasons:
//
//  1. The exemption is the NOTE'S OWN FORM, not the token "tick-live". A
//     lookahead on the token would bless "MSPT on every tick-live dashboard"
//     and anything else somebody appends the magic word to.
//  2. A lookahead only silences the occurrence it sits on. "MSPT is real on
//     every tick-live point and on every core." would pass: the first `on
//     every` is skipped and the second, false one is past the pattern's
//     25-character window. Replacing the phrase with a SHORT marker keeps the
//     metric word in place and pulls anything that follows back INTO the
//     window, so the second clause is caught. The marker is deliberately
//     short for exactly that reason, and the budget is measurable rather than
//     a matter of taste: "MSPT is real " is 13 characters, " and " is 5, and
//     the pattern's window is 25 — so a marker of 11 characters or fewer keeps
//     that twin red, and 12 lets it through. `[ok]` is 4. The test below is
//     what actually enforces this; the arithmetic is here so the next person
//     knows why it fails if they lengthen the marker.
const EXEMPT_PHRASES: { re: RegExp; mark: string; why: string }[] = [
  { re: /\bon every tick-live point\b/gi, mark: "[ok]",
    why: "MSPT and TickLive are set from one tickStats result — see above" },
  // A competitor's own words, quoted and linked in its /compare row: the
  // "dedicated … cores" rule below exists to stop US claiming a whole core, and
  // hard rule 10 wants their claims quoted verbatim from the first-party page.
  // Only this exact quoted form is masked; our own copy is still read in full.
  { re: /\bticks "dedicated CPU cores"/gi, mark: "[q]",
    why: "BisectHosting's own comparison table (bisecthosting.com/bisectone), quoted and linked in /compare/bisecthosting" },
];

// readCopy reads a file the way a READER meets it, not the way the bytes sit
// on disk: a hard-wrapped sentence is one sentence, so every run of whitespace
// collapses to a single space before any pattern is applied.
//
// Without this the guard is defeated by pressing Enter. web/README.md carried
// "the panel derives the rate from measured tick\ntime on the `tick` cores"
// through an entire review round: the phrase pattern looks for `deriv…` within
// 60 characters of "tick time", the newline split "tick time" in two, and a
// regex over raw bytes cannot see across it. Prose is reflowed by editors and
// by prettier for reasons that have nothing to do with the claim, so where the
// line ends must not decide whether a claim is caught.
//
// Only the PHRASE rules normalise. The snippet rules further down split on
// fenced blocks and drop comment LINES, so they need the line structure intact.
const normalizeCopy = (text: string) =>
  EXEMPT_PHRASES.reduce((s, { re, mark }) => s.replace(re, mark), text.replace(/\s+/g, " "));

const readCopy = (file: string) => normalizeCopy(fs.readFileSync(file, "utf8"));

describe("public copy carries no claim we've already been burned by", () => {
  const files = copyFiles();

  it("has copy to check", () => {
    expect(files.length).toBeGreaterThan(20);
  });

  // One assertion per root, so dropping ANY of them turns the suite red —
  // not just the ones added most recently.
  for (const [label, marker] of REQUIRED_ROOT_MARKERS) {
    it(`walks ${label}`, () => {
      expect(
        files.some(f => f.includes(marker)),
        `${marker} is a surface we publish to and must stay in PUBLISHED_ROOTS`,
      ).toBe(true);
    });
  }

  for (const { re, why } of FORBIDDEN) {
    it(`no copy says ${re}`, () => {
      const hits = files.filter(f => re.test(readCopy(f)));
      expect(hits, `${why}\nfound in:\n${hits.join("\n")}`).toEqual([]);
    });
  }

  // Both sides of the normalisation, asserted rather than assumed.
  //
  // Side one: the escape that actually happened. The literal below is the text
  // that sat in web/README.md, line break and all.
  // The dedicated-core family, both sides: the two forms /compare/aternos
  // carried past the first rule, and the idiom that must stay green.
  it("catches a dedicated core with a word in the gap, and leaves 'dedicated to the core' alone", () => {
    for (const s of ["20 hours a month on a dedicated EU core", "capped hours, dedicated everything", "a dedicated CPU core"]) {
      expect(FORBIDDEN.some(({ re }) => re.test(normalizeCopy(s))), s).toBe(true);
    }
    for (const s of ["a team dedicated to the core problem", "a reserved CPU share, never oversold"]) {
      expect(FORBIDDEN.filter(({ re }) => re.test(normalizeCopy(s))).map(({ re }) => String(re)), s).toEqual([]);
    }
  });

  // The two billing forms the FAQ shipped (delta review F9), and the scoped
  // truths beside them that must stay green.
  it("catches flat priced as RAM × month and GB-hours billed on every plan, and leaves the scoped forms alone", () => {
    for (const s of [
      "No. The price is RAM × time awake (metered) or RAM × month (flat).",
      "Top up your wallet by card via Paddle (our merchant of record), then we bill active GB-hours from that balance.",
      "Top up your wallet by card via Paddle; we bill active GB-hours.",
      "Pricing estimate (USD) — not a quote; final billing is metered per active GB-hour.",
      "Metered is $0.012/active GB-hour — a 4 GB server awake 5 h/day costs far less than flat. Estimate, not a quote; final billing is metered per active GB-hour.",
    ]) {
      expect(FORBIDDEN.some(({ re }) => re.test(normalizeCopy(s))), s).toBe(true);
    }
    for (const s of [
      "On metered the price is RAM × time awake; on flat it's RAM × each UTC day the server runs, at $0.10 per GB a day.",
      "Pricing estimate (USD) — not a quote. Metered bills active GB-hours; Flat bills each UTC day a server runs.",
      "On metered, we bill active GB-hours; on flat, each UTC day it runs.",
      "then your paid servers draw that balance down — metered per active GB-hour, flat per UTC day it runs.",
    ]) {
      expect(FORBIDDEN.filter(({ re }) => re.test(normalizeCopy(s))).map(({ re }) => String(re)), s).toEqual([]);
    }
  });

  // The alert qualifier the Settings help kept (delta review F3), and the true
  // sentences about alerts and nodes that must stay green.
  it("catches alerts scoped to some nodes, and leaves the tick-metrics limit alone", () => {
    for (const s of [
      "on a node that sends alerts (not every node does yet — see [Alerts](#alerts)) it's live in time for the next stats sample",
      "Discord alerts are not yet on every node.",
    ]) {
      expect(FORBIDDEN.some(({ re }) => re.test(normalizeCopy(s))), s).toBe(true);
    }
    for (const s of [
      "The tick-rate posts need live tick metrics: a server whose core reports none — a Velocity proxy, or Vanilla and Fabric before Minecraft 1.20.3 — never gets one however it runs.",
      "for a server whose core reports live tick metrics (see [Alerts](#alerts)) it's live in time for the next stats sample",
      "Not every node has a free pool.",
    ]) {
      expect(FORBIDDEN.filter(({ re }) => re.test(normalizeCopy(s))).map(({ re }) => String(re)), s).toEqual([]);
    }
  });

  it("catches a forbidden phrase that a line break split in two", () => {
    const wrapped = "the panel derives the rate from measured tick\ntime on the `tick` cores";
    expect(FORBIDDEN.some(({ re }) => re.test(wrapped)), "raw bytes: the newline is what used to hide it").toBe(false);
    expect(FORBIDDEN.some(({ re }) => re.test(normalizeCopy(wrapped))), "normalised: the guard must see one sentence").toBe(true);
  });

  // Side two: normalisation must not redden text that is TRUE. Two notes say
  // MSPT is real "on every tick-live point" — correct, because MSPT and the
  // live flag are set from one tickStats result and a core that prints no mean
  // errors out before either is set (see the exemption's own comment above).
  // Neither note was hidden from the pattern by anything but its line break:
  // Dashboard.tsx wraps between "on" and "every", so the literal "on every" is
  // not in the bytes at all, and PublicStatus.tsx wraps between "is" and
  // "real", pushing "on every" past the 25-character window on indentation
  // alone. This reads the real files: a reworded note that no longer needs the
  // exemption should turn this red rather than quietly leave it untested.
  it("leaves the two true 'on every tick-live point' notes green", () => {
    // Unmasked (whitespace-normalised only), because readCopy is where the
    // masking happens and this is the search for what it must cover.
    const unmasked = (f: string) => fs.readFileSync(f, "utf8").replace(/\s+/g, " ");
    const scoped = files.filter(f => /MSPT is real on every tick-live point/.test(unmasked(f)));
    expect(
      scoped.map(f => path.basename(f)).sort(),
      "EXEMPT_PHRASES is aimed at these two notes",
    ).toEqual(["Dashboard.tsx", "PublicStatus.tsx"]);
    for (const f of scoped) {
      const src = readCopy(f);
      expect(FORBIDDEN.filter(({ re }) => re.test(src)).map(({ re }) => String(re))).toEqual([]);
    }
  });

  // The `every server` rule, both sides, because it is the one pattern here
  // that had to be NARROWED to stay honest. The false line is the promo shot's,
  // fixed by hand before this rule existed; the true one is a sentence about an
  // oversold node that a wider version of the rule reddened. A mutation proved
  // both once, but mutations do not live in the repo — this does, so a later
  // edit cannot hollow the regex out and leave the suite green.
  it("catches a metric claimed for every server, and leaves the oversold-node sentence alone", () => {
    const falseClaim = "Every server shows its own live graph — proof, not promises.";
    const trueClaim = "A node-level dashboard can look healthy while every server on it ticks at 14 TPS.";
    expect(
      FORBIDDEN.some(({ re }) => re.test(normalizeCopy(falseClaim))),
      "a proxy and pre-1.20.3 Vanilla/Fabric show no tick graph — this must not pass",
    ).toBe(true);
    expect(
      FORBIDDEN.filter(({ re }) => re.test(normalizeCopy(trueClaim))).map(({ re }) => String(re)),
      "this one is TRUE — it is about an oversold node, not about our coverage — and must stay green",
    ).toEqual([]);
  });

  // The leak a lookahead would have left open, and the reason EXEMPT_PHRASES
  // masks instead. An exemption must clear ONE phrase, not the sentence it
  // sits in: append a second, false universal and the guard must still fire.
  it("an exempted note does not shelter a second universal in the same sentence", () => {
    const noteAlone = "MSPT is real on every tick-live point, so it plots the whole window.";
    const noteWithTwin = "MSPT is real on every tick-live point and on every core.";
    expect(
      FORBIDDEN.filter(({ re }) => re.test(normalizeCopy(noteAlone))).map(({ re }) => String(re)),
      "the scoped note by itself is true and must stay green",
    ).toEqual([]);
    expect(
      FORBIDDEN.some(({ re }) => re.test(normalizeCopy(noteWithTwin))),
      "'and on every core' is false and must be caught even next to the exempt phrase",
    ).toBe(true);
  });

  // The version-floor rule, both sides, on REAL bytes. The false string is what
  // /compare/dathost.md, /compare/godlike.md, /compare/hostinger.md,
  // faq-data.ts and llms.txt all shipped until the final review; the true one is
  // the same sentence with the four words that make it true. Permanent, because
  // a mutation proves a pattern once and then leaves the repo with it.
  it("catches a tick-counter claim about Paper with no version floor, and leaves the qualified form alone", () => {
    const falseClaim =
      "On Paper, Purpur, Vanilla and Fabric the rate is counted off the world's own tick counter, not inferred from tick time";
    const trueClaim =
      "On Paper, Purpur, Vanilla and Fabric from Minecraft 1.20.3 the rate is counted off the world's own tick counter, not inferred from tick time";
    expect(
      FORBIDDEN.some(({ re }) => re.test(normalizeCopy(falseClaim))),
      "Paper/Purpur below 1.20.3 are NOT counted off the tick counter (flavorFor routes them to /tps) — this must not pass",
    ).toBe(true);
    expect(
      FORBIDDEN.filter(({ re }) => re.test(normalizeCopy(trueClaim))).map(({ re }) => String(re)),
      "the qualified house form is true and must stay green, or the rule just bans the claim outright",
    ).toEqual([]);
  });

  // The other true shape in the corpus: the counter phrase FIRST, the core list
  // and its floor after (web/README.md). Pinned because a wider version of the
  // rule — one that also walked backwards from "tick counter" — reddened it, and
  // a guard that cannot express a true sentence teaches people to route around it.
  it("leaves a counter claim that names its floor after the cores alone", () => {
    const trueClaim =
      "TPS counted off the world's own tick counter (`time query gametime`) on Paper, Purpur, Vanilla and Fabric from Minecraft 1.20.3, while Forge, NeoForge, Pumpkin and Paper/Purpur below 1.20.3 report their own rate";
    expect(
      FORBIDDEN.filter(({ re }) => re.test(normalizeCopy(trueClaim))).map(({ re }) => String(re)),
    ).toEqual([]);
  });

  // The Plugins/Mods section header (web/app/dashboard/servers/[id]/page.tsx)
  // used to assert "pinned — upgrades only when you choose" directly above the
  // row list. Every catalog row on the fleet has an empty version_spec (77/77,
  // same measurement provenance() in ModsManager.tsx cites), so nothing is
  // pinned and nothing waits on the customer — the header was false, and once
  // the rows started telling the truth per-row it contradicted them in the
  // same viewport. No test file renders this page directly (it's an async
  // Server Component behind session + a dozen API mocks), so this pins the
  // fixed header the way the guard already pins several other single-file
  // regressions above: read the real source, assert the retired string is
  // gone.
  it("the plugins/mods section header does not claim fleet-wide pinning", () => {
    const src = fs.readFileSync(
      path.join(process.cwd(), "app", "dashboard", "servers", "[id]", "page.tsx"),
      "utf8",
    );
    expect(src).not.toMatch(/pinned — upgrades only when you choose/);
  });
});

// ─── Free-tier retention (hon-01; final review copy:F11) ─────────────────────
// A free server does get deleted. internal/api/freereaper.go backs up and
// removes a hibernated free server nobody has started for freeReapAfter, after
// one warning email at freeReapWarnAfter, and cmd/controlplane/main.go runs
// that sweep daily on control. The idle clock is last_active_at, which only a
// transition to running bumps (internal/store/query.sql SetServerState), so a
// free server asleep until the 1st because its hours ran out is counting down
// too. While it ran, /free's FAQ said "Nothing is deleted", /free said "come
// back next month", and /compare/tickhosting listed "Nothing to keep alive"
// and "nothing to renew" as advantages over a host whose renewal it linked —
// the /compare/exaroton incident class (hard rules 5 and 10). Until the
// founder rules on D01, these forms stay out of every published surface, and
// the disclosure that replaced them carries the reaper's own numbers.
const REAPER_GO = path.join(process.cwd(), "..", "internal", "api", "freereaper.go");

// Days in `const <name> = N * 24 * time.Hour`, or null when the file or the
// constant is gone.
function reaperDays(name: string): number | null {
  if (!fs.existsSync(REAPER_GO)) return null;
  const m = new RegExp(`\\b${name}\\s*=\\s*(\\d+)\\s*\\*\\s*24\\s*\\*\\s*time\\.Hour\\b`).exec(
    fs.readFileSync(REAPER_GO, "utf8"),
  );
  return m ? Number(m[1]) : null;
}

const REAPED =
  "a free server nobody wakes for 30 days is backed up and removed (internal/api/freereaper.go freeReapAfter) — say that, don't promise the server waits";

// Removal waits for the warning: ReapUnusedFreeServers removes a server only
// once its warning email went out at least freeReapWarnLead (3 days) earlier,
// and a warning that can't be sent blocks removal (internal/api/freereaper.go,
// freeReapDue). Copy that says removal does NOT wait for it is now a false
// claim about our own behaviour.
const WAITS =
  "removal waits for the warning: a free server is removed only once its warning email went out at least 3 days earlier (internal/api/freereaper.go freeReapDue) — never say removal doesn't wait for it";

const RETENTION: { re: RegExp; why: string }[] = [
  { re: /\bnothing\s+(?:is|gets|will\s+be)\s+(?:ever\s+)?(?:deleted|removed|wiped)\b/i, why: REAPED },
  { re: /\bnothing\s+to\s+(?:keep\s+alive|renew)\b/i, why: REAPED },
  { re: /\bno\s+renewal\s+timer\b/i, why: REAPED },
  { re: /\bnone\s+of\s+the\s+upkeep\b|\bno\s+upkeep\b/i, why: REAPED },
  { re: /\bcome\s+back\s+next\s+month\b/i, why: REAPED },
  { re: /\bremoval\s+(?:does\s+not|doesn['’]t)\s+wait\b|\bwe\s+try\s+to\s+email\s+(?:you\s+)?(?:a\s+)?warning\b/i, why: WAITS },
  // /free headlined "Your hours run out. Your world doesn't." directly above
  // the reap rule, and told owners to "wake it at least every 30 days" — which
  // a server whose hours ran out can't do: every wake is refused until the 1st
  // (ErrFreeGrantExhausted) while its idle days keep counting from the last
  // start (delta review F4).
  // TSX spells the apostrophe as an entity ("doesn&apos;t"), and readCopy
  // reads source, not the rendered page.
  { re: /\brun\s+out\.?\s+your\s+world\s+(?:does\s+not|doesn(?:['’]|&apos;|&#39;|&rsquo;)t)\b/i, why: REAPED },
  { re: /\bwake\s+it\s+at\s+least\s+(?:once\s+)?every\b/i,
    why: "a free server whose hours ran out can't be woken until the 1st, and that sleep counts toward the reaper's 30 days (internal/api/freereaper.go) — waking it on a schedule isn't always possible, so don't offer it as the way to keep it" },
];

describe("free-tier copy never promises a server that waits forever (the reaper runs)", () => {
  const files = copyFiles();

  it("the reaper these rules answer to is still in the code", () => {
    // If D01 retires the reaper, retire RETENTION and web/lib/free-reap.ts with
    // it; if the constants were renamed, re-aim this parse.
    expect(reaperDays("freeReapAfter"), `${REAPER_GO}: freeReapAfter`).not.toBeNull();
    expect(reaperDays("freeReapWarnAfter"), `${REAPER_GO}: freeReapWarnAfter`).not.toBeNull();
  });

  for (const { re, why } of RETENTION) {
    it(`no copy says ${re}`, () => {
      const hits = files.filter(f => re.test(readCopy(f)));
      expect(hits, `${why}\nfound in:\n${hits.join("\n")}`).toEqual([]);
    });
  }

  // Both sides on literals: the retired forms exactly as they shipped, and the
  // true sentences a wider rule would have reddened (audit rows really are
  // never deleted; a PAID server really isn't deleted when its balance runs
  // out — the free reaper only ever looks at plan "free", and the paid one
  // (internal/api/idlereaper.go) at days nobody started it, never the balance).
  it("catches every form that shipped, and leaves the disclosure and unrelated true sentences alone", () => {
    for (const s of [
      "Your server sleeps until the 1st. Nothing is deleted or throttled.",
      "Nothing to keep alive. A free server here has no renewal timer.",
      "There is nothing to renew and there are no ads",
      "TrueTick free: much less of it, and none of the upkeep.",
      "→ Keep it free come back next month, hours reset",
      "a free server nobody wakes for 30 days is backed up and removed — we try to email a warning at 27 days, but removal doesn't wait for it",
      "backed up and removed (we try to email a warning at 27 days; removal doesn't wait for it); no ads",
    ]) {
      expect(RETENTION.some(({ re }) => re.test(normalizeCopy(s))), s).toBe(true);
    }
    for (const s of [
      "No renewal clicks — but a free server nobody wakes for 30 days is backed up and removed — we email a warning at 27 days, and removal waits at least 3 days after that email.",
      "join the waitlist and we'll email you the second one opens",
      "there is no 30-day cutoff anywhere in the retention logic, and rows are never deleted.",
      "Here a paid server costs nothing while it's asleep and isn't deleted when your balance runs out.",
    ]) {
      expect(RETENTION.filter(({ re }) => re.test(normalizeCopy(s))).map(({ re }) => String(re)), s).toEqual([]);
    }
  });

  // /free's conversion band (delta review F4): its headline promised the world
  // outlives the hours, and its "Keep it free" line offered a wake schedule an
  // owner whose hours ran out can't keep.
  it("catches the world-outlives-the-hours headline and the wake-schedule advice, and leaves the rule alone", () => {
    for (const s of [
      "Your hours run out. Your world doesn't.",
      "<h3>Your hours run out. Your world doesn&apos;t.</h3>",
      "→ Keep it free hours reset on the 1st; wake it at least every 30 days",
    ]) {
      expect(RETENTION.some(({ re }) => re.test(normalizeCopy(s))), s).toBe(true);
    }
    for (const s of [
      "Your hours run out. Here's what happens next.",
      "→ Keep it free hours reset on the 1st; a free server nobody wakes for 30 days — the sleep after its hours run out included — is removed; a paid plan keeps it",
      "A player connecting wakes it back up.",
    ]) {
      expect(RETENTION.filter(({ re }) => re.test(normalizeCopy(s))).map(({ re }) => String(re)), s).toEqual([]);
    }
  });

  // The TS mirror every .ts/.tsx surface interpolates from.
  it("web/lib/free-reap.ts states the reaper's own day counts", () => {
    expect(FREE_REAP_AFTER_DAYS).toBe(reaperDays("freeReapAfter"));
    expect(FREE_REAP_WARN_DAYS).toBe(reaperDays("freeReapWarnAfter"));
    expect(FREE_REAP_RULE).toBe(
      `a free server nobody wakes for ${reaperDays("freeReapAfter")} days is backed up and removed; we email a warning at ${reaperDays("freeReapWarnAfter")} days, and removal waits at least ${reaperDays("freeReapAfter")! - reaperDays("freeReapWarnAfter")!} days after that email`,
    );
  });

  // A disclosure typed out by hand (markdown can't interpolate) must quote the
  // reaper's own numbers, not the ones it had when the page was written.
  it("every hand-typed disclosure quotes the reaper's own day counts", () => {
    const after = reaperDays("freeReapAfter");
    const warn = reaperDays("freeReapWarnAfter");
    const wrong: string[] = [];
    for (const f of files) {
      const text = readCopy(f);
      for (const m of text.matchAll(/\bnobody wakes for (\d+) days\b/gi)) {
        if (Number(m[1]) !== after) wrong.push(`${f}: "${m[0]}" (freeReapAfter is ${after} days)`);
      }
      for (const m of text.matchAll(/\bwarning at (\d+) days\b/gi)) {
        if (Number(m[1]) !== warn) wrong.push(`${f}: "${m[0]}" (freeReapWarnAfter is ${warn} days)`);
      }
      // "removal waits at least 3 days after that email": freeReapWarnLead.
      for (const m of text.matchAll(/\bat least (\d+) days after\b/gi)) {
        if (Number(m[1]) !== after! - warn!) wrong.push(`${f}: "${m[0]}" (freeReapWarnLead is ${after! - warn!} days)`);
      }
    }
    expect(wrong).toEqual([]);
  });

  // The copy derives the lead as after - warn (web/lib/free-reap.ts). That is
  // only the reaper's lead while freeReapWarnLead is defined the same way —
  // an independent Go value would leave every "at least 3 days" stale.
  it("the reaper's warning lead is still freeReapAfter - freeReapWarnAfter", () => {
    expect(fs.readFileSync(REAPER_GO, "utf8")).toMatch(/\bfreeReapWarnLead\s*=\s*freeReapAfter\s*-\s*freeReapWarnAfter\b/);
  });

  // Where the retired claims stood, the rule has to stand now: a compare page
  // that sells "no renewal clicks" without it is the same page again.
  // Since the free plan ended (FREE_PLAN_ENDED, 2026-11-05) the page sells no
  // TrueTick free tier at all and says it ended. The rule stays bound to the
  // claim: should the page ever sell "no renewal clicks" again, it has to
  // carry the reaper rule with it.
  it("/compare/tickhosting states the rule where it sells no renewals", () => {
    const page = readCopy(path.join(process.cwd(), "content", "compare", "tickhosting.md"));
    if (FREE_PLAN_ENDED) expect(page).toMatch(/ended on November 5, 2026/);
    if (!/no renewal (?:clicks|button)/i.test(page)) return;
    expect(page).toMatch(/nobody wakes for 30 days is backed up and removed/);
    expect(page).toMatch(/warning at 27 days/);
    expect(page).toMatch(/removal waits at least 3 days after that email/);
  });

  // Review 2026-11-07: the check above only fires on "no renewal clicks", so a
  // free-tier pitch in other words would pass while the "ended" line stays. No
  // compare page may send a reader to a free server we no longer offer.
  it("no compare page pitches a TrueTick free server once the plan has ended", () => {
    if (!FREE_PLAN_ENDED) return;
    const dir = path.join(process.cwd(), "content", "compare");
    for (const f of fs.readdirSync(dir).filter(n => n.endsWith(".md"))) {
      const page = readCopy(path.join(dir, f));
      expect(page, `${f}: points at a free tier that ended`).not.toMatch(/\]\(\/free\)|free (?:server|tier) is open|free pool|waitlist/i);
    }
  });
});

// A separate rule, and a stricter one: our published example code must not
// teach consumers to read `tps` without checking `tpsSource`. `live` gates tick
// data (MSPT, players), NOT specifically a TPS reading — a server on its first
// poll after a wake is live with tps === 0 as a ZERO VALUE. Every snippet that
// branched on `m.live && m.tps < N` therefore fired on a healthy server, and in
// /guides/agents the documented reaction to that branch was to RESTART it.
// That is a defect we published as advice, so it gets its own guard.
describe("published code samples gate TPS on tpsSource, not on `live`", () => {
  // BOTH publishing surfaces. The first version of this block walked only
  // docs-site/pages, and a snippet in web/content/blog/live-dev-loop-for-
  // minecraft-plugins.md printed `metrics.tps` unconditionally right through
  // it — in a file whose prose the very same commit was editing. A guard whose
  // reach is narrower than the places we publish code is a guard that
  // certifies the surface it happens to look at, which is the failure mode
  // this whole sweep exists to correct.
  // The SAME roots as the phrase guard above. Keeping two lists in step by
  // hand is how the blog snippet went unseen for a round; there is one list.
  const docs = walkDocs(PUBLISHED_ROOTS, /\.mdx?$/);

  it("finds samples on every publishing surface", () => {
    expect(docs.some(f => f.includes("docs-site"))).toBe(true);
    expect(docs.some(f => f.includes(path.join("content", "blog")))).toBe(true);
    expect(docs.some(f => f.endsWith(path.join("sdk", "README.md")))).toBe(true);
  });

  // Fenced blocks, kept SEPARATE rather than concatenated. The rules below
  // must not fire on prose that merely discusses TPS — "a server at 45 MSPT"
  // is a sentence, `m.tps` is a claim about how to use the API — and they must
  // be evaluated per block, not per file.
  //
  // Per-file was the first attempt and it was too coarse to work: the blog
  // page below discusses tpsSource in its PROSE, so a file-level "does this
  // page mention tpsSource" check passed while the snippet twenty-five lines
  // above still printed `metrics.tps` raw. Proven by mutation — reverting that
  // snippet did not turn the guard red. A block is the unit a reader copies,
  // so a block is the unit that owes the caveat.
  const blocksOf = (src: string) => src.match(/```[\s\S]*?```/g) ?? [];

  // A mention of tpsSource only counts if it is CODE. Stripping comment lines
  // first closes the loophole the previous round left open and documented: a
  // block satisfied the rule if the string appeared anywhere inside it,
  // including a comment dismissing the field ("// tpsSource doesn't matter
  // here") directly above a bare print. That is the shape most likely to be
  // written by someone who does not want to deal with the field, which makes
  // it exactly the shape worth catching.
  //
  // This is deliberately NOT the stricter rule of requiring a comparison
  // against a specific enum value: that would start dictating the form of
  // example code and break on legitimate variants.
  const codeOnly = (block: string) =>
    block
      .split("\n")
      .filter(l => !/^\s*(\/\/|\*|\/\*|#)/.test(l))
      .join("\n");

  // The literal shape of the retired sample. Anchored on the conjunction so it
  // catches the pattern rather than one file's phrasing.
  const LIVE_GATED_TPS = /\blive\s*&&\s*[\w.]*\btps\s*[<>]/i;

  it("no sample compares tps behind a bare `live` check", () => {
    const hits = docs.filter(f => LIVE_GATED_TPS.test(fs.readFileSync(f, "utf8")));
    expect(
      hits,
      "`live` does not imply a TPS reading exists — gate on tpsSource " +
        "(TPS_SOURCE_MEASURED/TPS_SOURCE_CORE) or the sample fires on a healthy " +
        "server's first poll after a wake.\nfound in:\n" + hits.join("\n"),
    ).toEqual([]);
  });

  // offendingBlocks returns "file → the block that broke the rule", so a
  // failure points at the snippet rather than at a page with a dozen of them.
  const offendingBlocks = (test: (block: string) => boolean): string[] =>
    docs.flatMap(f =>
      blocksOf(fs.readFileSync(f, "utf8"))
        .filter(test)
        .map(b => `${f}\n${b.slice(0, 400)}`),
    );

  it("every sample that branches on a tps threshold also names tpsSource", () => {
    const offenders = offendingBlocks(b => /\btps\s*[<>]\s*\d/i.test(b) && !/tpsSource/.test(codeOnly(b)));
    expect(
      offenders,
      "a sample that acts on a TPS threshold must show the reader how to tell a " +
        "measurement from an absence.\nfound in:\n" + offenders.join("\n\n"),
    ).toEqual([]);
  });

  // The rule the two above missed. A threshold is not the only way to misuse
  // the field: the blog snippet simply PRINTED `metrics.tps`, which renders
  // "TPS 0" for a server that has no reading — the same lie, with no
  // comparison operator anywhere for a threshold-shaped regex to find. Any
  // sample that touches `.tps` at all owes the reader tpsSource.
  it("no sample reads .tps without naming tpsSource in the same block", () => {
    const offenders = offendingBlocks(b => /\.tps\b/.test(codeOnly(b)) && !/tpsSource/.test(codeOnly(b)));
    expect(
      offenders,
      "a snippet that reads .tps must show how to tell a measurement from an " +
        "absence — printing it unconditionally renders 'TPS 0' for a server " +
        "that simply has no reading yet.\nfound in:\n" + offenders.join("\n\n"),
    ).toEqual([]);
  });
});
