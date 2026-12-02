// Single source for the Minecraft core types the panel offers.
// Client-safe (no server-only imports): consumed by CreateServerForm and
// VersionChange. NOT the full list behind the API's validServerTypes
// (internal/api/service.go): VELOCITY is publicly offered too, but through the
// separate proxy preset (isProxyType below), not this file's type list. And
// the API also carries hidden, allowlist-gated types (currently PUMPKIN, see
// experimentalServerTypes there); those must stay OUT of this file, or they
// leak into the public create-server UI.
//
// The version LIST is no longer hardcoded — it is fetched live from the Mojang
// manifest via getMinecraftVersions() (internal/mcversions). FALLBACK_VERSIONS
// is only used when that fetch fails, so the dropdown is never empty. Mirror of
// internal/mcversions.DefaultFallback (release-only, newest-first).
export const FALLBACK_VERSIONS = ["1.21.4", "1.21.1", "1.20.6", "1.20.4", "1.19.4", "1.18.2", "1.16.5"];

// versionOptions composes the dropdown list: the "LATEST" sentinel (itzg pulls
// the newest build on each start) is always pinned first, followed by the live
// release list (or FALLBACK_VERSIONS when empty/absent), deduped. Any stray
// "LATEST" in the source is dropped so it appears exactly once at the top.
export function versionOptions(list?: string[]): string[] {
  const base = (list && list.length ? list : FALLBACK_VERSIONS).filter((v) => v && v !== "LATEST");
  return ["LATEST", ...Array.from(new Set(base))];
}

export const PLUGIN_TYPES: [string, string][] = [
  ["PAPER", "Paper"],
  ["PURPUR", "Purpur"],
  ["VANILLA", "Vanilla"],
];

export const LOADER_TYPES: [string, string][] = [
  ["FABRIC", "Fabric"],
  ["FORGE", "Forge"],
  ["NEOFORGE", "NeoForge"],
];

export const ALL_TYPES: [string, string][] = [...PLUGIN_TYPES, ...LOADER_TYPES];

// isProxyType reports whether a server type is a network proxy (Velocity) rather
// than a game server. Proxies route players between backend servers; they have
// no world tick, so the panel gates world metrics (TPS/MSPT) and offers network
// management on them instead (server-networks). Kept here as the single source so
// the metrics dashboard, the server-detail page, and the create form agree.
export function isProxyType(type?: string): boolean {
  return (type ?? "").toUpperCase() === "VELOCITY";
}

// The Minecraft release that introduced the vanilla `tick` command — the only way
// Vanilla and Fabric report tick performance (official 1.20.3 release notes).
// Also the version Paper/Purpur started answering the SAME command instead of
// their own /tps+/mspt (collector.go's flavorFor, measured on prod 2026-07-31)
// — versionAtOrAbove below is shared by both floor checks that use it.
const TICK_QUERY_FLOOR: readonly [number, number, number] = [1, 20, 3];
/** The same floor for copy ("from Minecraft 1.20.3"), so a page never retypes it. */
export const TICK_QUERY_FLOOR_LABEL = TICK_QUERY_FLOOR.join(".");

// versionAtOrAbove reports whether `version` parses to at least `floor`.
// An unreadable version string (LATEST, SNAPSHOT, 23w31a, or absent) counts
// as AT-OR-ABOVE: being unable to read a version is not evidence that it is
// below anything, and "this core is below the floor" is a claim like any
// other — it needs a version we could actually read.
function versionAtOrAbove(version: string | undefined, floor: readonly [number, number, number]): boolean {
  const m = /^(\d+)\.(\d+)(?:\.(\d+))?/.exec(version ?? "");
  if (!m) return true;
  const parts = [Number(m[1]), Number(m[2]), Number(m[3] ?? 0)];
  for (let i = 0; i < 3; i++) {
    if (parts[i] !== floor[i]) return parts[i] > floor[i];
  }
  return true;
}

