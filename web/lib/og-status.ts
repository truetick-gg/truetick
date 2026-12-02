import type { PublicServerStatus } from "@/lib/api";
import { hasTPSReading } from "@/lib/tps";

export type OgStatusModel = {
  label: string;
  live: boolean;
  tpsText: string;
  tpsColor: string;
  msptText: string;
  playersText: string;
  uptimeText: string;
  stateText: string;
  sub: string;
};

// Concrete hex bands (Satori can't resolve CSS vars). Mirrors lib/tps bands +
// tokens.css values: good>=19 #54e088, warn 15..19 #f4b14a, bad <15 #f2585d.
// Shared with lib/badge (status badge SVG) — single source of truth for the
// TPS color bands so the OG image and the badge never drift apart.
export function tpsColorHex(tps: number): string {
  if (tps >= 19) return "#54e088";
  if (tps >= 15) return "#f4b14a";
  return "#f2585d";
}

function fmtUptime(sec: number): string {
  if (sec <= 0) return "—";
  const h = Math.floor(sec / 3600);
  const m = Math.floor((sec % 3600) / 60);
  return h > 0 ? `${h}h ${m}m` : `${m}m`;
}

export function ogStatusModel(slug: string, s: PublicServerStatus): OgStatusModel {
  const sub = [
    [s.flavor, s.version].filter(Boolean).join(" "),
    s.nodeLabel || s.region,
  ].filter(Boolean).join(" · ");
  if (!s.live) {
    return {
      label: s.displayLabel || slug,
      live: false,
      tpsText: "—", tpsColor: "#7e948a",
      msptText: "—", playersText: "—", uptimeText: "—",
      // Review 2026-09-26: this used to say "Sleeping · scale-to-zero" for every
      // non-live server. Same three states as the badge (lib/badge.ts).
      stateText: s.state === "running" ? "Online" : s.wakesOnJoin ? "Sleeping · wakes on join" : "Offline",
      sub,
    };
  }
  // live=true means tick data is real (mspt/players below), but NOT
  // necessarily that a TPS reading exists yet — see badge.ts's identical
  // note. This card is public (shared as a link preview), so it must not
  // print a fabricated 0.0 any more than the badge does.
  const measured = hasTPSReading(s.tpsSource);
  return {
    label: s.displayLabel || slug,
    live: true,
    tpsText: measured ? s.tps.toFixed(1) : "—",
    tpsColor: measured ? tpsColorHex(s.tps) : "#7e948a",
    msptText: `${s.mspt.toFixed(1)} ms`,
    playersText: String(s.players),
    uptimeText: fmtUptime(s.uptimeSeconds),
    stateText: "LIVE",
    sub,
  };
}
