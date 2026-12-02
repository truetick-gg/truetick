import { Sparkline } from "@/components/ui/Sparkline";
import { StatusChip } from "@/components/ui/StatusChip";
import { CopyChip } from "@/components/ui";
import { tpsColor, hasTPSReading, tpsSeriesValues, noReadingReason } from "@/lib/tps";
import { embedSnippets, embedLabel } from "@/lib/embed";
import type { PublicServerStatus } from "@/lib/api";

export function uptime(s: number): string {
  if (s <= 0) return "—";
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60);
  return h > 0 ? `${h}h ${m}m` : `${m}m`;
}

// Honest empty-state for the 24h/7d rollups: a brand-new server (or one that
// hasn't had a sample window yet) has no history to report — never render a
// fabricated 0 players / 0% uptime as if it were a measurement.
function peakText(n: number): string {
  return n > 0 ? String(n) : "—";
}
function uptimePctText(pct: number): string {
  return pct > 0 ? `${pct.toFixed(1)}%` : "—";
}

/**
 * /s/<slug> — the public page of one server: where a stranger (a player, a
 * README reader, a Discord link) meets it.
 *
 * Re-laid 2026-09-26 (public-pages pass): the numbers used to sit straight on
 * the page grid in a narrow mono column — the decorative twinkle cells showed
 * through under the text (they only paint where no surface covers the grid),
 * the join address was at the bottom, and the owner-facing embed snippets were
 * the biggest thing on a visitor's page. Now: the address to join first, the
 * readings in one card of tiles (the hero card's visual language), the embed
 * folded under a disclosure. Every honesty gate below is unchanged.
 */
