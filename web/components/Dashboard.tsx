import type { ServerMetrics } from "@/lib/api";
import { tpsColor, tpsSeriesValues, notKeepingUp, PAUSED_EMPTY_WORLD_REASON } from "@/lib/tps";
import { cpuColor, fmtGB } from "@/lib/resource";
import {
  isProxyType, tickCapableCore, paperBelowTickQueryFloor,
  P95_TAIL_ABSENT_BELOW_FLOOR, P95_TAIL_ABSENT_CORE,
} from "@/lib/minecraft";
import { Sparkline } from "./Sparkline";
import { InfoPopover } from "@/components/ui/InfoPopover";

// WHETHER a core exposes tick stats at all is version-dependent and lives in
// tickCapableCore (web/lib/minecraft.ts): Forge/NeoForge answer `<loader> tps`
// at any version, Paper/Purpur have had /tps+/mspt since long before 1.20.3,
// and Vanilla/Fabric answer only the vanilla `tick query`, added in 1.20.3
// (ADR-0057). Below that floor it's a core limitation, not a fault, and the
// empty state must say so (honesty: never imply a broken agent).
//
// WHICH command we actually send is a separate question, and since Task 3 the
// answer changed: Paper and Purpur from 1.20.3 are routed to `tick query` like
// Vanilla/Fabric, so their TPS is measured off the world tick counter and their
// /tps goes unasked (ADR-0060 §1). This paragraph used to state the old routing
// as current, which is why the note below could cite "what this file already
// says" and be pointing at a stale half. The authority on the post-Task-3
// routing is the tpsSource paragraph further down this file (see the
// TPS_SOURCE_CORE discussion above emptyHint), not this one and not
// tickCapableCore, which answers only "does ANY tick command exist".
//
// A VELOCITY proxy has no world tick at all — it routes
// players between backends — so TPS/MSPT don't exist for it by design, and it
// shows only its own RAM/CPU (server-networks). A proxy's RAM is the CONTAINER
// reading, not heap: it gets no JMX exporter (provision.Spec skips profiled
// types), and it doesn't need one — proxyEnv (internal/provision/env.go) never
// sets USE_AIKAR_FLAGS, so there is no AlwaysPreTouch pinning its RSS to a
// constant and the container number genuinely tracks usage there. The whole
// reason game servers moved off that number (ADR-0054) does not apply to a proxy.
// Shown next to a measured TPS. Not "cores with no counter of their own": the
// MEASURED set is every core routed to the `tick` flavor, which since Task 3
// includes Paper and Purpur from 1.20.3. The agreeing text is the tpsSource
// paragraph BELOW in this file (the one explaining why tpsSource alone does not
// identify "reports a percentile tail"); an earlier version of this note sent
// the reader to tickCapableCore's doc instead, which lives in another file and
// answers a different question. The note used to attribute the number to the
// retired min(target, 1000/mspt) estimate (ADR-0057 §1, superseded by
// ADR-0060) — the
// number now comes straight off the world tick counter across the poll window,
// independent of mspt, so the old wording became false the moment that formula
// was dropped. MSPT carries no such qualifier, because wherever it appears at
// all it is a direct measurement with one meaning — but "on every core" would
// be false the same way the ServersTable wording was: a Velocity proxy has no
// world tick, and Vanilla/Fabric below 1.20.3 report no tick stats whatsoever.
// The note names only what was computed.
// (Phrasing note: claims-sentinel.test.ts forbids the retired wording in every
// file it walks, comments included. Describe the old formula, don't quote it.)
const TPS_MEASURED_NOTE = "measured from the world tick counter";

