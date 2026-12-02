// The UI's warn boundary — good >=TPS_WARN_FLOOR, warn 15..TPS_WARN_FLOOR,
// bad <15. TPS_WARN_FLOOR (19) sits a touch above the serverstats alerter's
// own down-alert threshold (18 TPS, alerter.go's thresholdDown), so
// degradation is visible on screen before an alert actually trips.
// Exported because more than one surface needs the SAME number: tpsColor
// paints below it, and tick-buckets' worst-stretch rule treats a minute
// below it as a candidate. Inventing a second threshold for the summary
// would be a number with no source.
export const TPS_WARN_FLOOR = 19;

// Honesty invariant: TPS color reflects real tick health, never decorative green.
export function tpsColor(tps: number): string {
  if (tps >= TPS_WARN_FLOOR) return "var(--good)";
  if (tps >= 15) return "var(--warn)";
  return "var(--bad)";
}

// The control plane's tps_source wire values (controlplane.v1.TPSSource,
// ADR-0060). CORE = the core reported its own achieved rate (Forge, NeoForge,
// Pumpkin, and Paper/Purpur below the 1.20.3 tick floor). MEASURED = the
// collector counted it off the world's own tick counter with
// `time query gametime` — NOT `tick query`, which carries mspt, the p95 tail
// and the status word and no achieved rate at all, which is precisely why a
// second command exists. MEASURED covers every core on the `tick` flavor,
// Paper and Purpur from 1.20.3 included; it is not a Vanilla/Fabric-only path.
// UNSPECIFIED is the proto3 zero value and
// means "no TPS reading exists yet" — it is NOT optional/absent on the wire:
// the control plane's grpc-gateway mux (cmd/controlplane/main.go's
// runtime.NewServeMux, no WithMarshalerOption override) uses the
// grpc-gateway v2 default marshaler, which sets protojson
// MarshalOptions.EmitUnpopulated: true — so an unmeasured sample sends the
// literal string "TPS_SOURCE_UNSPECIFIED", never an absent field. Treat a
// missing/undefined value the same as UNSPECIFIED anyway (defensive, and
// convenient for test fixtures written before this field existed) but do not
// assume the wire ever actually omits it.
export type TPSSourceWire = "TPS_SOURCE_UNSPECIFIED" | "TPS_SOURCE_CORE" | "TPS_SOURCE_MEASURED";

// hasTPSReading is the ONE predicate for "does this metric carry an actual
// TPS measurement" — every place that renders a TPS number (not just decides
// whether tick data exists at all, which is `live`) must gate on this
// instead of comparing tpsSource strings inline. `live`/TickLive can be true
// with no TPS reading yet: the `tick` flavor sets it as soon as MSPT/status
// land, before the world-tick-counter rate tracker ever produces a rate
// (first poll after start/wake, or any other measurement gap — e.g. a
// pause-when-empty world). A future/unrecognized wire value is treated as
// "no reading", the same fail-safe default the Go side's explicit switches
// use (fromWireTPSSource, toPBTPSSource).
export function hasTPSReading(tpsSource?: string): boolean {
  return tpsSource === "TPS_SOURCE_CORE" || tpsSource === "TPS_SOURCE_MEASURED";
}

// PAUSED_EMPTY_WORLD_REASON is the one sentence two surfaces need for the same
// state, so it lives once. Both the owner panel's headline tile
// (Dashboard.tsx's noHeadlineHint) and the public /s/<slug> page
// (PublicStatus.tsx) reach it from a healthy, running, EMPTY world on a
// tick-counter core: internal/serverstats/rate.go's Observe returns
// (0, false) when the counter did not advance and no sample confirms a player
// online, because that is the tick loop's own pause-when-empty state, not a
// stall. They ask about different windows — the panel about the 60-second
// headline, the page about the latest poll — but the reason is the same one,
// and duplicating the words is how they drift apart.
export const PAUSED_EMPTY_WORLD_REASON = "No players online, so there's nothing to measure right now.";

// noReadingReason names WHY a live server's LATEST poll carries no TPS reading.
// It is the public page's counterpart to Dashboard.tsx's noHeadlineHint, and it
// splits on the same discriminator for the same reason documented there:
// targetTps — not tpsSource, and not players alone — is what tells a
// tick-counter core (Vanilla/Fabric, and Paper/Purpur from 1.20.3 — the "tick"
// flavor is the only one that parses a target out of `tick query`) apart from a
// core that reports its own rate and keeps doing so at zero players. For the
// latter, an absent reading is never pause-when-empty.
//
// The fallback deliberately does not name a cause: a tick-live sample with no
// rate and players online is rateTracker.Observe's `!had` first-poll case, its
// wall-range rejection, or its overshoot clamp, and this code cannot tell them
// apart. What all three share is that a rate needs a SECOND reading of the
// counter to subtract from, which is what the sentence says.
export function noReadingReason(players: number, targetTps: number): string {
  return targetTps > 0 && players === 0
    ? PAUSED_EMPTY_WORLD_REASON
    : "No rate from the latest poll. A rate needs two readings of the tick counter.";
}

