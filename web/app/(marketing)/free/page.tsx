import type { Metadata } from "next";
import { getFreeAvailability } from "@/lib/api";
import { freeRegionPools } from "@/lib/free-regions";
import { FreeAvailability } from "@/components/landing/FreeAvailability";
import { Faq } from "@/components/landing/Faq";
import { FREE_FAQ } from "@/lib/faq-data";
import { freeJsonLd, faqJsonLd, ldJson } from "@/lib/jsonld";
import { FREE_GRANT_HOURS, FREE_PLAN_ENDED, FREE_RAM_GB, RATE_PER_GB_HR, FLAT_PER_GB_MO, IDLE_SLEEP_MINUTES } from "@/lib/pricing";
import { IconZap, IconServer, IconClose, IconPulse, IconCheck } from "@/components/icons";
import { og } from "@/lib/og";
import { FREE_REAP_AFTER_DAYS, FREE_REAP_WARN_DAYS, FREE_REAP_RULE, FREE_REAP_WARN_LEAD_DAYS } from "@/lib/free-reap";

// Never promise a whole core here: a free server gets the 2 GB tier's
// reserved CPU share — since model B R3 (docs/ops/fleet.md, 2026-09-09) a
// 0.25-core baseline that can burst to 1.0 best-effort. The per-tier numbers
// are published by model-B spec §5 (ADR-0053), not typed in on this page.
// And no "guaranteed" either (test/free-page.test.tsx): a free wake slot is a
// shared-pool cap, never a guarantee.
export const metadata: Metadata = FREE_PLAN_ENDED ? {
  // The plan ended (2026-11-05): the page says so, and stays out of search.
  title: "The free plan has ended",
  description: "TrueTick runs on paid plans only now. If you had a free server, we keep its most recent backup until December 7, 2026.",
  robots: { index: false, follow: true },
  alternates: { canonical: "/free" },
} : {
  title: "Free Minecraft server hosting — never oversold",
  // Hours interpolate from FREE_GRANT_HOURS rather than being typed in, so the
  // snippet can't outlive an operator changing the grant (rule 5).
  description: `Free Minecraft server hosting: ${FREE_GRANT_HOURS} awake hours a month on a reserved CPU share, no ads, no overselling. Free servers are limited per region and shown live.`,
  alternates: { canonical: "/free" },
  openGraph: og({
    title: "Free Minecraft server hosting — TrueTick",
    description: `${FREE_GRANT_HOURS} free hours a month, a reserved CPU share, no ads, live TPS. Limited free servers per region.`,
    url: "/free",
    type: "website",
  }),
};

/**
 * /free — the free-tier public acquisition landing (honest-scarcity).
 *
 * Public, unauthenticated server component (no session gate), like the rest
 * of `(marketing)/*`. Ported from the founder-approved mockup
 * (free-tier-public-funnel-design.md §5, scratchpad/free-page-mockup.html)
 * onto the shared landing component system (.hero/.sec/.btn/.chip/tokens) —
 * NOT the mockup's own inline CSS.
 *
 * Honesty (rule 5) is the point of this page: the live "N of M servers open"
 * + "Up to N can be awake at once" lines (<FreeAvailability>) read REAL
 * numbers from getFreeAvailability() — existence and wake concurrency stated
 * separately, never collapsed into one figure or called "guaranteed" —
 * fetched server-side so the browser never calls the control-plane API
 * directly. Every other number (20h/2GB/idle minutes) is a bounded,
 * code-traceable fact (see lib/pricing.ts FREE_GRANT_HOURS/FREE_RAM_GB/
 * IDLE_SLEEP_MINUTES) — never "unlimited free",
 * never a fabricated rating/uptime.
 */
// The free-tier acquisition page must not hang on a slow control plane (the
// default cp() timeout is 20 s) nor fall into the error page when it fails
// (UI/UX audit 2026-09-23). An unreadable pool is its own honest state — never
// "Free is not available yet", which is a claim about the pool.
const FREE_PAGE_TIMEOUT_MS = 2500;