// tickCapableCore reports whether the metrics poller can read tick stats off a
// core at a given version. PAPER/PURPUR answer /tps + /mspt and FORGE/NEOFORGE
// answer `<loader> tps` on every version we offer. VANILLA and FABRIC have no TPS
// command of their own — they answer the vanilla `tick query`, added in 1.20.3
// (ADR-0057) — so below that floor their tick tiles stay honestly empty and the
// panel says why. A proxy (VELOCITY) has no world tick at all; it is handled by
// isProxyType above, ahead of this check.
//
// Answers a DIFFERENT question than paperBelowTickQueryFloor below: this one is
// "does ANY tick command exist for this core" (always true for Paper/Purpur, at
// any version — they have had /tps+/mspt since long before 1.20.3), not "which
// specific command, and does it carry a percentile." Do not reach for this one
// to gate a Paper/Purpur-specific version claim — it cannot make that
// distinction by construction.
export function tickCapableCore(serverType?: string, version?: string): boolean {
  const core = (serverType ?? "").toUpperCase();
  if (core === "PAPER" || core === "PURPUR" || core === "FORGE" || core === "NEOFORGE") return true;
  if (core !== "VANILLA" && core !== "FABRIC") return false;
  return versionAtOrAbove(version, TICK_QUERY_FLOOR);
}

// paperBelowTickQueryFloor reports whether a Paper/Purpur server's OWN
// version is below the 1.20.3 tick-query floor (collector.go's flavorFor:
// 1.20.3+ routes Paper/Purpur through the same `tick query` Vanilla/Fabric
// use, giving TPS_SOURCE_MEASURED and a percentile tail; below that floor
// they fall back to their own /tps+/mspt, TPS_SOURCE_CORE, no tail).
//
// A TPS_SOURCE_CORE Paper/Purpur sample is USUALLY this case, but review
// round 3 found it is not the ONLY one: collector.go's tickStats falls back
// to the legacy "paper" flavor on ANY execTickStats("tick") error, including
// one where `/tick query` itself parses as "frozen" or "sprinting" (an
// owner who ran `/tick freeze`, say) — a state parseTickQuery rejects
// regardless of the server's actual version. An above-floor Paper/Purpur
// mid-freeze would therefore ALSO read TPS_SOURCE_CORE, and telling that
// owner "upgrade to 1.20.3" would be false — they already are. Callers must
// check this function (which reads the server's OWN version), not just
// "tpsSource === CORE + core is Paper/Purpur", before making the version
// claim; msptTailHint (Dashboard.tsx) is exactly this call site.
export function paperBelowTickQueryFloor(serverType?: string, version?: string): boolean {
  const core = (serverType ?? "").toUpperCase();
  if (core !== "PAPER" && core !== "PURPUR") return false;
  return !versionAtOrAbove(version, TICK_QUERY_FLOOR);
}

// neverReportsP95Tail reports whether a core, at this version, will NEVER
// print a tick-time percentile tail — the absence is a permanent trait of
// the core, not "no tail yet" (honest-tick-metrics Task 10, the 24h chart's
// per-server MSPT panel: it must not draw a labelled p95 axis over data that
// can never exist, the same defect emptyHint/msptTailHint below already
// avoid for the live tiles).
//
// FORGE/NEOFORGE/PUMPKIN never route through the tick query at ANY version
// (collector.go's flavorFor) — their own /tps-equivalent has no percentile
// line at all. PAPER/PURPUR only gain one from Minecraft 1.20.3
// (paperBelowTickQueryFloor).
//
// VANILLA/FABRIC are deliberately NOT included here, even though they also
// have no tail below the floor: below it they have NO tick data captured at
// all (tickCapableCore is false), so no TickMinute row exists to ask this
// question about in the first place. At or above the floor they route
// through the SAME tick query as everyone else's measured path, where a
// missing percentile on any given poll is a TRANSIENT parse gap
// (TestParseTickQueryMissingP95StaysZero), not a permanent trait — folding
// them into this function would misreport a temporary absence as forever.
export function neverReportsP95Tail(serverType?: string, version?: string): boolean {
  const core = (serverType ?? "").toUpperCase();
  if (core === "FORGE" || core === "NEOFORGE" || core === "PUMPKIN") return true;
  return paperBelowTickQueryFloor(serverType, version);
}

// The two sentences that name a PERMANENT p95-tail absence. Both were
// byte-identical literals in two components until the final review: the live
// MSPT tile (Dashboard.tsx's msptTailHint) and the tick-history panel's
// dropped p95 panel (TickHistoryPanel.tsx's p95AbsenceReason) tell the same
// owner the same thing about the same core, and two copies of a sentence are two sentences to
// keep true. They live here, next to paperBelowTickQueryFloor, because that
// predicate is what chooses between them — the version claim may only be made
// after reading the server's OWN version (see its doc above).
//
// What is NOT shared is each surface's "not yet" fallback: the tile speaks
// about the latest poll ("No p95 tail reported yet."), the chart about a
// window ("...in this window yet."). Those are different claims and stay where
// they are made.
export const P95_TAIL_ABSENT_BELOW_FLOOR =
  "This core doesn't report a p95 tail below Minecraft 1.20.3. Upgrading gets the same tick query Vanilla/Fabric use.";
