import { IconChevronRight } from "@/components/icons";
import { DISCORD_INVITE } from "@/lib/links";
import { FREE_GRANT_HOURS, FREE_PLAN_ENDED, FREE_RAM_GB } from "@/lib/pricing";

type Plan = {
  id: string;
  pop: boolean;
  name: string;
  blurb: string;
  amount: string; // "—" → "On request"
  unit?: string; // "/GB-hr" | "/mo" | "" — omitted when amount === "—"
  feats: string[];
  href?: string; // override CTA target (default /dashboard)
};

const PLANS: Plan[] = [
  {
    id: "free",
    pop: false,
    name: "Free",
    blurb: "A free server that plays paid. Limited slots.",
    amount: "$0",
    // Regions are appended from the live freeRegions slot (FreeRegions.tsx),
    // never typed here: which regions run a free pool is operator config.
    unit: `/mo · ${FREE_RAM_GB} GB`,
    feats: [
      `${FREE_GRANT_HOURS} active hours / month`,
      // A reserved SHARE (2 GB tier baseline), not a whole CPU.
      "Dedicated CPU share, not oversold",
      "No queue, no ads, live TPS",
      "Paper/Purpur/Vanilla + plugins",
      "Limited slots: claim one or join the waitlist",
    ],
    href: "/free",
  },
  {
    id: "metered",
    pop: false,
    name: "Metered",
    // Billed while awake (incl. the idle wait after the last player), not per
    // played hour — see IDLE_SLEEP_MINUTES in lib/pricing.
    blurb: "Billed while the server is awake. Sleeping is free.",
    amount: "$0.012",
    unit: "/GB-hr",
    feats: [
      "Scale-to-zero + wake-on-join",
      "Guaranteed CPU, not oversold",
      "Live TPS/MSPT on tick-capable cores",
      "Web console, file manager, backups",
      "Suits irregular play",
    ],
  },
  {
    id: "flat",
    pop: true,
    name: "Flat 24/7",
    blurb: "Always online. From $3/GB per month.",
    amount: "$12",
    unit: "/mo · 4 GB",
    // No "priority node" (pickNodeForCreate places flat and metered alike) and
    // no alerts line (the Alerts tab has no plan check — it is not a Flat perk).
    feats: [
      "Server online around the clock",
      "Guaranteed CPU, not oversold",
      "Tiers from 2 GB to 16 GB ($48/mo)",
      "Everything in Metered",
    ],
  },
  {
    id: "event",
    pop: false,
    name: "Event",
    blurb: "Tournaments on demand. Big cores, just for the weekend.",
    amount: "—",
    href: DISCORD_INVITE,
    // No on-call promise: there is no support SLA (/contact) and no rota
    // behind one. What an event offer includes is the founder's call.
    feats: [
      "Beefy cores under load",
      "Spun up for your date/time",
      "Velocity network on request",
      "Pay only for the event window",
    ],
  },
];

// `alt` — чередование фонов задаёт страница: лендинг перед этим блоком уже несёт
// alt-секцию (#calc), поэтому передавала alt={false}; с 2026-11-09 калькулятора на главной нет, но alt={false} остаётся: на телефоне цены встают под #honesty (band).
// `freeRegions` — живой список регионов Free (<FreeRegions />, async server
// component); страница передаёт его слотом, чтобы этот компонент остался
// синхронным и не тянул server-only lib/api. Без слота карточка регион не называет.
// `home` (landing compression, 2026-11-09): the home page shows the two plans
// anyone can buy right now and points to the calculator on
// /minecraft-server-cost instead of embedding it as a second money section.
// The Event card stays on /pricing.
export function PricingSection({ heading, sub, noHead, alt = true, freeRegions, home = false }: { heading?: string; sub?: string; noHead?: boolean; alt?: boolean; freeRegions?: React.ReactNode; home?: boolean } = {}) {
  // Plan names are h2 on the standalone /pricing page (noHead → they sit directly
  // under the page h1, so h3 would skip a level) and h3 on the landing (nested
  // under the section h2). Keeps heading-order clean without changing the look.
  const PlanTag = (noHead ? "h2" : "h3") as "h2" | "h3";
  return (
    <section className={"sec" + (alt ? " sec-alt" : "")} id="pricing">
      <div className="wrap">
        {!noHead && (
          <div className="sec-head">
            <span className="eyebrow">Pricing</span>
            <h2 className="section-title">{heading ?? "Pay by the hour or a flat monthly rate"}</h2>
            <p className="section-sub">{sub ?? "You can switch plans or download your data at any time."}</p>
          </div>
        )}
        <div className="price-grid">
          {PLANS.filter((p) => !(FREE_PLAN_ENDED && p.id === "free") && !(home && p.id === "event")).map((p) => (
            <div className={"price" + (p.pop ? " pop" : "")} key={p.id}>
              {/* No badge: "Community pick" implied popularity data that nothing
                  in code or config backs (honesty invariant). The card keeps
                  its visual emphasis — a layout choice, not a claim.
                  No category tag above the name either (unslop pass
                  2026-11-06): "METERED" over "Metered" said one word twice. */}
              <PlanTag>{p.name}</PlanTag>
              <div className="blurb">{p.blurb}</div>
              {p.amount === "—" ? (
                <div className="amt">On request</div>
              ) : (
                <div className="amt">{p.amount}<small>{p.unit}{p.id === "free" ? freeRegions : null}</small></div>
              )}
              <ul>
                {p.feats.map((x) => (
                  <li key={x}><span className="ck"><IconChevronRight size={16} /></span><span>{x}</span></li>
                ))}
              </ul>
              <a href={p.href ?? "/signup"} className={"btn" + (p.pop ? " btn-primary" : "")}
                data-umami-event={`cta-plan-${p.id}`}
                {...(p.href?.startsWith("http") ? { target: "_blank", rel: "noopener noreferrer" } : {})}>

                {p.amount === "—" ? "Contact us" : "Choose"}
              </a>
            </div>
          ))}
        </div>
        <p className="fs-sm" style={{ color: "var(--text-mute)", marginTop: 22, textAlign: "center" }}>
          {/* One rule per paid plan, each named: this note sits under the Free
              and Flat cards too (internal/billing/meter.go, flat.go). */}
          Pricing estimate (USD), not a quote. Metered bills active GB-hours; Flat bills each UTC day a server runs.
        </p>
        {!noHead && (
          <p style={{ textAlign: "center", marginTop: 10 }}>
            {home && (
              <>
                <a href="/minecraft-server-cost" style={{ color: "var(--grass-bright)" }} data-umami-event="cta-calculator">Price your own hours →</a>
                {" · "}
              </>
            )}
            <a href="/pricing" style={{ color: "var(--grass-bright)" }}>Full pricing and the per-tier table →</a>
          </p>
        )}
      </div>
    </section>
  );
}
