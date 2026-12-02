import type { Metadata } from "next";
import Link from "next/link";
import { PricingSection } from "@/components/landing/PricingSection";
import { FreeRegions } from "@/components/landing/FreeRegions";
import { CtaBand } from "@/components/landing/CtaBand";
import { pricingJsonLd, faqJsonLd, ldJson } from "@/lib/jsonld";
import { FLAT_PER_GB_MO, RATE_PER_GB_HR, IDLE_SLEEP_MINUTES, cpuTierFor, NODE_CPU_MODEL, NODE_CORES, NODE_GUARANTEED_CPU_CEILING } from "@/lib/pricing";
import { DISCORD_INVITE } from "@/lib/links";
import { og } from "@/lib/og";
import { Faq } from "@/components/landing/Faq";
import { PRICING_FAQ } from "@/lib/faq-data";

export const metadata: Metadata = {
  // Metered bills awake time (meter.go charges every running server each tick),
  // not played time — an empty server is billed until it sleeps.
  title: "Pricing — pay while it's awake, or flat monthly",
  description: "Transparent USD pricing: $0.012 per active GB-hour (metered, scale-to-zero) or $3/GB per month flat. No overselling, no lock-in. See per-tier costs.",
  alternates: { canonical: "/pricing" },
  openGraph: og({ title: "TrueTick pricing", description: "Metered $0.012/GB-hour or flat $3/GB-month. No overselling, no lock-in.", url: "/pricing", type: "website" }),
};

// Self-serve create-form ceiling is 16 GB (accounts.max_ram_mb default 16384) —
// matches PricingSection's "Tiers from 2 GB to 16 GB" copy. 24/32 GB are
// premium tiers the operator grants manually (Admin → Accounts → Max RAM),
// not one-click self-serve, so they're listed separately below.
const SELF_SERVE_TIERS = [2, 4, 8, 16];
const PREMIUM_TIERS = [24, 32];