export const P95_TAIL_ABSENT_CORE = "This core doesn't report a p95 tail.";

// contentCensusSupportedCore mirrors internal/serverstats.PaperFamily
// exactly (collector.go's legacyFlavor: only PAPER/PURPUR return non-"") —
// the two cores whose `paper mobcaps`/`paper entity list` commands exist at
// all, at ANY version (internal/diagnose/content.go's Measure gates on this
// same check before ever touching RCON). Unlike tickCapableCore above, there
// is no version floor here — Paper has carried these subcommands since long
// before this project existed, so a version argument would add nothing.
//
// This lets the lag-diagnostics card (Task 12) state a PERMANENT fact about
// content census before any diagnosis has even been run — the same role
// neverReportsP95Tail plays for the tick chart's p95 panel above.
export function contentCensusSupportedCore(serverType?: string): boolean {
  const core = (serverType ?? "").toUpperCase();
  return core === "PAPER" || core === "PURPUR";
}

// The sentence naming a PERMANENT content-census absence — lives next to
// P95_TAIL_ABSENT_CORE for the identical reason that constant does: one
// truth about a core ("this core has no content census") must not be able to
// drift into two different wordings on two surfaces. A per-diagnostic
// contentAbsent string from the wire (e.g. "core VANILLA has no Paper
// census commands") is a DIFFERENT thing — it names why THAT ONE probe
// failed and is rendered verbatim, never paraphrased. This constant is for
// the surface that has to say the same permanent thing BEFORE any probe has
// run at all.
export const CONTENT_CENSUS_ABSENT_CORE = "This core has no content census. Mob/entity counts are Paper and Purpur only.";

// The Minecraft version at which we MEASURED Paper and Purpur shipping the
// spark profiler inside the server jar. It is where the EVIDENCE is, not where
// the behaviour began — we never looked below it, and "your server bundles
// spark" is a claim like any other (ADR-0062 §6):
//   - Paper: boot line "[spark] This server bundles the spark profiler"
//     (sprucesmp, PAPER 1.21.11, last successful run 2026-08-04 01:18:56).
//   - Purpur: jar listing of Purpur 1.21.11 build 2568
//     (https://api.purpurmc.org/v2/purpur/1.21.11/2568/download) contains
//     META-INF/libraries/me/lucko/spark-paper/1.10.152/spark-paper-1.10.152.jar
//     (measured 2026-08-04).
const SPARK_BUNDLED_EVIDENCE_FLOOR: readonly [number, number, number] = [1, 21, 11];

// sparkBundledInJar reports whether we have evidence that THIS core at THIS
// version ships spark in the server jar — i.e. whether the panel may tell the
// owner to just run /spark instead of installing anything.
//
// Note the deliberate difference from every other caller of versionAtOrAbove in
// this file: they make their claim when a version is BELOW a floor, so an
// unreadable version (LATEST, SNAPSHOT, 23w31a, absent) counting as at-or-above
// keeps them silent. Here the claim is made when the version is at-or-ABOVE, so
// the same convention would turn "we couldn't read the version" into "your
// server bundles spark" — a fabricated claim. An unreadable version therefore
// answers false here, and the panel falls back to copy that holds at every
// version.
export function sparkBundledInJar(serverType?: string, version?: string): boolean {
  const core = (serverType ?? "").toUpperCase();
  if (core !== "PAPER" && core !== "PURPUR") return false;
  if (!/^\d+\.\d+(\.\d+)?/.test(version ?? "")) return false;
  return versionAtOrAbove(version, SPARK_BUNDLED_EVIDENCE_FLOOR);
}

// A note for whoever reaches for a second threshold constant next to
// TICK_QUERY_FLOOR above: the panel's "not keeping up" badge (lib/tps.ts's
// notKeepingUp, honest-tick-metrics Task 9) compares headlineTps against a
// flat 18 TPS, mirroring the Go-side Discord alerter's own thresholdDown
// (internal/serverstats/alerter.go) exactly. That number is NOT a version- or
// core-gated floor the way TICK_QUERY_FLOOR is — it applies uniformly to
// every core tickCapableCore returns true for, MEASURED or CORE alike,
// with no per-core carve-out. Do not fold it into this file's version-floor
// logic or make it a function of serverType/version; if it ever needs to
// change, change it in both places at once (the alerter and the badge), not
// here.