// tpsSeriesValues is hasTPSReading applied to a HISTORY: the values a TPS
// sparkline is allowed to plot. Every one of the three chart call sites
// (Dashboard.tsx, PublicStatus.tsx, badge.ts) goes through this, so they
// cannot drift on what counts as a plottable point.
//
// Why it exists: internal/serverstats' Collector.Series returns every stored
// sample with no TickLive/TPSSource filter, and internal/api's three Series
// loops forward all of them, so points with tps === 0 as a ZERO VALUE (no
// reading — first poll after start/wake, a pause-when-empty world) genuinely
// reach the browser and the badge SVG. Plotted, they drop the line to the
// floor and draw an outage that never happened — worst on
// /s/<slug>/badge.svg?style=card, which customers embed in their own READMEs.
//
// Note what this deliberately does NOT do: it drops the point rather than
// drawing a gap, so the remaining points close up and the line spans a
// shorter window. That is honest — every value plotted was really measured —
// but it is not the full answer. A true break in the line at the absent
// point's x position needs the chart to model missing samples; that is Task
// 10's job, and per-point tpsSource now reaches the browser so it can.
//
// A genuine core-reported 0.0 is KEPT: that is a server that really stopped
// ticking, and hiding it would be the opposite dishonesty.
export function tpsSeriesValues(series: readonly { tps: number; tpsSource?: string }[]): number[] {
  return series.filter((p) => hasTPSReading(p.tpsSource)).map((p) => p.tps);
}

// notKeepingUp mirrors the Discord alerter's THRESHOLD (18 TPS,
// internal/serverstats/alerter.go's thresholdDown) and its second trigger
// (the core's own "lagging" word, `s.TPS < a.thresholdDown || s.TickStatus ==
// "lagging"`). They disagree on WINDOW on purpose: the alerter fires on
// three consecutive polls (a debounce, so it doesn't spam); this badge reads
// the tile's smoothed 60s headline (so it doesn't blink). A few seconds of
// difference at the edges from that is expected.
//
// They ALSO disagree on GATING — this is new as of review round 3 and is
// NOT the same kind of harmless difference as the window. alerter.go's
// Observe returns immediately on TPSSourceUnspecified (before it ever checks
// TickStatus), so the webhook stays silent on a server's first poll after
// start/wake even if the core is already printing "lagging" there. This
// badge's tickStatus check below is deliberately NOT behind that gate (see
// point 1), so it DOES raise the badge in that exact state. This is a
// conscious choice, not an oversight — but it means the claim this comment
// used to make ("they never disagree on the rule") was false the moment
// round 3 chose it, and stayed false in the doc for one more round. Do not
// try to resync the two; if the gating difference is ever undesired, that is
// a decision to make explicitly, in both places at once.
//
// The two branches below are gated differently from EACH OTHER too, on
// purpose, after three rounds of review:
//
// 1. tickStatus fires FIRST and UNGATED — no hasTPSReading check before it.
//    A server's first poll after start/wake can have the core already
//    printing "lagging" (tick query succeeds immediately) while the
//    counter-based tpsSource is still TPS_SOURCE_UNSPECIFIED
//    (rateTracker.Observe needs a SECOND poll to compute a delta — see
//    rate.go). Gating tickStatus behind a "has a TPS reading" check silenced
//    the badge on exactly the first-poll-already-lagging case this feature
//    exists to catch.
// 2. The THRESHOLD branch (headlineTps < 18) requires hasTPSReading — an
//    ACTIVE reading right now, not just a nonzero headlineWindowSeconds.
//    headlineWindowSeconds/headlineTps are always set together by the same
//    computation (serverstats.HeadlineTPS) and, since that function's own
//    Task 9 review fixes (activeTicking/counterRate in rate.go, rounds 2-5),
//    they are always HONEST — a world that empties, or fills, partway
//    through a window no longer dilutes its headline, HeadlineTPS measures
//    over the steps it provably ticked through instead. So a low, post-empty
//    headlineTps is not a math artifact; it is a genuine measurement of how
//    the server was ticking JUST BEFORE it emptied. The badge still should
//    not raise it as an ALARM once the server is sitting empty (tpsSource
//    stays TPS_SOURCE_UNSPECIFIED for as long as pause-when-empty lasts,
//    since that reverts on the SAME rateTracker.Observe path that never
//    changed) — nobody is there to be affected by it anymore. The tile's own
//    number still shows that reading (Dashboard.tsx gates the number on
//    headlineWindowSeconds alone, not on this function), so the information
//    is not hidden — only the escalation to a red "Not keeping up" claim is
//    held back until there is an active reading to back it.
export function notKeepingUp(m: {
  tpsSource?: string;
  tickStatus?: string;
  headlineTps?: number;
  headlineWindowSeconds?: number;
}): boolean {
  if (m.tickStatus === "lagging") return true;
  if (!hasTPSReading(m.tpsSource)) return false;
  if (!m.headlineWindowSeconds) return false;
  return (m.headlineTps ?? 0) < 18;
}