// noHeadlineHint explains headlineWindowSeconds === 0 — the honest "no 60s
// headline yet" sentinel (see api.ts's ServerMetrics doc). Two real causes
// collapse into the same sentinel and the panel cannot tell them apart on
// its own: a genuine startup gap (fewer than two in-window readings yet) or
// — just as common, and NOT a fault — a healthy world that is currently
// empty, where pause-when-empty means the world tick counter legitimately
// never advances (internal/serverstats/rate.go's honestZeroDelta).
//
// The split is NOT "players > 0" alone — review found that version wrong: a
// core that reports its own rate (TPS_SOURCE_CORE — Forge/NeoForge/Pumpkin/
// Paper-Purpur below 1.20.3) keeps reporting fine at zero players; for it,
// headlineWindowSeconds == 0 is ALWAYS the startup gap (its own headline just
// needs a second core-reported reading — see serverstats.HeadlineTPS's coreN
// requirement — nothing to do with players), and "No players online" would
// be a story about a mechanism ("pause-when-empty") that core doesn't have.
//
// targetTps is the reliable discriminator instead of tpsSource: only the
// "tick" flavor (Vanilla/Fabric, and Paper/Purpur from 1.20.3 — same command,
// collector.go's flavorFor) ever sets it, and — unlike tpsSource — it stays
// real straight through a pause: `tick query` itself keeps answering
// ("The game is running normally") while paused, since pause-when-empty
// halts the WORLD TIME counter (`time query gametime`) that rateTracker
// measures, not the tick loop's own diagnostic command (parse.go's
// parseTickQuery only errors on "frozen"/"sprinting", neither of which
// pause-when-empty prints). So targetTps > 0 reliably means "this core's
// headline depends on the tick counter, and player presence is the real
// story here" — true whether the CURRENT single poll's tpsSource happens to
// read MEASURED or (mid-pause) UNSPECIFIED.
// The empty-world half of this is the SAME sentence the public /s/<slug> page
// shows for the same state, so it lives in lib/tps.ts (PAUSED_EMPTY_WORLD_REASON)
// rather than as a byte-identical literal in two files. Only the other half is
// panel-specific: "headline" is a word for the 60-second tile, not for the
// public page's latest-poll number.
function noHeadlineHint(players: number, targetTps: number): string {
  return targetTps > 0 && players === 0
    ? PAUSED_EMPTY_WORLD_REASON
    : "Gathering enough samples for a headline rate.";
}

// msptTailHint explains msptP95 === 0 (see api.ts's zero-means-absent
// convention) WITHOUT claiming more about the client's own core than the
// wire actually told us — the same defect emptyHint below was fixed for
// (telling a core's owner a version-floor story that had nothing to do with
// their server).
//
// tpsSource alone does NOT identify "reports a percentile tail": per
// collector.go's flavorFor, Paper/Purpur from Minecraft 1.20.3 route through
// the SAME `tick query` as Vanilla/Fabric and get TPS_SOURCE_MEASURED too
// (measured on prod 2026-07-31, flavorFor's own doc) — they DO get a tail.
// TPS_SOURCE_CORE means the opposite of what the tile's TPS_MEASURED_NOTE
// wording might suggest: it is USUALLY Paper/Purpur BELOW 1.20.3, or
// Forge/NeoForge/Pumpkin at any version — the only cores whose own /tps (or
// equivalent) command never carries a percentile.
//
// "Usually" is load-bearing (review round 3 caught the false version of this
// comment): tpsSource == CORE for Paper/Purpur is NOT proof of being below
// the floor. collector.go's tickStats falls back to the legacy "paper"
// flavor on ANY execTickStats("tick") error, including `/tick query` parsing
// as "frozen" or "sprinting" (parseTickQuery rejects both, regardless of
// version) — an ABOVE-floor Paper/Purpur owner who ran `/tick freeze` reads
// TPS_SOURCE_CORE too. Telling them "upgrade to 1.20.3" would be false; they
// already are. paperBelowTickQueryFloor (lib/minecraft.ts) checks the
// server's OWN version before making that claim; serverType alone is not
// enough.
//
// TPS_SOURCE_UNSPECIFIED/absent: we don't know anything about this core's
// tail capability at all, so we say nothing more than the plain absence.
function msptTailHint(tpsSource: string | undefined, serverType: string | undefined, serverVersion: string | undefined): string {
  if (tpsSource === "TPS_SOURCE_MEASURED") {
    // A MEASURED sample comes from the `tick` flavor, which is the one source
    // that DOES carry percentiles — so a zero here is about this reading, not
    // about the core. Two ways to get one, both of which our parser stores as
    // 0 and neither of which is a limit: a response that parses fine but
    // carries no percentile line (parse.go's conditional extraction,
    // TestParseTickQueryMissingP95StaysZero), and a tail small enough to round
    // away at the one decimal the core prints (a live capture shows exactly
    // that shape, `P50: 0.0ms`, in parse_test.go's rawTickFrozen). How OFTEN
    // either happens is not something this code has evidence for, so the
    // string below says what the state is, not how common it is.
    return "This poll doesn't report a p95 tail. The next one may.";
  }
  if (tpsSource === "TPS_SOURCE_CORE") {
    if (paperBelowTickQueryFloor(serverType, serverVersion)) {
      return P95_TAIL_ABSENT_BELOW_FLOOR;
    }
    // Forge/NeoForge/Pumpkin (never routes through the tick query, any
    // version), OR an above-floor Paper/Purpur mid `/tick freeze` (see the
    // doc above) — neither gets a version claim, just the plain absence.
    return P95_TAIL_ABSENT_CORE;
  }
  return "No p95 tail reported yet.";
}

