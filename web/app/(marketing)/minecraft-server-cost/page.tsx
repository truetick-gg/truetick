import type { Metadata } from "next";
import Link from "next/link";
import { Calculator } from "@/components/landing/Calculator";
import { Faq } from "@/components/landing/Faq";
import { COST_FAQ } from "@/lib/faq-data";
import { costCalcJsonLd, faqJsonLd, ldJson } from "@/lib/jsonld";
import { computeBill, IDLE_SLEEP_MINUTES } from "@/lib/pricing";
import { og } from "@/lib/og";

// Awake time, not play time: the meter charges every running server each
// tick, and an empty one stays up for its idle timeout before it sleeps. And
// awake hours are metered's alone: flat bills each UTC day it runs
// (internal/billing/flat.go), so no sentence here prices every plan by them.
export const metadata: Metadata = {
  title: "How much does a Minecraft server cost? Calculator",
  description: "What a Minecraft server costs: metered bills the GB-hours it's awake, flat bills each UTC day it runs. Slide RAM and hours to compare a metered bill with flat 24/7.",
  alternates: { canonical: "/minecraft-server-cost" },
  openGraph: og({
    title: "How much does a Minecraft server cost?",
    description: `Metered bills the GB-hours your server is awake. By default it sleeps ${IDLE_SLEEP_MINUTES} min after the last player leaves. Estimate your monthly cost.`,
    url: "/minecraft-server-cost",
    type: "website",
  }),
};

/**
 * /minecraft-server-cost — SEO landing for the "how much does a Minecraft
 * server cost" intent (SEO A3 #2, docs/superpowers/sdd 2026-07-16 spec).
 *
 * Server component, public, no session gate (like the rest of `(marketing)/*`).
 * Task 2 added the route + metadata + JSON-LD + intro + the existing
 * <Calculator/> widget. Task 3 added worked scenarios computed server-side
 * from the same pricing function. Task 4 (this section) adds the FAQ: one
 * COST_FAQ list (lib/faq-data.ts) feeds both the visible <Faq/> accordion and
 * faqJsonLd() below, so the rich-result data can never drift from the copy —
 * same pattern as /free's FREE_FAQ.
 *
 * Thesis (the whole point of the page): on metered, cost is a function of how
 * many hours the server is awake — metered bills the active GB-hours, the idle
 * wait before it sleeps included, so only sleep costs nothing. Flat is billed
 * per UTC day it runs, so the thesis is metered's, never every plan's (it once
 * read "cost isn't a tier you pick"; delta review F9). No self-labeling
 * ("honest"/"transparent" — voice.md, honesty-invariant); the mechanism
 * (metered billing, computeBill in lib/pricing.ts) carries the point, and the
 * widget's numbers all trace to lib/pricing.ts, never invented copy.
 *
 * Scenarios are priced with computeBill() at render time — zero hardcoded
 * dollars. The 24/7 anti-case ("flat is cheaper here") is derived from the
 * computed condition `metered >= flat`, not from array position, so the copy
 * can never contradict the math if rates in lib/pricing.ts ever change.
 */
const SCENARIOS = [
  { h: "Two friends, evenings", p: "A couple of hours after work, most days.", ram: 4, hours: 2 },
  { h: "Weekend crew", p: "Long Saturday sessions and a quiet midweek, averaged out.", ram: 8, hours: 3 },
  { h: "Active SMP", p: "A real community server with people on most of the evening.", ram: 8, hours: 6 },
  { h: "You need it up 24/7", p: "Always-on for a public server or a persistent world.", ram: 4, hours: 24 },
];

export default function CostCalculatorPage() {
  return (
    <main>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(costCalcJsonLd()) }} />
      {/* FAQPage from the SAME COST_FAQ list the visible <Faq/> renders below — can't drift */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(faqJsonLd(COST_FAQ)) }} />

      {/* ============ HERO / INTRO ============ */}
      <section className="sec page-hero">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Cost calculator</span>
            <h1 className="section-title">How much does a Minecraft server cost?</h1>
            <p className="section-sub">
              On the metered plan, it depends on how many hours a day your server is awake. A
              metered server bills the GB-hours it&apos;s running, including the {IDLE_SLEEP_MINUTES}{" "}
              minutes it waits by default after the last player leaves (you can change that per
              server). Asleep, it costs nothing. The flat plan bills each UTC day the server runs
              instead. Set your RAM and the hours it&apos;s awake each day below to compare the
              metered bill with flat.
            </p>
          </div>
        </div>
      </section>

      {/* ============ CALCULATOR ============ */}
      <section className="sec sec-alt" id="calc">
        <div className="wrap">
          <Calculator />
          <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 18 }}>
            Pricing estimate (USD), not a quote. Metered bills active GB-hours; Flat bills each UTC day a server runs.
          </p>
        </div>
      </section>

      {/* ============ SCENARIOS ============ */}
      <section className="sec" id="scenarios">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Worked examples</span>
            <h2 className="section-title">A few example play patterns, priced</h2>
            <p className="section-sub">
              The same math as the calculator above, run for {SCENARIOS.length} example setups. Metered bills only
              the hours the server is awake; flat is what the flat plan charges for the same
              RAM when the server runs every day of the month, whether or not anyone&apos;s online.
            </p>
          </div>
          <div className="moat-grid">
            {SCENARIOS.map(s => {
              const { metered, flat } = computeBill(s.ram, s.hours);
              const flatWins = metered >= flat;
              return (
                <div className="feat" key={s.h}>
                  <h3>{s.h}</h3>
                  <p>{s.p}</p>
                  <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 14 }}>
                    {s.ram} GB &middot; {s.hours} h/day awake
                  </p>
                  <p style={{ fontFamily: "var(--f-display)", fontSize: 26, color: "var(--grass-bright)", marginTop: 8 }}>
                    ${metered.toFixed(2)}<span className="fs-sm" style={{ color: "var(--text-dim)" }}> /mo metered</span>
                  </p>
                  <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
                    vs ${flat.toFixed(2)}/mo flat
                  </p>
                  {flatWins && (
                    <p style={{ marginTop: 12, paddingTop: 12, borderTop: "1px solid var(--line-soft)", color: "var(--warn)", fontSize: 13.5 }}>
                      At {s.hours} h/day, flat is cheaper.{" "}
                      <Link href="/pricing" style={{ color: "var(--warn)" }}>See flat pricing →</Link>
                    </p>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      </section>

      {/* ============ FAQ ============ */}
      <section className="sec sec-alt" id="faq">
        <div className="wrap">
          <div className="sec-head center" style={{ margin: "0 auto 44px", textAlign: "center" }}>
            <span className="eyebrow">Cost FAQ</span>
            <h2 className="section-title" style={{ marginTop: 16 }}>Straight answers.</h2>
          </div>
          <Faq items={COST_FAQ} />
        </div>
      </section>
    </main>
  );
}
