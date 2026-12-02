import type { AdminServer } from "@/lib/api";
import { hasTPSReading } from "@/lib/tps";

// Presentation thresholds (read-only, not runtime config).
export const TPS_WARN = 18;    // Paper ideal is 20 TPS; below this the tick is slipping.
export const MSPT_WARN = 45;   // >50ms cannot hold 20 TPS; warn a little before the cliff.
export const STUCK_MIN = 5;    // minutes in a transitional state before we flag it.

export type AttentionItem = {
  kind: "offender" | "not-reporting" | "stuck" | "quota" | "install-error" | "start-error";
  severity: "warn" | "crit";
  href: string;
  // Server items also carry the forensics view (timeline/logs/operations) as a
  // secondary link.
  forensicsHref?: string;
  label: string;
  detail: string;
  // tps/mspt are set ONLY on "offender" items, so worst-first ordering (mspt
  // desc, then tps asc) can compare within same-severity offenders without
  // affecting any other kind's stable order.
  tps?: number;
  mspt?: number;
};

// Fleet-wide players-online snapshot. Sums only live samples: live == false
// means the backend sent players = 0 as "no data", not "zero players", so a
// stale row must neither add to the total nor count as a live server. A
// RUNNING server without live stats is surfaced as notReporting so the total
// can say it may undercount; sleeping/stopped servers genuinely have nobody
// online and are not "missing data".
export function playersOnline(servers: AdminServer[]): { players: number; liveServers: number; notReporting: number } {
  let players = 0, liveServers = 0, notReporting = 0;
  for (const row of servers) {
    if (row.live) {
      players += row.players;
      liveServers++;
    } else if (row.server.state === "running") {
      notReporting++;
    }
  }
  return { players, liveServers, notReporting };
}

// Server problems only. Negative balances are deliberately not attention items:
// a pile of accounts sits a few cents below zero after the last billing tick,
// which is not actionable from here — the Accounts tab shows balances.
export function computeAttention(servers: AdminServer[], nowMs: number): AttentionItem[] {
  const items: AttentionItem[] = [];
  for (const row of servers) {
    const s = row.server;
    // Primary link = the full owner view: admins reach ANY server through the
    // panel's owner-resolution + ownsOrAdmin (trusted gateway asserts the
    // owner's account). Forensics (timeline/logs/operations) is the secondary.
    const href = `/dashboard/servers/${s.id}`;
    const forensicsHref = `/dashboard/admin/servers/${s.id}`;
    if (s.state === "running" && row.live) {
      // live=true means tick data is real (mspt below), but NOT necessarily
      // that a TPS reading exists yet — the `tick` flavor can set it before
      // the tick-counter rate tracker ever produces a rate (first poll
      // after start/wake, or a pause-when-empty world running exactly as
      // configured, forever while empty). Without this gate, that state's
      // fabricated "TPS 0.0" always cleared `tps < 10`, permanently pinning
      // a perfectly healthy server to the top of the crit list.
      const measured = hasTPSReading(row.tpsSource);
      if ((measured && row.tps < TPS_WARN) || row.mspt > MSPT_WARN) {
        items.push({
          kind: "offender",
          severity: (measured && row.tps < 10) || row.mspt > 100 ? "crit" : "warn",
          href, forensicsHref, label: s.hostname,
          detail: measured
            ? `TPS ${row.tps.toFixed(1)} · MSPT ${row.mspt.toFixed(0)}ms`
            : `MSPT ${row.mspt.toFixed(0)}ms (TPS not measured yet)`,
          tps: measured ? row.tps : undefined, mspt: row.mspt,
        });
      }
    } else if (s.state === "running" && !row.live) {
      items.push({ kind: "not-reporting", severity: "warn", href, forensicsHref, label: s.hostname, detail: "running, no live tick stats" });
    }
    if ((s.state === "starting" || s.state === "stopping") && s.updatedAt) {
      const mins = (nowMs - Date.parse(s.updatedAt)) / 60000;
      if (mins > STUCK_MIN) {
        items.push({ kind: "stuck", severity: "warn", href, forensicsHref, label: s.hostname, detail: `${s.state}, updated ${Math.round(mins)}m ago` });
      }
    }
    if (s.quotaExceeded) items.push({ kind: "quota", severity: "crit", href, forensicsHref, label: s.hostname, detail: "disk quota exceeded" });
    // Gated on the state: the success-path clear of installError is a one-shot
    // report from agent nodes and can be lost, leaving a healthy server flagged.
    if (s.state === "install_failed" && s.installError) items.push({ kind: "install-error", severity: "crit", href, forensicsHref, label: s.hostname, detail: "install failed" });
    if (s.startError) items.push({ kind: "start-error", severity: "crit", href, forensicsHref, label: s.hostname, detail: "start failed" });
  }
  // Total order via an explicit key tuple (a comparator that returns 0 for
  // some pairs but not others isn't transitive — see the "not-reporting
  // sandwiched between two offenders" regression test): crit before warn;
  // within the same severity, offenders before everything else; within
  // offenders, worst-first (higher MSPT first, then lower TPS first);
  // Array.sort is stable so any remaining same-severity non-offender pairing
  // keeps insertion order.
  const severityRank = (it: AttentionItem) => (it.severity === "crit" ? 0 : 1);
  return items.sort((a, b) => {
    const severityDiff = severityRank(a) - severityRank(b);
    if (severityDiff !== 0) return severityDiff;
    const aIsOffender = a.kind === "offender";
    const bIsOffender = b.kind === "offender";
    if (aIsOffender !== bIsOffender) return aIsOffender ? -1 : 1;
    if (aIsOffender && bIsOffender) {
      const msptDiff = (b.mspt ?? 0) - (a.mspt ?? 0);
      if (msptDiff !== 0) return msptDiff;
      // An offender with no TPS reading is UNRANKED on this axis, not "0.0
      // TPS". `(a.tps ?? 0) - (b.tps ?? 0)` treated the absence as the worst
      // value there is, so an MSPT-only offender (tps: undefined above — a
      // paused-when-empty world, or a first poll after a wake) sorted ahead of
      // a server genuinely crawling at 4 TPS on the same MSPT. That is the
      // fabricated-zero defect this branch removed from every renderer,
      // surviving in a comparator.
      //
      // Measured first (they carry a number that can be compared), unmeasured
      // after, insertion order among themselves. Still a TOTAL order — the key
      // tuple gains one boolean component and the unmeasured group compares
      // equal by a CONSTANT, so the comparator stays transitive, which is the
      // property the "not-reporting sandwiched between two offenders"
      // regression test exists to protect.
      const aMeasured = a.tps !== undefined;
      const bMeasured = b.tps !== undefined;
      if (aMeasured !== bMeasured) return aMeasured ? -1 : 1;
      if (aMeasured && bMeasured) return a.tps! - b.tps!;
      return 0;
    }
    return 0;
  });
}