export function PublicStatus({ slug, s }: { slug: string; s: PublicServerStatus }) {
  const title = s.displayLabel || slug;
  const running = s.state === "running";
  // Строки встраивания — общий helper с панелью настроек (lib/embed.ts):
  // владелец видит там ровно то же, что гость видит здесь.
  const { pageUrl, badgeUrl, html: htmlEmbed, markdown: markdownEmbed } = embedSnippets(slug, s.displayLabel);
  // Only points that carry an actual reading may be plotted — see
  // tpsSeriesValues (lib/tps.ts) for why an unmeasured 0 is not a dip.
  const tpsSeries = tpsSeriesValues(s.series);
  return (
    <main className="wrap pub-wrap">
      <header className="pub-head">
        <div className="pub-title">
          <h1 className="section-title">{title}</h1>
          <StatusChip state={s.state} baked />
        </div>
        <p className="mono pub-meta">
          {s.flavor} {s.version} · {s.nodeLabel || s.region}{s.live ? " · live numbers, at most 15s old" : ""}
        </p>
      </header>

      {s.addr && (
        <div className="block pub-join">
          <div className="pub-k mono">Join this server</div>
          <CopyChip text={s.addr} />
          <p className="mono fs-xs pub-hint">Minecraft Java: Multiplayer → Add Server → paste the address.</p>
        </div>
      )}

      {s.live ? (
        <section className="block pub-card" aria-label="Live readings">
          <div className="pstat-grid">
            {/* live=true means tick data is real (mspt/players below), but NOT
                necessarily that a TPS reading exists yet — the `tick` flavor
                can set it before the tick-counter rate tracker ever produces
                a rate (first poll after start/wake). Never print a
                fabricated 0.0 on this — the most public surface in the
                product. */}
            <div className="pstat">
              <div className="k">TPS</div>
              {hasTPSReading(s.tpsSource) ? (
                <div className="v" style={{ color: tpsColor(s.tps) }}>{s.tps.toFixed(1)}</div>
              ) : (
                <div className="v" style={{ color: "var(--text-mute)" }}>—</div>
              )}
            </div>
            <div className="pstat"><div className="k">MSPT</div><div className="v">{s.mspt.toFixed(1)}<small>ms</small></div></div>
            <div className="pstat"><div className="k">Players</div><div className="v">{s.players}</div></div>
            <div className="pstat"><div className="k">Uptime</div><div className="v">{uptime(s.uptimeSeconds)}</div></div>
          </div>
          {/* An honest absence still owes a reason. The em-dash above is
              indefinite on the two states this page reaches most: a healthy
              always-on world sitting empty parks its tick loop, so
              rateTracker.Observe (rate.go) reports no rate for as long as
              nobody is on — and this page and its embeddable badge are where a
              stranger meets the server. The owner's panel has carried the same
              sentence since Task 9 (Dashboard.tsx's noHeadlineHint); without it
              here, a permanent "—" in someone's README reads as broken rather
              than as honest. Rendered under the whole row rather than inside
              the TPS tile so the four tiles keep one height. */}
          {!hasTPSReading(s.tpsSource) && (
            <p className="mono fs-sm pub-note">{noReadingReason(s.players, s.targetTps ?? 0)}</p>
          )}
          {s.series.length >= 2 && (
            <div className="pub-graphs">
              {/* The two sparklines are gated SEPARATELY on purpose. MSPT is
                  real on every tick-live point, so it plots the whole window.
                  TPS is not: an unmeasured point carries tps 0 as a zero
                  value, and plotting it draws an outage that never happened on
                  the most public page we have. tpsSeriesValues drops those, so
                  the count here is what was actually measured — never the raw
                  window length, which would overstate what the line shows. */}
              {tpsSeries.length >= 2 && (
                <div className="pub-graph">
                  <div className="pub-graph-head mono">TPS · last {tpsSeries.length} samples</div>
                  <Sparkline values={tpsSeries} max={20} label="TPS history" />
                </div>
              )}
              <div className="pub-graph">
                <div className="pub-graph-head mono">MSPT · cap 50ms</div>
                <Sparkline values={s.series.map((x) => x.mspt)} max={50} stroke="var(--text-dim)" label="MSPT history" />
              </div>
            </div>
          )}
          <div className="pstat-grid pstat-sm">
            <div className="pstat"><div className="k">Peak players · 24h</div><div className="v">{peakText(s.peakPlayers24h)}</div></div>
            <div className="pstat"><div className="k">Peak players · 7d</div><div className="v">{peakText(s.peakPlayers7d)}</div></div>
            <div className="pstat"><div className="k">Uptime · 24h</div><div className="v">{uptimePctText(s.uptimePct24h)}</div></div>
            <div className="pstat"><div className="k">Uptime · 7d</div><div className="v">{uptimePctText(s.uptimePct7d)}</div></div>
          </div>
        </section>
      ) : (
        <div className="block pub-card pub-empty">
          <p className="mono">
            {running
              ? "Live metrics appear moments after boot."
              // Only wakesOnJoin may promise a start: state says "sleeping" for a
              // stopped or errored server too, and an owner can turn the wake
              // off (the proxy then kicks the player). No wake time either —
              // none is measured.
              : s.wakesOnJoin
                ? "This server is asleep right now. It's set to start when a player joins, and the first connection waits while it boots."
                : "This server isn't running right now, and a join won't start it. Its owner starts it from the panel."}
          </p>
        </div>
      )}

      {/* Owner-facing, so folded: a visitor came for the numbers, not for
          snippets. The live badge itself is the preview. */}
      <details className="block pub-embed">
        <summary className="mono">Embed a live badge in a README, on Discord or on your site</summary>
        <div className="pub-embed-body">
          {/* eslint-disable-next-line @next/next/no-img-element -- a live SVG badge, not a static asset */}
          <img src={badgeUrl} alt={`${embedLabel(s.displayLabel, slug)} status badge`} height={40} loading="lazy" className="pub-badge" />
          <p className="mono fs-sm pub-hint">Fetches fresh numbers on every load.</p>
          <div className="pub-embed-rows">
            <div>
              <label className="field-label">HTML</label>
              <CopyChip text={htmlEmbed} />
            </div>
            <div>
              <label className="field-label">Markdown</label>
              <CopyChip text={markdownEmbed} />
            </div>
            <div>
              <label className="field-label">Discord (plain link)</label>
              <CopyChip text={pageUrl} />
            </div>
          </div>
          <p className="mono fs-sm pub-hint">
            Add <code>?style=card</code> to the badge URL for the richer card variant with players and uptime.
          </p>
        </div>
      </details>

      <div className="block pub-cta">
        <p className="mono">
          Live metrics by <a href="/">truetick.gg</a>, the host that doesn&apos;t oversell your server.
        </p>
        <a href="/signup" className="btn btn-primary">Start your own →</a>
      </div>
    </main>
  );
}
