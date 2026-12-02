import type { PublicServerStatus } from "@/lib/api";
import { hasTPSReading, tpsSeriesValues, noReadingReason, tpsColor } from "@/lib/tps";
import { Sparkline } from "@/components/ui/Sparkline";

/**
 * The hero's right-hand card. Pure and synchronous on purpose: the fetch lives
 * in HeroLive, so every state here is reachable from a test fixture instead of
 * from a live control plane.
 *
 * Honesty gates, all inherited from /s/<slug> (PublicStatus.tsx):
 *  - a TPS number renders only behind hasTPSReading(tpsSource), NEVER behind
 *    `live` alone — `live` goes true as soon as MSPT lands, before the tick
 *    counter has two readings to subtract;
 *  - the sparkline plots tpsSeriesValues() only, so an unmeasured 0 cannot
 *    draw an outage that never happened;
 *  - status === null (control plane unreachable) renders a card with no
 *    numbers, never a 500 and never a placeholder;
 *  - the ASLEEP badge and its copy render only behind wakesOnJoin (not
 *    running, and a join starts it) — the public API collapses every
 *    non-running state into "sleeping", so the state alone cannot say
 *    "asleep". The copy prices nothing (the card can't see flat vs metered)
 *    and times nothing (no wake time is measured); every other state gets a
 *    neutral "not running right now".
 */
export function HeroCard({ slug, status: s }: { slug: string; status: PublicServerStatus | null }) {
  const running = !!s && s.state === "running";
  // C2 (final whole-branch review): "asleep, hibernating on purpose" is a
  // claim about ONE specific state, not "anything other than running". A
  // crashed, stopped or still-provisioning server is not scale-to-zero at
  // work — asleep is true only when the control plane says "hibernated".
  // Review 2026-09-26: the public API never sends "hibernated" — it collapses
  // every non-running state into "sleeping" — so the check above could never
  // fire. wakesOnJoin is the real signal: not running, and a join starts it.
  const asleep = !!s && !running && s.wakesOnJoin === true;
  const reading = !!s && running && s.live && hasTPSReading(s.tpsSource);
  const points = s ? tpsSeriesValues(s.series) : [];

  return (
    <div className="hcard">
      <div className="hcard-top">
        <span className="mono">{s?.displayLabel || slug}</span>
        {reading ? (
          <span className="hcard-badge live"><i />LIVE</span>
        ) : running ? (
          <span className="hcard-badge live"><i />ONLINE</span>
        ) : asleep ? (
          <span className="hcard-badge zzz"><i />ASLEEP</span>
        ) : (
          <span className="hcard-badge off"><i />—</span>
        )}
      </div>

      {reading ? (
        <>
          <div className="hcard-stats">
            <div className="hcard-stat">
              <div className="k">TPS</div>
              <div className="v" style={{ color: tpsColor(s!.tps) }}>{s!.tps.toFixed(1)}</div>
            </div>
            <div className="hcard-stat">
              <div className="k">MSPT</div>
              <div className="v">{s!.mspt.toFixed(1)}<small>ms</small></div>
            </div>
            <div className="hcard-stat">
              <div className="k">Players</div>
              <div className="v">{s!.players}</div>
            </div>
          </div>
          <div className="hcard-graph" data-points={String(points.length)}>
            <div className="hcard-graph-head mono">
              {/* No current-value readout here on purpose: the stat tile
                  above already shows this exact number at 40px, and
                  duplicating it made "20.0" ambiguous to find on the page. */}
              <span>TPS · recent history</span>
            </div>
            {/* max mirrors Dashboard.tsx:352 — targetTps when the core reports
                one, else the 20 TPS ceiling. Never 0: Sparkline divides by max
                and a zero turns every coordinate into NaN (Dashboard.tsx:447). */}
            {/* Line only, no area fill: a steady 20 TPS sits on the ceiling,
                and the fill under it rendered as a solid green block that
                read as a placeholder, not a chart (unslop pass 2026-11-06). */}
            <Sparkline values={points} max={s!.targetTps || 20} label="TPS history" fill={false} />
          </div>
          <div className="hcard-foot mono">
            measured on this server, not a demo · <a href={`/s/${slug}`}>full public status →</a>
          </div>
        </>
      ) : (
        <div className="hcard-empty">
          <p className="hcard-empty-line">
            {!s
              ? "Live status is temporarily unavailable."
              : running
                ? noReadingReason(s.players, s.targetTps ?? 0)
                : asleep
                  // Mirrors PublicStatus.tsx's own wording verbatim — no price,
                  // no wake-time figure: this card can't see the server's
                  // plan (flat vs metered), and $0/hr is false on flat.
                  // Same sentence as PublicStatus.tsx. No price (the card can't see
                  // the plan) and no wake time (none is measured).
                  ? "This server is asleep right now. It's set to start when a player joins, and the first connection waits while it boots."
                  // Any other non-running state (crashed, stopped, still
                  // provisioning, or a malformed/defaulted status) is NOT a
                  // scale-to-zero story — say only what's true.
                  : "This server is not running right now."}
          </p>
          <div className="hcard-foot mono">
            <a href={`/s/${slug}`}>full public status →</a>
          </div>
        </div>
      )}
    </div>
  );
}

/**
 * What the hero shows while HeroLive is still fetching — the page streams now
 * (a Suspense boundary in app/(marketing)/page.tsx) instead of holding the first
 * byte for the showcase status. No number, no state claim: only that the
 * reading is on its way. min-height keeps the hero from jumping when the real
 * card lands (.hcard-pending, landing.css).
 */
export function HeroCardPending({ slug }: { slug: string }) {
  return (
    <div className="hcard hcard-pending" aria-busy="true">
      <div className="hcard-top">
        <span className="mono">{slug}</span>
        <span className="hcard-badge off"><i />…</span>
      </div>
      <div className="hcard-empty">
        <p className="hcard-empty-line">Reading live status…</p>
        <div className="hcard-foot mono">
          <a href={`/s/${slug}`}>full public status →</a>
        </div>
      </div>
    </div>
  );
}