// The core's own word, quoted rather than paraphrased (honesty-invariant: a
// claim about what the SERVER said is sourced to the server, not to us) — see
// internal/serverstats/parse.go's tickQuery doc for the lang-file original
// ("The game is running, but can't keep up with the target tick rate").
const CORE_LAG_QUOTE = "The server reports: \"can't keep up with the target tick rate\"";

// Proxies have no in-process player list to read (no RCON), so we don't claim a
// proxy player count here — RAM/CPU is what we honestly measure for one.
const PROXY_TICK_NOTE = "This is a proxy. It routes players to backend servers and has no world tick, so TPS/MSPT don't apply. Its backends show their own tick metrics.";

// Shown to a GAME server (never a proxy) whose RAM tile can't be drawn.
//
// On a game server container RSS is pinned by -Xms==-Xmx + AlwaysPreTouch
// (constant from first second to last — it measures nothing), so the tile shows
// JVM heap instead, which needs both a heap reading and the container reading
// that supplies its denominator. Don't promise a restart will produce it: panel
// code reaches the fleet at promote, but the exporter jar + config are staged
// per node manually afterwards, so a restart on a not-yet-enabled node still
// yields no heap. State only what we know: it isn't available yet.
//
// Never rendered for a VELOCITY proxy. A proxy gets no exporter EVER (not
// "not yet"), so "yet" would be a permanent lie — and it has nothing missing to
// explain anyway, since its container RSS tile is a real measurement.
const RAM_UNAVAILABLE_HINT = "Live RAM usage isn't available for this server yet.";

function emptyHint(state: string, serverType?: string, serverVersion?: string): string {
  if (isProxyType(serverType)) {
    return PROXY_TICK_NOTE;
  }
  // Only the two cores whose tick support has a VERSION FLOOR get the
  // core-limitation text, and only below that floor. Every other core we run
  // reports tick stats at any version, so claiming otherwise would be the same
  // kind of false statement in the other direction — and this branch used to do
  // exactly that for a core it didn't know about, telling its owner a story about
  // Vanilla and Fabric that had nothing to do with their server.
  const core = (serverType ?? "").toUpperCase();
  if ((core === "VANILLA" || core === "FABRIC") && !tickCapableCore(core, serverVersion)) {
    return "Tick metrics (TPS/MSPT) aren't available on this core at this version. Vanilla and Fabric read them through the vanilla tick command, which Minecraft added in 1.20.3. Paper, Purpur, Forge and NeoForge expose them on every version.";
  }
  if (state === "starting") {
    return "Server is starting. Live metrics appear shortly after boot.";
  }
  return "No live metrics yet. They appear when the server is running and the metrics agent is connected.";
}

// The tile strip's own window, stated from the samples we actually hold
// (first to last ts) rather than from an assumed poll cadence — a series with
// a hole in it would make any cadence-derived duration a made-up number.
function stripSpanLabel(series: { ts: string }[]): string | null {
  if (series.length < 2) return null;
  const first = Date.parse(series[0].ts);
  const last = Date.parse(series[series.length - 1].ts);
  if (!Number.isFinite(first) || !Number.isFinite(last) || last <= first) return null;
  const mins = (last - first) / 60_000;
  return mins < 1 ? "live · last minute" : `live · last ${mins.toFixed(1)} min`;
}

/** Disk usage for the strip's last cell (ADR-0072). Computed in page.tsx from
 *  the same s.diskUsageMb / s.diskQuotaEffectiveMb and the same s.diskUsageKnown
 *  gate the removed info tile used, then passed in rather than recomputed here:
 *  a second copy of that rounding is exactly how two places start printing two
 *  different numbers for one disk. usedGb null = the quota is known but the
 *  usage isn't; the whole prop absent = no quota reading at all, and the cell
 *  renders nothing rather than guessing at one. */
