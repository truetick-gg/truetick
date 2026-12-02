import { Suspense } from "react";
import { HeroLive } from "@/components/landing/HeroLive";
import { HeroCardPending } from "@/components/landing/HeroCard";
import { landingJsonLd, faqJsonLd, ldJson } from "@/lib/jsonld";
import { DEFAULT_FAQ } from "@/lib/faq-data";
import { Faq } from "@/components/landing/Faq";
import { SHOWCASE_SLUG } from "@/lib/links";
import { IDLE_SLEEP_MINUTES } from "@/lib/pricing";
import { PanelTour } from "@/components/landing/PanelTour";
import { PricingSection } from "@/components/landing/PricingSection";
import { FreeRegions } from "@/components/landing/FreeRegions";
import { CtaBand } from "@/components/landing/CtaBand";
import { OversellBand } from "@/components/landing/OversellBand";
import { GridTwinkle } from "@/components/GridTwinkle";

// I1 (final whole-branch review): this page previously exported
// `revalidate = 15`, but getPublicServerStatus -> cp() (lib/api.ts)
// hardcodes `cache: "no-store"` on every request, which opts the segment out
// of the data cache entirely — a `revalidate` export has nothing to apply
// to and was silently a no-op. Removed rather than "fixed" into a real
// cache: the hero's whole positioning is a LIVE reading ("measured on this
// server, not a demo" — HeroCard.tsx), and the fetch already carries its own
// short timeout (HeroLive.tsx) so an unreachable/slow control plane costs at
// most ~2s of TTFB, not a stale number. See HeroLive.tsx for the timeout.

/**
 * Public marketing landing (EN-only, global/USD/Paddle — per ADR-0010).
 *
 * Ported from the TrueTick handoff prototype (Landing Page.html + i18n.js `en:`)
 * and adapted to the global pivot:
 *  - currency → USD; pricing per ADR-0012 (metered $0.012/GB-hr, flat $3/GB-mo), estimate footnote
 *  - payments → Paddle: card, PayPal, Google/Apple Pay (see lib/payment-methods.ts); no SBP/YooKassa
 *  - support → Discord + email, read by the people who build the platform; no
 *    SLA and no response-time promise (/contact records that decision)
 *  - regions → North America (Beauharnois, Canada) and Europe (Gravelines, France);
 *    the node count is deliberately NOT printed anywhere on this page — it changes
 *    with every onboarding, and /status counts the fleet live
 *
 * Server component (no "use client"); the interactive bits (USD Calculator,
 * FAQ accordion) are client components — the hero itself is server-rendered:
 * HeroLive fetches the showcase server's real public status (see
 * components/landing/HeroLive.tsx). Public — no session gate (the auth-gated
 * panel lives under /dashboard/*).
 */

