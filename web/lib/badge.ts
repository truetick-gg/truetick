import type { PublicServerStatus } from "@/lib/api";
import { tpsColorHex } from "@/lib/og-status";
import { hasTPSReading, tpsSeriesValues, noReadingReason } from "@/lib/tps";

export type BadgeModel = {
  label: string; live: boolean;
  tpsText: string; tpsColor: string; stateText: string;
  playersText: string; uptimeText: string; peakText: string;
  // MEASURED TPS values only, oldest→newest, for the sparkline (card style).
  // Unmeasured points are already filtered out (tpsSeriesValues) — the
  // renderer must never re-derive this from s.series.
  series: number[];
  // Why tpsText is "—" on a LIVE server; "" whenever a reading exists (and on
  // the sleeping badge, where stateText IS the reason).
  //
  // Deliberately NOT drawn. The default badge is 196x40 and the ?style=card
  // variant 256x60 (badge.svg/route.ts), both with the TPS number already at
  // 20-24px, and every short form that would fit is a claim this model cannot
  // back: "paused" and "empty" name ONE of the states behind the em-dash, and
  // the same "—" also covers a first poll after a wake and a poll-gap
  // rejection (internal/serverstats/rate.go's Observe). Squeezing an
  // approximation into the pixels to avoid an em-dash would trade an honest
  // absence for a plausible-sounding guess, which is the trade this whole
  // branch exists to refuse. The reason belongs on the /s/<slug> page the
  // badge links to, and it is now there (PublicStatus.tsx).
  //
  // It still rides HERE because the badge has one text channel with no width
  // limit — the SVG's aria-label — and that channel used to render as
  // "survival — — TPS · live", which is not comprehensible to anyone reading
  // it aloud. See badgeAriaLabel below.
  noReadingHint: string;
  // The small second line of a non-live CARD badge: "wakes on join" only when
  // the control plane says a join starts this server (wakesOnJoin), else "".
  wakeLine: string;
};

const NO_READING_COLOR = "#7e948a"; // same neutral used for the sleeping state

// A non-live badge says only what it knows (review 2026-09-26: it used to
// print "sleeping · wakes on join · scale-to-zero" for every non-live server).
// "online": running, no reading yet. "sleeping": a join starts it
// (wakesOnJoin). "offline": anything else — stopped, failed, wake-off, or an
// account a wake would refuse; the badge never says which.
function nonLiveState(s: PublicServerStatus): string {
  if (s.state === "running") return "online";
  return s.wakesOnJoin ? "sleeping" : "offline";
}

// Pure data model for the badge SVG (no rendering here — Task 6). style is
// unused for now (both "default" and "card" share the same fields; "card"
// additionally renders `series` as a sparkline) but is part of the contract
// so the renderer can branch on layout without another data pass.
export function badgeModel(slug: string, s: PublicServerStatus, _style: "default" | "card"): BadgeModel {
  const label = s.displayLabel || slug;
  if (!s.live) {
    return {
      label, live: false,
      tpsText: "—", tpsColor: NO_READING_COLOR, stateText: nonLiveState(s),
      playersText: "—", uptimeText: "—", peakText: "—",
      series: [],
      // A sleeping server's em-dash already has its reason printed next to it:
      // stateText. Adding a second one would explain the same absence twice.
      noReadingHint: "",
      wakeLine: s.state !== "running" && s.wakesOnJoin ? "wakes on join" : "",
    };
  }
  // live=true means tick data is real (players/uptime below), but NOT
  // necessarily that a TPS reading exists yet — the `tick` flavor can set
  // TickLive before the tick-counter rate tracker ever produces a rate
  // (first poll after start/wake). This is the most public surface in the
  // product (the badge anyone can embed); a fabricated "0.0" here would be a
  // red badge on a perfectly healthy server.
  const measured = hasTPSReading(s.tpsSource);
  return {
    label, live: true,
    tpsText: measured ? s.tps.toFixed(1) : "—",
    tpsColor: measured ? tpsColorHex(s.tps) : NO_READING_COLOR,
    stateText: "live",
    wakeLine: "",
    playersText: String(s.players),
    uptimeText: s.uptimePct24h > 0 ? `${s.uptimePct24h.toFixed(1)}%` : "—",
    peakText: s.peakPlayers24h > 0 ? String(s.peakPlayers24h) : "—",
    // Unmeasured points are dropped, not plotted as 0 — this array becomes a
    // polyline in badge.svg?style=card, which customers embed in their own
    // READMEs, so a zero here paints a public outage that never happened.
    // Fewer points is safe: sparklinePoints() renders nothing below 2.
    series: tpsSeriesValues(s.series ?? []),
    noReadingHint: measured ? "" : noReadingReason(s.players, s.targetTps ?? 0),
  };
}

// badgeAriaLabel is the SVG's accessible name — the badge's only text channel
// with no width budget, and the only place the reason for an em-dash can go
// without drawing a claim the model can't back (see BadgeModel.noReadingHint).
//
// Both styles went through the same inline template before this, which printed
// "survival — — TPS · live" whenever tpsText was the em-dash: two dashes, one
// standing for the missing number and one for the separator, and nothing at all
// saying a reading is absent rather than zero. A screen reader gets the state
// spelled out instead.
export function badgeAriaLabel(m: BadgeModel): string {
  if (m.tpsText === "—") {
    return `${m.label} — no TPS reading · ${m.stateText}${m.noReadingHint ? `. ${m.noReadingHint}` : ""}`;
  }
  return `${m.label} — ${m.tpsText} TPS · ${m.stateText}`;
}