export type DiskTile = { usedGb: number | null; totalGb: number | null; pct: number };

// No hostname/status head (ADR-0072): both were already on screen a few dozen
// pixels above, in the page header — the same StatusChip rendered twice and the
// hostname four times between the h1, the connect bar, its copy chip and this
// card's own title. This component renders metrics and nothing else.
export function Dashboard({ state, metrics, serverType, serverVersion, disk }: {
  state: string; metrics?: ServerMetrics;
  serverType?: string; serverVersion?: string; disk?: DiskTile;
}) {
  const tickLive = !!metrics?.live;
  // Only points carrying an actual reading may be plotted — see
  // tpsSeriesValues (lib/tps.ts) for why an unmeasured 0 is not a dip.
  const tpsSeries = tpsSeriesValues(metrics?.series ?? []);
  const resLive = (metrics?.memLimitMb ?? 0) > 0;
  const heapLive = (metrics?.heapMaxMb ?? 0) > 0;
  const cpuKnown = (metrics?.cpuPercent ?? -1) >= 0;
  const isProxy = isProxyType(serverType);
  // Two different RAM tiles, because the two classes measure different things:
  //   proxy      → container RSS (real: no AlwaysPreTouch there, see above)
  //   game server → JVM heap (ADR-0054), against the purchased tier
  // The heap tile needs resLive too, NOT just heapLive: the denominator is
  // metrics.memLimitMb, a signal set only after the docker-stats call succeeds
  // (serverstats collector.go). A stats hiccup with a healthy exporter gives
  // heapMaxMb > 0 and memLimitMb == 0 — a shape the collector explicitly keeps
  // alive (TestScrapeKeepsHeapOnlySampleWhenRCONAndResourceFail) — and the tile
  // would render a hard "4.1 / 0 GB": a fabricated number, not a measurement.
  const showProxyRam = isProxy && resLive;
  const showHeapRam = !isProxy && heapLive && resLive;
  // resLive stays in the gate (not just tickLive || heapLive): CPU% is a
  // genuine docker-stats measurement independent of the heap rollout, and a
  // server that predates it (heapMaxMb == 0) must not lose its live CPU tile.
  const showAnything = tickLive || resLive || heapLive;
  return (
    <div className="dash">
      <div className="dash-body">
        {showAnything ? (
          <>
            <div className="metric-strip">
              {tickLive && (
                <>
                  <div className="stat">
                    <div className="k">TPS</div>
                    {/* headlineWindowSeconds is the ONE gate for the number now
                        — NOT hasTPSReading(tpsSource) (an earlier version of this
                        checked that first). tpsSource describes only the LATEST
                        single poll; headlineWindowSeconds/headlineTps are set
                        together by a WINDOWED computation (serverstats.HeadlineTPS)
                        that can still be valid for up to a minute after tpsSource
                        on the latest poll has already reverted to
                        TPS_SOURCE_UNSPECIFIED (a world that just emptied keeps a
                        real trailing-60s headline; rateTracker's single-step delta
                        goes honest-zero immediately, HeadlineTPS's window does not)
                        — gating on tpsSource hid that still-valid number for the
                        whole minute. */}
                    {metrics!.headlineWindowSeconds ? (
                      <>
                        {/* The headline (Task 9) is the tile's number now — the
                            trailing-window rate, not the single latest poll's own
                            ratio. `metrics!.tps` stays wired unchanged for the
                            sparkline and the Go-side alerter; it is simply not
                            what this tile shows anymore. */}
                        <div className="v" style={{ color: tpsColor(metrics!.headlineTps ?? 0) }}>
                          {metrics!.headlineTps!.toFixed(1)}
                          {!!metrics!.targetTps && <span className="u"> of {metrics!.targetTps}</span>}
                        </div>
                        {/* "across Ns of ticking", NOT "last Ns" — the caption three
                            review rounds kept getting wrong. headlineWindowSeconds is
                            a SUM of the steps the world provably ticked through inside
                            the server's trailing window (serverstats.activeTicking), so
                            it is a QUANTITY of ticking, not a stretch of wall clock
                            ending now: a window holding a 20s pause between two active
                            stretches reports the ticking only, and a world that emptied
                            30s ago reports the ticking that ended back then. "last Ns"
                            asserted both continuity and recency, and the number carries
                            neither. It does still say how much real measurement is
                            behind the value — a headline across 10s of ticking is a
                            weaker claim than one across 60s, and the owner can see
                            which they are looking at. "across", not "over": in front
                            of a quantity, English "over 45s" reads as "MORE THAN 45s",
                            which overstates the one thing this caption exists to state
                            exactly.
                            A CORE headline (Paper/Purpur below 1.20.3, Forge/NeoForge/
                            Pumpkin) gets no caption at all: it is the mean of what the
                            core itself reported over the core's OWN averaging window
                            (e.g. Paper's rolling minute), so any duration we print
                            beside it would be our poll cadence wearing the core's
                            clothes. See rate.go's HeadlineTPS doc.
                            The check is `!== CORE`, not `=== MEASURED`: a world that
                            just emptied can have a genuinely valid, tick-counter-based
                            headline while its LATEST single poll has already reverted
                            tpsSource to TPS_SOURCE_UNSPECIFIED (same rate.go/
                            collector.go mismatch as the tile's own number-gate above)
                            — that state must still get the caption, only a true CORE
                            headline must not. */}
                        {metrics!.tpsSource !== "TPS_SOURCE_CORE" && (
                          <div className="u">
                            {/* headlineTps === 0 over a REAL window is the one state
                                where "N seconds of ticking" is itself the lie, and it
                                is producible only by counterRate's honestZeroDelta
                                branch (rate.go): the counter did not advance ONCE
                                across the window and a sample confirmed players
                                online. That branch returns the FULL window span —
                                contiguous, ending at the newest reading — precisely
                                because there are no active steps to sum, so "the last
                                Ns" is the accurate phrasing here, and only here.
                                Every other counter-path result has at least one
                                advancing step behind it, so a nonzero window can
                                never come back as exactly 0.0; that makes the pair an
                                exact discriminator, not a heuristic. The coupling is
                                deliberate and documented on both sides: if rate.go
                                ever returns a summed active span on that branch, this
                                caption goes false. */}
                            {metrics!.headlineTps === 0
                              ? `no ticks in the last ${metrics!.headlineWindowSeconds}s`
                              : `across ${metrics!.headlineWindowSeconds}s of ticking`}
                            {/* TPS_MEASURED_NOTE qualifies a number already on
                                screen (the headline above), so per the
                                honesty-invariant "present number" rule it moves
                                behind a "?" instead of sitting on screen as its
                                own line — the tile keeps exactly one secondary
                                line (this one) rather than two. */}
                            <InfoPopover label="How this TPS is measured" text={TPS_MEASURED_NOTE} />
                          </div>
                        )}
                      </>
                    ) : (
                      <>
                        <div className="v" style={{ color: "var(--text-mute)" }}>—</div>
                        <div className="u">{noHeadlineHint(metrics!.players, metrics!.targetTps ?? 0)}</div>
                      </>
                    )}
                    {/* Gated separately from MSPT on purpose: MSPT is real on
                        every tick-live point, but an unmeasured TPS point carries
                        0 as a zero value, and plotting it draws a crash that
                        never happened. tpsSeriesValues (lib/tps.ts) drops those,
                        so every point this line plots was actually measured. */}
                    {tpsSeries.length >= 2 && (
                      <div className="spark">
                        <Sparkline values={tpsSeries} max={metrics!.targetTps || 20} width={120} height={18} label="TPS history" />
                      </div>
                    )}
                  </div>
                  <div className="stat">
                    <div className="k">MSPT</div>
                    <div className="v">{metrics!.mspt.toFixed(1)}<span className="u">ms</span></div>
                    {/* One shape in both states (ADR-0072). msptP95 == 0 means
                        "this poll carried no percentile" and legitimately
                        alternates with a real reading between polls — measured on
                        prod 2026-08-28, where two polls 4s apart under LivePoller
                        rendered `p95 0.1ms` and then `no p95 tail`. The old pair
                        swapped a value for a sentence, so the line re-flowed on a
                        healthy server and read as data jitter. The label is now
                        constant and only the value moves; msptTailHint's longer
                        WHY (core/version-specific) stays entirely behind the "?",
                        where it already was. The claim is unchanged: an absent
                        tail still shows as absent, never as a stale or invented
                        number. */}
                    <div className="u">
                      p95 {(metrics!.msptP95 ?? 0) > 0 ? `${metrics!.msptP95!.toFixed(1)}ms` : "—"}
                      {(metrics!.msptP95 ?? 0) > 0 ? null : (
                        <InfoPopover label="Why there is no p95 tail" text={msptTailHint(metrics!.tpsSource, serverType, serverVersion)} />
                      )}
                    </div>
                    {metrics!.series.length >= 2 && (
                      <div className="spark">
                        {/* max is never a hardcoded 50: that was the deleted
                            strip's cap, and its "MSPT · cap 50ms" caption
                            explained it — the caption is gone (one-secondary-
                            line budget), so a server genuinely running at
                            200ms would clip flat at the old ceiling with
                            nothing on screen saying it was clipped. Stretch
                            to the real max instead — 50 stays the FLOOR so a
                            healthy server's tiny variation still has a
                            visible line — and nothing is silently clipped. */}
                        <Sparkline values={metrics!.series.map((s) => s.mspt)} max={Math.max(50, ...metrics!.series.map((s) => s.mspt))} width={120} height={18}
                          stroke="var(--text-dim)" label="MSPT history" />
                      </div>
                    )}
                  </div>
                  <div className="stat">
                    <div className="k">Players</div>
                    <div className="v">{metrics!.players}</div>
                    {metrics!.series.length >= 2 && (
                      <div className="spark">
                        <Sparkline values={metrics!.series.map((s) => s.players)} max={Math.max(1, ...metrics!.series.map((s) => s.players))}
                          width={120} height={18} stroke="var(--text-dim)" label="Players history" />
                      </div>
                    )}
                  </div>
                </>
              )}
              {resLive && cpuKnown && (
                <div className="stat">
                  <div className="k">CPU</div>
                  <div className="v" style={{ color: cpuColor(metrics!.cpuPercent) }}>{Math.round(metrics!.cpuPercent)}<span className="u">%</span></div>
                  {/* Same filter the strip used: a negative reading means unknown. */}
                  {(() => {
                    const cpu = metrics!.series.filter((s) => s.cpuPercent >= 0).map((s) => s.cpuPercent);
                    return cpu.length >= 2 ? (
                      <div className="spark">
                        <Sparkline values={cpu} max={100} width={120} height={18} stroke="var(--grass)" label="CPU history" />
                      </div>
                    ) : null;
                  })()}
                </div>
              )}
              {showProxyRam && (
                <div className="stat">
                  <div className="k">RAM</div>
                  <div className="v">{fmtGB(metrics!.memUsedMb)}<span className="u"> / {fmtGB(metrics!.memLimitMb)} GB</span></div>
                  {/* Proxy RAM tile — container reading against the tier. */}
                  {(() => {
                    const ram = metrics!.series.filter((s) => s.memLimitMb > 0).map((s) => s.memUsedMb);
                    return ram.length >= 2 ? (
                      <div className="spark">
                        <Sparkline values={ram} max={metrics!.memLimitMb} width={120} height={18} stroke="var(--text-dim)" label="RAM history" />
                      </div>
                    ) : null;
                  })()}
                </div>
              )}
              {showHeapRam && (
                <div className="stat">
                  <div className="k">RAM</div>
                  <div className="v">{fmtGB(metrics!.heapUsedMb)}<span className="u"> / {fmtGB(metrics!.memLimitMb)} GB</span></div>
                  {/* Same formatter as the pair above it — "1.8 / 4 GB" next to a
                      hand-rolled "3.0 GB" was two conventions on one line. */}
                  <div className="u">heap cap {fmtGB(metrics!.heapMaxMb)} GB</div>
                  {/* Game-server RAM tile — heap against the heap cap. Gated on
                      showHeapRam (the CURRENT sample), not just ram.length: the
                      collector deliberately keeps the rest of a sample alive when
                      a heap read fails, so history can carry heapMaxMb > 0 while
                      metrics!.heapMaxMb is 0 right now — using that as
                      Sparkline's max divides by zero into NaN coordinates. */}
                  {(() => {
                    const ram = metrics!.series.filter((s) => s.heapMaxMb > 0).map((s) => s.heapUsedMb);
                    return ram.length >= 2 ? (
                      <div className="spark">
                        <Sparkline values={ram} max={metrics!.heapMaxMb} width={120} height={18} stroke="var(--text-dim)" label="RAM history" />
                      </div>
                    ) : null;
                  })()}
                </div>
              )}
              {/* Disk — the one figure from the removed info-tile row that was
                  actually live and actionable (a full quota stops the server
                  writing). Same reading and same "unknown says nothing" gate as
                  the tile had; no bar below the warn threshold, because at 1%
                  the bar is an empty rail costing a line of height. 85 is the
                  threshold the tile's own `warn` class already used. */}
              {disk && disk.totalGb != null && (
                <div className="stat">
                  <div className="k">Disk</div>
                  <div className="v">{disk.usedGb != null ? disk.usedGb : "—"}<span className="u"> / {disk.totalGb} GB</span></div>
                  {disk.usedGb != null && <div className="sub">{disk.pct}%</div>}
                  {disk.usedGb != null && disk.pct > 85 && (
                    <div className="tile-bar warn"><i style={{ width: `${Math.max(3, disk.pct)}%` }} /></div>
                  )}
                </div>
              )}
            </div>
            {(() => {
              const label = stripSpanLabel(metrics!.series);
              return label ? <div className="mono" style={{ fontSize: 11, color: "var(--text-mute)", marginTop: 2 }}>{label}</div> : null;
            })()}
            {tickLive && notKeepingUp(metrics!) && (
              <div className="mono" style={{ marginTop: 10, fontSize: 12, color: "var(--bad)" }}>
                {/* headlineWindowSeconds gates the numbers here the same way it
                    gates the tile's own number above: if notKeepingUp fired purely
                    on the core's own "lagging" word with no headline yet computed,
                    headlineTps is the honest-zero sentinel, not a measurement —
                    printing "0.0 of 20 TPS measured" would be exactly the
                    fabrication this feature exists to avoid. */}
                <div>
                  {metrics!.headlineWindowSeconds
                    ? `Not keeping up: ${metrics!.headlineTps!.toFixed(1)}${metrics!.targetTps ? ` of ${metrics!.targetTps}` : ""} TPS ${
                        // Same distinction the tile's own number makes (TPS_MEASURED_NOTE
                        // appears only for TPS_SOURCE_MEASURED): a CORE headline is OUR
                        // mean of what the core itself said, not something we measured.
                        // "TPS measured" for it would misattribute the core's own number
                        // to us — the one place this file used to say the same word for
                        // both.
                        metrics!.tpsSource === "TPS_SOURCE_CORE" ? "reported" : "measured"
                      }`
                    : "Not keeping up"}
                </div>
                {/* Our own measurement above is OUR claim; this is the core's own
                    word about itself, quoted rather than paraphrased — the two are
                    different claims from different sources and must not be blended
                    into one voice. */}
                {metrics!.tickStatus === "lagging" && <div>{CORE_LAG_QUOTE}</div>}
              </div>
            )}
            {!isProxy && !showHeapRam && (
              <p className="mono" style={{ marginTop: 10, fontSize: 11, color: "var(--text-mute)" }}>{RAM_UNAVAILABLE_HINT}</p>
            )}
            {isProxy && (
              <p className="mono" style={{ marginTop: 10, fontSize: 11, color: "var(--text-mute)" }}>{PROXY_TICK_NOTE}</p>
            )}
          </>
        ) : (
          <div className="graph-wrap" style={{ display: "grid", placeItems: "center", minHeight: 140 }}>
            <p className="mono" style={{ color: "var(--text-mute)", fontSize: 13, textAlign: "center" }}>
              {emptyHint(state, serverType, serverVersion)}
            </p>
            {/* No RAM hint here. This branch is "no live signal at all", where
                heapLive is false BY CONSTRUCTION — the guard that used to sit
                here could never be false, so every hibernated/starting/Fabric
                server printed "Live RAM usage isn't available…" directly under
                emptyHint's "No live metrics yet…", saying the same thing twice.
                emptyHint already covers this state; the RAM-specific hint
                belongs only where some metrics ARE live but the RAM tile can't
                be drawn (above). */}
          </div>
        )}
      </div>
    </div>
  );
}