export default function Home() {
  return (
    <>
      {/* SEO: structured data (Organization + WebSite + Service; honesty rule — no fabricated ratings) */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(landingJsonLd()) }} />
      {/* FAQPage — built from the same source the visible FAQ renders, so the two can't drift */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(faqJsonLd(DEFAULT_FAQ)) }} />

      {/* Twinkle cells on the first screen only (founder, 2026-11-06) —
          see app/(marketing)/layout.tsx. */}
      <GridTwinkle bands={1} />

      {/* ============ HERO ============ */}
      <section className="hero">
        <div className="wrap hero-grid">
          <div className="hero-left">
            {/* No pill above the H1 since the unslop pass (2026-11-06): it made
                three stacked labels with the kicker. Its link to /status now
                sits in the strip under the buttons. */}
            {/* The H1 carried no topical term at all until 2026-08-12 — the
                strongest on-page slot on the site spent entirely on the slogan.
                The kicker puts "Minecraft server hosting" inside the H1 as real,
                visible text without touching the brand moment (the struck-through
                "lie" stays the dominant line). Setting the whole phrase as one
                display line was tried and rejected: 50-odd characters of VT323 at
                88px breaks the hero into five lines. */}
            <h1 className="h-display">
              <span className="h1-kicker">Minecraft server hosting</span>
              <span>The tick doesn&apos;t </span>
              <span className="lie">lie</span>
              <span>.</span>
            </h1>
            {/* Billing is awake time, not play time: the meter charges every
                running server each tick, and an empty server stays up for the
                idle timeout before it sleeps (IDLE_SLEEP_MINUTES — the platform
                default; owners set their own per server, so say "by default"). */}
            <p className="lead">
              Your server gets its own share of CPU, and we don&apos;t sell that share to anyone else. On cores that report tick data, the panel shows live TPS and MSPT, so you can check it yourself. You pay while the server is awake. By default it falls asleep {IDLE_SLEEP_MINUTES} minutes after the last player leaves, and a sleeping server costs nothing.
            </p>
            <div className="hero-cta">
              <a href="/signup" className="btn btn-primary btn-lg" data-umami-event="cta-create-hero">Create server</a>
              <a href={`/s/${SHOWCASE_SLUG}`} className="btn btn-lg" data-umami-event="cta-live-server">See a live server →</a>
            </div>
            <div className="hero-trust">
              {/* No wake time here. The "~12 sec" this strip used to print was
                  measured once on a Windows dev stand (docs/research/
                  a2-coldstart-results.md: heap 1G, no CPU cap), and production
                  does not measure wake time at all yet (perf-03) — the one-off
                  prod readings in docs/ops/fleet.md spread 11-20s. A number
                  returns with a production p50 behind it
                  (test/landing-honesty.test.tsx pins this). */}
              <span><b>Wake-on-join</b> · <span>Sleeps when idle</span></span>
              {/* The fleet link moved here from the pill above the H1. It names
                  both regions or neither (test/landing-honesty.test.tsx). */}
              <a href="/status" className="hero-trust-link"><b>NA + EU</b> · <span>Live fleet status →</span></a>
              <span><b>Guaranteed CPU</b> · <span>No overselling</span></span>
              <span><b>Pay while awake</b> · <span>Metered billing</span></span>
            </div>
          </div>

          {/* live status of the showcase server — a real reading, not a mock */}
          <div className="hero-right">
            {/* Streamed: the page no longer waits for the showcase status
                (up to HERO_STATUS_TIMEOUT_MS on a slow control plane). */}
            <Suspense fallback={<HeroCardPending slug={SHOWCASE_SLUG} />}>
              <HeroLive />
            </Suspense>
          </div>
        </div>
      </section>

      {/* ============ WHY OTHERS LAG: reason + measurement ============ */}
      {/* One section since 2026-09-26 — it used to be a measured band and a
          separate #honesty section repeating the same ratio (see OversellBand). */}
      <OversellBand />

      {/* On phones the plans move up to right after "Why others lag" (CSS order
          in .home-flow, landing.css) — they sat below the tour. Desktop
          order is unchanged: .home-flow is display: contents there. */}
      <div className="home-flow">
      {/* ============ PANEL TOUR ============ */}
      <PanelTour />

      {/* Landing compression (2026-11-09): CapabilityStrip became two
          sentences at the end of PanelTour, and the calculator moved behind a
          link in the pricing section (it lives on /minecraft-server-cost).
          A visitor from The Daily Emerald's audience called the page cluttered;
          nine sections became six. Pricing stays plain (alt={false}) so that on
          phones, where it moves up under #honesty, two bands never touch. */}
      <PricingSection home alt={false} freeRegions={<Suspense fallback={null}><FreeRegions /></Suspense>} />
      </div>

      {/* ObjectionsRow is gone (2026-11-09): migration and support are FAQ
          answers now, the developer links close PanelTour. */}

      {/* ============ FAQ ============ */}
      <section className="sec sec-alt" id="faq">
        <div className="wrap">
          <div className="sec-head center" style={{ margin: "0 auto 44px", textAlign: "center" }}>
            <span className="eyebrow">FAQ</span>
            <h2 className="section-title" style={{ marginTop: 16 }}>Common questions</h2>
          </div>
          <Faq />
        </div>
      </section>

      {/* ============ CTA BAND ============ */}
      <CtaBand />
    </>
  );
}