export default async function FreePage() {
  if (FREE_PLAN_ENDED) return <FreePlanEnded />;
  const avail = await getFreeAvailability(FREE_PAGE_TIMEOUT_MS).catch(() => null);
  const unavailable = avail === null;
  // One filter for every surface that names free regions (lib/free-regions).
  const pools = freeRegionPools(avail?.regions ?? []);
  const totalOpen = pools.reduce((n, r) => n + r.freeSlotsOpen, 0);
  const bandCta = unavailable
    ? { href: "/signup?intent=free", label: "Sign up to check", event: undefined as string | undefined }
    : pools.length === 0
    ? { href: "/pricing", label: "See paid plans", event: undefined as string | undefined }
    : totalOpen > 0
    ? { href: "/signup?intent=free", label: "Claim a free server", event: "cta-claim-free-band" }
    : { href: "/signup?intent=free&waitlist=1", label: "Join the waitlist", event: "cta-join-waitlist-band" };

  return (
    <>
      {/* SEO: bounded free Offer (price 0, 20h/2GB) — no fabricated rating/uptime (rule 5) */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(freeJsonLd()) }} />
      {/* FAQPage from the SAME FREE_FAQ list the visible <Faq/> renders below — can't drift */}
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(faqJsonLd(FREE_FAQ)) }} />

      {/* ============ HERO ============ */}
      <section className="hero">
        <div className="wrap hero-grid">
          <div>
            <a href="#how" className="chip" style={{ textDecoration: "none" }}>
              <span className="dot dot-good" />
              <span>Free tier · limited servers</span>
            </a>
            <h1 className="h-display">
              <span>Free hosting. Minus the </span>
              <span style={{ color: "var(--grass-bright)" }}>lag</span>
              <span>.</span>
            </h1>
            <p className="lead">
              {FREE_GRANT_HOURS} free hours a month with a CPU share reserved for your server while
              it&apos;s awake — no startup queue, no ads, live TPS on your screen. Free servers are
              limited, so claim one or join the waitlist and we&apos;ll email you the second one
              opens.
            </p>
            <div className="hero-cta">
              <a href="#how" className="btn btn-lg">How the free tier works</a>
            </div>
            <div className="hero-trust">
              <span><b>{FREE_GRANT_HOURS} h</b> · per month</span>
              <span><b>{FREE_RAM_GB} GB</b> · RAM</span>
              {/* Hidden when the pool couldn't be read: "—" would read as "no regions". */}
              {unavailable ? null : <span><b>{pools.map((r) => r.code.toUpperCase()).join(" & ") || "—"}</b> · regions</span>}
              <span><b>No card</b> · to start</span>
            </div>
          </div>

          {/* honest live availability — the only real-time numbers on this page */}
          <div>
            <FreeAvailability regions={pools} unavailable={unavailable} />
          </div>
        </div>
      </section>

      {/* ============ MOAT STRIP ============ */}
      <section className="sec sec-alt" id="why">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Why ours doesn&apos;t lag</span>
            <h2 className="section-title">Free, but not oversold.</h2>
            <p className="section-sub">
              Free servers usually lag because they share CPU with other free servers. Ours get a
              CPU share reserved for them while they&apos;re awake, and admission control never sells
              it twice. That&apos;s why the pool is small, and why it&apos;s honest.
            </p>
          </div>
          <div className="moat-grid">
            <div className="feat">
              <div className="ico" style={{ color: "var(--grass)" }}><IconZap size={24} /></div>
              <h3>No queue</h3>
              {/* No boot time: the figure once here was a dev-stand wake
                  measurement sold as a cold start; production doesn't measure
                  wake time yet (test/landing-honesty.test.tsx). */}
              <p>Wake-on-join: a player connecting starts your server — no waiting in a platform-wide line.</p>
            </div>
            <div className="feat">
              <div className="ico" style={{ color: "var(--grass)" }}><IconServer size={24} /></div>
              <h3>Dedicated CPU share</h3>
              <p>Your CPU share is reserved while your server is awake, enforced by admission control. We refuse to overcommit the node.</p>
            </div>
            <div className="feat">
              <div className="ico" style={{ color: "var(--grass)" }}><IconClose size={24} /></div>
              <h3>No ads</h3>
              <p>No interstitials, no &quot;click to keep your server alive.&quot; It just runs while you&apos;re playing.</p>
            </div>
            <div className="feat">
              <div className="ico" style={{ color: "var(--grass)" }}><IconPulse size={24} /></div>
              <h3>Live TPS</h3>
              {/* Name the cores AND the floor in the same clause. The previous
                  wording ("on Paper and Purpur. On Vanilla it works from
                  Minecraft 1.20.3. On all three we count the world's own tick
                  counter") put the floor two sentences away behind "all three",
                  which read as "Paper and Purpur are counted at every version" —
                  false: collector.go's flavorFor sends Paper/Purpur BELOW 1.20.3
                  to their own /tps (TPS_SOURCE_CORE), not to the counter. An
                  anaphor is also invisible to claims-sentinel's version-floor
                  rule, which can only see a core name and the counter claim in
                  one span; spelling the cores out puts this sentence back inside
                  the guard. */}
              <p>Watch your tick rate and MSPT in the dashboard. On Paper, Purpur and Vanilla from Minecraft 1.20.3 we count the world&apos;s own tick counter, so the rate is the one your world actually delivered, not one inferred from how long a tick took. Older Paper and Purpur report their own rate and we pass that through; older Vanilla has no tick command at all, and the panel says so instead of inventing a number. The tick doesn&apos;t lie — you can see it holding steady.</p>
            </div>
          </div>
        </div>
      </section>

      {/* ============ WHAT'S INCLUDED ============ */}
      <section className="sec" id="get">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">What&apos;s included</span>
            <h2 className="section-title">The whole free tier, stated plainly.</h2>
            <p className="section-sub">Real caps, no asterisks. Here&apos;s exactly what a free server is — and where it stops.</p>
          </div>
          <div className="incl-grid">
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              {/* The meter counts free time on every tick the server is running
                  (internal/billing/meter.go IncrFreeAwakeAndGet), players or not. */}
              <div><b>{FREE_GRANT_HOURS} active hours / month.</b><span className="sub">Counts while your server is awake — including the wait after the last player leaves before it sleeps, {IDLE_SLEEP_MINUTES} minutes by default. Hours don&apos;t roll over.</span></div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div><b>{FREE_RAM_GB} GB RAM · one free server per account.</b><span className="sub">Sized for a small survival world or SMP with friends.</span></div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div><b>Paper, Purpur, or Vanilla, with plugins.</b><span className="sub">Pick a version at create time; upload your own plugins.</span></div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              {/* From the live pools, like the hero line — a region list typed
                  here goes stale the day an operator opens or closes a pool. */}
              <div><b>Regions.</b><span className="sub">{unavailable
                ? "Live free-pool numbers aren't available right now — the create form shows what's open in each region."
                : pools.length > 0
                ? `Pick ${pools.map((r) => r.code.toUpperCase()).join(" or ")} at create — live availability per region is shown above.`
                : "No region has a free pool right now — live availability is shown above."}</span></div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div><b>Live TPS/MSPT on tick-capable cores, web console, file manager, backups.</b><span className="sub">The same honest dashboard paid servers get.</span></div>
            </div>
            <div className="incl-row neg">
              <span className="m"><IconClose size={18} /></span>
              <div><b>Mods (Forge/Fabric) need 4 GB.</b><span className="sub">That&apos;s a paid plan — the free tier is fixed at {FREE_RAM_GB} GB.</span></div>
            </div>
            <div className="incl-row neg">
              <span className="m"><IconClose size={18} /></span>
              {/* The reaper (lib/free-reap.ts, internal/api/freereaper.go) is a
                  cap like the others, so it is listed with them. Its clock is
                  the server's last start, which a sleep after the hours run
                  out does not reset. */}
              <div><b>{FREE_REAP_AFTER_DAYS} days unwoken, and it&apos;s removed.</b><span className="sub">A free server nobody wakes for {FREE_REAP_AFTER_DAYS} days is backed up and removed to free its slot for the waitlist. We email a warning at {FREE_REAP_WARN_DAYS} days, and removal waits at least {FREE_REAP_WARN_LEAD_DAYS} days after that email. The days count from its last start, so a sleep after the hours run out counts too.</span></div>
            </div>
          </div>
        </div>
      </section>

      {/* ============ HOW IT WORKS / HONEST SCARCITY ============ */}
      <section className="sec sec-alt" id="how">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Honest scarcity</span>
            <h2 className="section-title">How the free tier works.</h2>
            <p className="section-sub">
              Each region&apos;s free pool is small on purpose — real numbers, shown live above, not a funnel trick.
            </p>
          </div>
          <div className="mig-steps mig-steps-3col" style={{ marginTop: 8 }}>
            <div className="mig-step">
              <div className="n">1</div>
              <div><h3>Sign up &amp; verify email</h3><p>Free account, no card. Email verification keeps the small free pool for real players.</p></div>
            </div>
            <div className="mig-step">
              <div className="n">2</div>
              <div><h3>Claim a server — or join the list</h3><p>A server open? Create yours now. All taken? One tap puts you on the waitlist.</p></div>
            </div>
            <div className="mig-step">
              <div className="n">3</div>
              <div><h3>We email when a free server opens up</h3><p>First come from the list. Claim your window, spin up, and you&apos;re playing.</p></div>
            </div>
          </div>
          <div className="callout">
            <h3>Why so few free servers?</h3>
            <p>
              The wake pool — how many free servers can be awake at once — is small because each
              awake server holds a real CPU share that is never sold twice; that&apos;s the one thing
              we won&apos;t oversell, free or paid. Free servers sleep when empty, so they spend most of the
              month asleep. When every wake slot is busy, joining gets &quot;Free pool is busy
              right now. Try again in a bit.&quot; There is never a queue.
            </p>
          </div>
        </div>
      </section>

      {/* ============ CONVERSION ============ */}
      <section className="sec" id="upgrade">
        <div className="wrap">
          <div className="conv-card">
            <div>
              <span className="eyebrow">When you outgrow it</span>
              <h3 style={{ marginTop: 10 }}>Your hours run out. Here&apos;s what happens next.</h3>
              <p>
                Hit {FREE_GRANT_HOURS} hours and your server simply sleeps until the 1st — no
                throttling, no held-hostage world, no data games. One rule still runs while it
                sleeps: {FREE_REAP_RULE}. The days count from its last start. Want more hours,
                24/7 uptime, mods, or more RAM? Upgrade in one click. Same server, same world,
                same data.
              </p>
            </div>
            <div className="up">
              <div className="conv-line"><span className="k">→ Metered</span>&nbsp;pay only for active hours (${RATE_PER_GB_HR}/GB-hr)</div>
              <div className="conv-line"><span className="k">→ Flat 24/7</span>&nbsp;always-on, from ${FLAT_PER_GB_MO}/GB-month</div>
              {/* No wake schedule: a server whose hours ran out can't be woken
                  until the 1st, and that sleep counts toward the reaper's days. */}
              <div className="conv-line"><span className="k">→ Keep it free</span>&nbsp;hours reset on the 1st; a free server nobody wakes for {FREE_REAP_AFTER_DAYS} days — the sleep after its hours run out included — is backed up and removed; a paid plan keeps it</div>
            </div>
          </div>
        </div>
      </section>

      {/* ============ TWO KINDS OF FREE (vs Aternos) ============ */}
      <section className="sec sec-alt" id="compare">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">vs Aternos</span>
            <h2 className="section-title">Two kinds of free.</h2>
            <p className="section-sub">
              We&apos;re the paid host, so read this knowing that — and check it yourself. Both are
              genuinely good at different jobs.
            </p>
          </div>
          <div className="compare">
            <div className="compare-card them">
              <div className="who">Aternos</div>
              <h3>No hour cap, ever</h3>
              <ul className="cmp-list">
                <li><span className="ic"><IconCheck size={16} /></span><span>No hour cap — play as much as you want</span></li>
                <li><span className="ic"><IconClose size={16} /></span><span>Shared CPU with other free users by design</span></li>
                <li><span className="ic"><IconClose size={16} /></span><span>A startup queue that varies with platform load</span></li>
                <li><span className="ic"><IconClose size={16} /></span><span>Ad-supported</span></li>
              </ul>
            </div>
            <div className="compare-card us">
              <div className="who">TrueTick free</div>
              <h3>A free server that plays paid</h3>
              <ul className="cmp-list">
                <li><span className="ic"><IconCheck size={16} /></span><span>Reserved CPU share, never oversold</span></li>
                <li><span className="ic"><IconCheck size={16} /></span><span>No queue — wake-on-join</span></li>
                <li><span className="ic"><IconCheck size={16} /></span><span>No ads, live TPS you can verify</span></li>
                <li><span className="ic"><IconClose size={16} /></span><span>{FREE_GRANT_HOURS}h/month cap · limited servers per region</span></li>
              </ul>
            </div>
          </div>
          <p className="section-sub" style={{ marginTop: 24, maxWidth: "74ch" }}>
            Want hours with no monthly cap, and don&apos;t mind a queue and shared hardware? Aternos
            is genuinely the right tool — we mean that. Want a free server that plays like a paid
            one, and you&apos;re fine with a monthly hour cap? That&apos;s exactly what we built.
          </p>
        </div>
      </section>

      {/* ============ CTA BAND ============ */}
      <section className="sec" style={{ paddingTop: 42 }}>
        <div className="wrap">
          <div className="cta-band">
            <h2 className="h-display">Claim your free server</h2>
            <p className="section-sub" style={{ margin: "14px auto 28px" }}>
              {unavailable
                ? "Live free-pool numbers aren't available right now — sign up and the create form shows what's open in each region."
                : pools.length === 0
                ? "Free hosting is not available yet — see the paid plans instead."
                : totalOpen > 0
                ? `${pools.map((r) => `${r.code.toUpperCase()}: ${r.freeSlotsOpen} of ${r.freeSlotsTotal}`).join(" · ")} free servers open right now. No card. Sleeps when idle — the tick doesn't lie.`
                : "Free servers are full in every region right now — join the waitlist. No card. Sleeps when idle — the tick doesn't lie."}
            </p>
            <div style={{ display: "flex", gap: 14, justifyContent: "center", flexWrap: "wrap" }}>
              <a href={bandCta.href} className="btn btn-primary btn-lg" {...(bandCta.event ? { "data-umami-event": bandCta.event } : {})}>{bandCta.label}</a>
              <a href="#compare" className="btn btn-lg">See how it compares</a>
            </div>
          </div>
          <p className="mono fs-xs" style={{ color: "var(--text-mute)", textAlign: "center", marginTop: 22 }}>
            Free tier is a limited pilot — hours and free servers are real caps, shown live, no credit card required.
          </p>
        </div>
      </section>

      {/* ============ FAQ ============ */}
      <section className="sec sec-alt" id="faq">
        <div className="wrap">
          <div className="sec-head center" style={{ margin: "0 auto 44px", textAlign: "center" }}>
            <span className="eyebrow">Free tier FAQ</span>
            <h2 className="section-title" style={{ marginTop: 16 }}>Straight answers.</h2>
          </div>
          <Faq items={FREE_FAQ} />
        </div>
      </section>
    </>
  );
}

// The free plan has ended (lib/pricing FREE_PLAN_ENDED, founder 2026-11-05).
// Said plainly, with what a former free user can still do.
function FreePlanEnded() {
  return (
    <main className="wrap doc-wrap">
      <h1 className="section-title">The free plan has ended</h1>
      <div className="blog-prose">
        <p>
          TrueTick now runs on paid plans only. Free servers have been removed. If you had one, we keep
          its most recent backup until December 7, 2026: email{" "}
          <a href="mailto:support@truetick.gg">support@truetick.gg</a> from your account address and we&apos;ll
          send you a download link.
        </p>
        <p>
          Metered servers cost nothing while they sleep and wake when a player joins, so a server you play a
          few hours a week stays cheap. <a href="/pricing">See the prices</a>.
        </p>
      </div>
    </main>
  );
}