export default function Pricing() {
  return (
    <main>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(pricingJsonLd()) }} />
      {/* FAQPage from the SAME PRICING_FAQ list the accordion renders — can't drift.
          /pricing had no FAQPage at all before 2026-08-12, while "/", /free and
          /minecraft-server-cost all had one. */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(faqJsonLd(PRICING_FAQ)) }} />
      <section className="sec page-hero"><div className="wrap"><div className="sec-head">
        <span className="eyebrow">Pricing</span>
        <h1 className="section-title">Minecraft hosting pricing</h1>
        <p className="section-sub">Pay metered for the time your server is awake, or a flat monthly rate to keep it online all day. By default a metered server sleeps {IDLE_SLEEP_MINUTES} minutes after the last player leaves, and you can change that per server. Both plans get the same reserved CPU, and you can switch or leave at any time.</p>
      </div></div></section>
      {/* A trade-off, taken on purpose. FreeRegions reads GetFreeAvailability
          through cp(), which is `no-store`, so this page renders per request
          instead of being prerendered: every view and every crawler hit costs
          one control-plane round trip (a COUNT per node with a free pool), and
          up to FreeRegions' 2 s budget of TTFB when the control plane is slow
          — after which the card names no region rather than a guessed one.
          The alternative was a region typed into the Free card, which is how
          it kept saying "EU" after NA got a free pool. A revalidating read would
          make this ISR again; cp() has no cached variant today, and adding one
          for a public endpoint is a follow-up, not part of the copy fix. */}
      <PricingSection noHead freeRegions={<FreeRegions />} />
      <section className="sec"><div className="wrap" style={{ maxWidth: 760 }}>
        <h2 className="section-title" style={{ marginBottom: 18 }}>Price and CPU by RAM tier</h2>
        <table className="doc-table">
          <thead><tr><th>Memory</th><th>Flat / month</th><th>Guaranteed CPU</th><th>Bursts up to</th><th>Good for</th></tr></thead>
          <tbody>
            {SELF_SERVE_TIERS.map(gb => (
              <tr key={gb}>
                <td>{gb} GB</td>
                <td>${(gb * FLAT_PER_GB_MO).toFixed(0)}/mo</td>
                <CpuCells gb={gb} />
                <td>{gb <= 4 ? <>Vanilla/<Link href="/minecraft-server-hosting/paper">Paper</Link>, small group</> : gb <= 8 ? "Plugins, busy SMP" : <>Big <Link href="/modpacks">modpacks</Link>, events</>}</td>
              </tr>
            ))}
            {PREMIUM_TIERS.map(gb => (
              <tr key={gb}>
                <td>{gb} GB <span className="mono fs-2xs" style={{ color: "var(--text-mute)" }}>(on request)</span></td>
                <td>${(gb * FLAT_PER_GB_MO).toFixed(0)}/mo</td>
                <CpuCells gb={gb} />
                <td>Premium tier, on request</td>
              </tr>
            ))}
          </tbody>
        </table>
        {/* Every figure here interpolates from lib/pricing.ts (CPU_TIERS and the
            NODE_* constants), which is pinned to the prod example configs. Metered
            and Flat get the same CPU: cpuTiers is keyed by RAM, not by plan. */}
        <p className="fs-sm" style={{ color: "var(--text-mute)", marginTop: 16 }}>
          CPU is the same on Metered and Flat. 1 CPU = the time of one hardware thread of an {NODE_CPU_MODEL}.
          The guaranteed share is what admission control reserves for your server: guarantees on a
          node never add up to more than {NODE_GUARANTEED_CPU_CEILING} CPU on an {NODE_CORES}-core box, and a server
          that doesn&apos;t fit is placed on another node or refused. &quot;Bursts up to&quot; is a hard cap your
          server can reach while its neighbours are idle. It uses spare capacity and isn&apos;t guaranteed.
        </p>
        <p className="fs-sm" style={{ color: "var(--text-mute)", marginTop: 8 }}>
          Metered is ${RATE_PER_GB_HR}/active GB-hour, so a 4 GB server awake 5 h/day costs far less than flat. Estimate, not a quote. Metered bills per active GB-hour; Flat bills each UTC day a server runs.
        </p>
        <p className="fs-sm" style={{ color: "var(--text-mute)", marginTop: 8 }}>
          Self-serve create goes up to 16 GB. 24 GB and 32 GB are available on request: <a href={DISCORD_INVITE} style={{ color: "var(--grass-bright)" }}>contact us on Discord</a> or reach support.
        </p>
        <p style={{ marginTop: 18 }}><Link href="/minecraft-server-cost" style={{ color: "var(--grass-bright)" }}>Estimate your bill in the calculator →</Link></p>
      </div></section>

      {/* Prose + FAQ added 2026-08-12: the page measured 378 words and was almost
          entirely table, so it had nothing to answer the questions people actually
          arrive with. Every figure below interpolates from lib/pricing.ts. */}
      <section className="sec sec-alt"><div className="wrap" style={{ maxWidth: 760 }}>
        <h2 className="section-title" style={{ marginBottom: 18 }}>How the two plans differ</h2>
        <div className="blog-prose">
          <p>
            A monthly tier is billed whether anyone logs in or not. That suits a server that is busy
            all day. For a world a few friends visit in the evenings it&apos;s a poor fit, so there are
            two ways to pay here. Both get the same reserved CPU, the same panel and the same metrics.
          </p>
          <p>
            <strong>Metered</strong> charges ${RATE_PER_GB_HR} per GB-hour for the time the server is
            awake. An empty metered server shuts itself down and starts again when a player connects,
            so you aren&apos;t billed for the hours it sleeps. The join itself wakes the server, so
            nobody has to remember to start it. The wait before it sleeps ({IDLE_SLEEP_MINUTES} minutes
            by default, and you can change it per server) counts as awake time.
          </p>
          <p>
            <strong>Flat</strong> charges ${FLAT_PER_GB_MO.toFixed(2)} per GB of RAM a month, billed
            for each UTC day the server runs. A day it stays stopped isn&apos;t charged. The server
            stays up around the clock, so it answers at any hour. Flat comes out cheaper once a metered
            bill would have added up to a full month, and it suits anything that must not stop, like a
            proxy in front of a network.
          </p>
          <p>
            On either plan, CPU is reserved for each running server and not sold twice: admission
            control won&apos;t put a server on a node without room for it. We{" "}
            <Link href="/benchmarks/cpu-oversell">measured what sharing a core costs</Link>. Whichever
            plan you pick, you can{" "}
            <Link href="/minecraft-server-cost">price your own hours in the calculator</Link>, resize
            from the panel later, and take your world with you if you leave.
          </p>
        </div>
      </div></section>

      <section className="sec"><div className="wrap" style={{ maxWidth: 760 }}>
        <h2 className="section-title" style={{ marginBottom: 18 }}>Billing questions</h2>
        <Faq items={PRICING_FAQ} />
        <p style={{ marginTop: 22 }}>
          Still unsure which plan fits? <Link href="/contact" className="link">Ask us</Link>, or read{" "}
          <Link href="/compare" className="link">how this compares to other hosts</Link>.
        </p>
      </div></section>

      <CtaBand />
    </main>
  );
}

// Two cells from CPU_TIERS. A tier missing from the table renders "—" rather
// than a guessed figure; test/pricing-cpu-tiers.test.tsx keeps every listed tier covered.
function CpuCells({ gb }: { gb: number }) {
  const t = cpuTierFor(gb);
  if (!t) return <><td>—</td><td>—</td></>;
  return <><td>{t.guaranteed} CPU</td><td>{t.burst} CPU</td></>;
}
