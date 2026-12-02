"use client";
import { useCallback, useEffect, useRef, useState } from "react";
import { formatDate } from "@/lib/formatDate";
import { fmtGB } from "@/lib/resource";
import { contentCensusSupportedCore, CONTENT_CENSUS_ABSENT_CORE } from "@/lib/minecraft";
import { DIAGNOSTIC_SELECT_EVENT } from "./TickChart";
import { ASSISTANT_OPEN_EVENT } from "./AssistantPanel";
import { useAssistantAvailable } from "@/lib/assistant";
import type { Diagnostic } from "@/lib/api";

// Lag-diagnostics card: the surface Task 9-11 built the whole slice for.
// Collapsed by default, own localStorage key — same convention as
// TickHistoryPanel.tsx's OPEN_KEY (TickHistoryPanel.tsx:29) — and it polls
// its own list ONLY while open, for the identical reason: a day of snapshot
// rows does not change on every 4s LivePoller tick, and nobody is looking at
// a collapsed card.
const OPEN_KEY = "tt.lagDiagnostics.open";

// How often the open card re-lists — snapshots are rare (the manual/auto
// cooldown is 5 minutes, internal/api/diagnostics.go's
// manualDiagnosticCooldown) so there is no case for polling faster than a
// human could plausibly click "Diagnose now" again. Exported for tests, same
// convention as TickHistoryPanel's REFRESH_MS.
export const DIAG_REFRESH_MS = 30_000;

// apiMessage pulls the human-readable text out of a route-handler error
// body. The diagnostics route (Task 11) forwards the control-plane's raw
// error verbatim — which, for anything that went through grpc-gateway
// (every non-timeout failure), is JSON: {"code":N,"message":"..."} — same
// shape web/app/actions.ts's own apiMessage() decodes for server actions.
// The cooldown message names the exact retry time (RunServerDiagnostic in
// internal/api/diagnostics.go), so showing it verbatim instead of a generic
// "try later" is the whole point of forwarding it at all. Falls back to the
// raw text for the rare non-JSON body (a network-level 502, say).
function apiMessage(raw: string): string {
  try {
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed.message === "string" && parsed.message !== "") return parsed.message;
  } catch {
    // Not JSON — the raw text is already the best we have.
  }
  return raw || "Diagnostic run unavailable.";
}

// pct formats a measured percentage to one decimal — shared by throttling
// and GC so the two rows can't drift into different precision.
function pct(v: number): string {
  return `${v.toFixed(1)}%`;
}

// The instrument behind each platform row, named ONCE. Both the measured
// line and the absent line below read the name from here, so the row cannot
// end up crediting one device for a reading and blaming a different one for
// its absence.
const THROTTLE_INSTRUMENT = "container cgroup stats";
const GC_INSTRUMENT = "JVM GC exporter";
const HEAP_INSTRUMENT = "JVM heap gauge";

// PlatformRow renders one platform sub-measurement (throttling, GC, or heap),
// or says why it is absent.
//
// Two different absences reach this function and they carry different amounts
// of knowledge. blockAbsent != "" means the probe never ran at all and the
// wire carries the probe's own sentence for why ("could not read container
// stats: no such container") — shown verbatim, never paraphrased. Otherwise
// the block ran and this one field's own gate stayed closed (internal/
// diagnose/platform.go: a failed, incomplete or non-monotonic GC/heap read is
// left at zero with its ok-gate closed). The wire carries no per-field reason
// for that case, so all this function may say is which instrument came up
// empty — which it does know, because it is the same instrument the measured
// line names.
//
// What it must NOT say is how long the absence will last. The previous
// wording, "not measured this round", both stuttered against the "not
// measured (…)" wrapper here — the GC row read "GC — not measured (not
// measured this round)" — and promised a next round. For a container with no
// JVM metrics endpoint attached at all, this absence is permanent, and "this
// round" tells the owner to come back and check something that will never
// change.
function PlatformRow({ testId, label, instrument, value, blockAbsent }: {
  testId?: string; label: string; instrument: string; value: string | null; blockAbsent: string;
}) {
  const reason = blockAbsent !== "" ? blockAbsent : `${instrument}: no usable reading`;
  return (
    <p className="mono diag-line" data-testid={testId}>
      {label} — {value ?? `not measured (${reason})`}
    </p>
  );
}

// windowClause renders the "over Ns" phrase from THIS diagnosis' own
// measured window (Diagnostic.windowSeconds — controlplane.v1.Diagnostic.
// window_seconds, internal/diagnose/platform.go's Measure), never a
// hardcoded frontend constant: a probe-window change on the backend used to
// be able to drift silently past a constant like that (task-12b). undefined
// means no window was measured at all (mirrors platformAbsent's own
// absence — see the Diagnostic type's doc comment in web/lib/api.ts): the
// honest move is to drop the clause entirely, not guess at a number.
function windowClause(windowSeconds: number | undefined): string {
  return windowSeconds === undefined ? "" : `, over ${Math.round(windowSeconds)}s`;
}

function PlatformBlock({ d }: { d: Diagnostic }) {
  const window = windowClause(d.windowSeconds);

  const throttleValue = d.throttledPct === undefined ? null :
    `CPU throttling ${pct(d.throttledPct)} (${THROTTLE_INSTRUMENT}${window}, ${formatDate(d.createdAt)})`;
  const gcValue = d.gcWallPct === undefined ? null :
    `GC pause ${pct(d.gcWallPct)} of wall time (${GC_INSTRUMENT}${window}, ${formatDate(d.createdAt)})`;
  const heapValue = d.heapUsedBytes === undefined || d.heapMaxBytes === undefined ? null :
    `Heap ${fmtGB(d.heapUsedBytes / 1024 / 1024)} / ${fmtGB(d.heapMaxBytes / 1024 / 1024)} GB (${HEAP_INSTRUMENT}, ${formatDate(d.createdAt)})`;

  return (
    <div className="diag-block">
      <div className="diag-block-title mono">Platform (this host)</div>
      <PlatformRow testId="diagnostic-throttling" label="Throttling" instrument={THROTTLE_INSTRUMENT} value={throttleValue} blockAbsent={d.platformAbsent} />
      <PlatformRow testId="diagnostic-gc" label="GC" instrument={GC_INSTRUMENT} value={gcValue} blockAbsent={d.platformAbsent} />
      <PlatformRow testId="diagnostic-heap" label="Heap" instrument={HEAP_INSTRUMENT} value={heapValue} blockAbsent={d.platformAbsent} />
    </div>
  );
}

// The two RCON census commands, named ONCE each — same reasoning as the
// platform instruments above, and the same reason their absent lines exist:
// they are two SEPARATE round trips that fail independently, so one can
// answer while the other does not.
//
// Their absent wording deliberately does not say "this round" either. That
// wording lived here a second time, two functions from the platform one, and
// it is no more true here: execCensus refuses any response that reaches the
// single-packet truncation margin (internal/diagnose/content.go's
// truncationRiskBytes), and a world big enough to trip that trips it every
// round — telling the owner to check back is telling them something we do
// not know.
const ENTITY_CENSUS_INSTRUMENT = "RCON census: paper entity list";
const MOBCAP_CENSUS_INSTRUMENT = "RCON census: paper mobcaps";

function ContentBlock({ d }: { d: Diagnostic }) {
  if (d.contentAbsent !== "") {
    return (
      <div className="diag-block">
        <div className="diag-block-title mono">World content</div>
        <p className="mono diag-line" data-testid="diagnostic-ticking-entities">
          Ticking entities — not measured ({d.contentAbsent})
        </p>
      </div>
    );
  }

  const hasEntities = d.tickingEntities !== undefined && d.topEntities.length > 0;
  const hasMobCaps = d.mobCaps.length > 0;

  // Ranked by measured weight, not invented: mob caps sorted by how far OVER
  // their own configured cap they are (real division of two measured
  // numbers), top entity types already arrive sorted by count
  // (internal/diagnose/content.go's parseEntityList). "Count" is the ONLY
  // thing measured about topEntities — parseEntityList sorts strictly by
  // Count (content.go's sort.SliceStable), nothing in this pipeline weighs
  // by compute cost, so the copy below must never say "heaviest" or "load":
  // a numerous-but-cheap entity type would outrank a rare-but-expensive one,
  // and those two words claim the opposite (review round 1, Important 2).
  const overCap = d.mobCaps
    .filter((c) => c.cap > 0 && c.current > c.cap)
    .sort((a, b) => b.current / b.cap - a.current / a.cap);

  return (
    <div className="diag-block">
      <div className="diag-block-title mono">World content</div>
      {hasEntities ? (
        <>
          <p className="mono diag-line" data-testid="diagnostic-ticking-entities">
            Ticking entities — {d.tickingEntities} ({ENTITY_CENSUS_INSTRUMENT}, {formatDate(d.createdAt)})
          </p>
          <ul className="diag-table mono">
            {d.topEntities.slice(0, 5).map((e) => (
              <li key={e.type}>{e.count} × {e.type}</li>
            ))}
          </ul>
        </>
      ) : (
        <p className="mono diag-line" data-testid="diagnostic-ticking-entities">
          Ticking entities — not measured ({ENTITY_CENSUS_INSTRUMENT}: no usable response)
        </p>
      )}

      {hasMobCaps ? (
        <>
          {/* Review round 1, Important 1: this used to show current/cap with
              no instrument or time at all — `paper mobcaps <world>` is its
              OWN RCON call (content.go:170), a separate, unsigned
              measurement from the entity-list one above, not a re-reference
              to it. */}
          <p className="mono diag-line" data-testid="diagnostic-mobcaps">
            Mob caps ({MOBCAP_CENSUS_INSTRUMENT}, {formatDate(d.createdAt)})
          </p>
          <ul className="diag-table mono">
            {d.mobCaps.map((c) => (
              <li key={c.category}>{c.category} — {c.current} / {c.cap}</li>
            ))}
          </ul>
        </>
      ) : (
        <p className="mono diag-line" data-testid="diagnostic-mobcaps">
          Mob caps — not measured ({MOBCAP_CENSUS_INSTRUMENT}: no usable response)
        </p>
      )}

      {(hasEntities || hasMobCaps) && (
        <div className="diag-levers">
          <div className="diag-block-title mono">Levers (you apply these; we don&apos;t touch your world)</div>
          {overCap.length === 0 && d.topEntities.length === 0 ? (
            <p className="mono diag-line">Nothing measured is over its configured cap right now.</p>
          ) : (
            <>
              {overCap.slice(0, 3).map((c) => (
                /* The category is a raw Paper identifier and has to be
                   written as one. The live capture on willowsmp prints
                   monster, creature, ambient, axolotls, water_creature,
                   water_ambient and underground_water_creature — so the old
                   phrasing, "fewer {category} to fight or farm", rendered
                   "fewer creature to fight or farm" and "fewer
                   underground_water_creature to fight or farm" on every real
                   server. Using the id as a NAMED CATEGORY reads correctly
                   for all of them, and the sentence still carries the lever's
                   cost, which is the point of showing it (spec §6). */
                <p key={c.category} className="mono diag-line">
                  {c.category}: {(c.current / c.cap).toFixed(1)}× its configured cap. Lower the cap
                  (server.properties or a Paper per-world config). The cost is fewer mobs in the{" "}
                  {c.category} category, so less to farm or fight.
                </p>
              ))}
              {d.topEntities.length > 0 && (
                <>
                  {/* "Most numerous MEASURED entity type" — not "heaviest"
                      or "load": the census sorts strictly by count, with no
                      weighting by compute cost anywhere in the pipeline
                      (see the overCap comment above). A common-but-cheap
                      entity type outranking a rare-but-expensive one is
                      exactly the failure this wording used to invite. */}
                  <p className="mono diag-line">Most numerous measured entity types (by count, not weighted by cost):</p>
                  {d.topEntities.slice(0, 3).map((e) => (
                    <p key={e.type} className="mono diag-line">
                      {e.count} × {e.type}: /kill, a plugin entity limiter, or removing what spawns them
                      trims it. Fewer of these changes gameplay.
                    </p>
                  ))}
                </>
              )}
            </>
          )}
        </div>
      )}
    </div>
  );
}

// provenanceText names WHERE this snapshot was measured and WHAT the server
// was running at that moment. Design doc §3 puts node_id, core_type and
// mc_version on every snapshot for a stated reason: "a snapshot read after a
// core upgrade describes a server that no longer exists", and a measurement
// taken on the wrong node is a class this project has already shipped once
// (cluster-aware-disk-usage-fix). All three reached the panel's type and were
// then rendered nowhere, so the card could not tell a reader which server its
// numbers actually describe.
//
// Every part is omitted when the wire did not carry it. No "unknown", and in
// particular no falling back to the CURRENT serverType prop: that is the
// substitution the whole card exists to prevent.
function provenanceText(d: Diagnostic): string | null {
  const core = [d.coreType, d.mcVersion].filter((v) => v !== "").join(" ");
  const where = d.nodeId !== "" ? `Measured on node ${d.nodeId}` : "";
  if (core === "" && where === "") return null;
  if (core === "") return `${where}.`;
  return `${where === "" ? "" : where + " · "}${core}: what this server was running when this snapshot was taken.`;
}

function DiagnosticRow({ d, expanded, onToggle }: {
  d: Diagnostic; expanded: boolean; onToggle: () => void;
}) {
  const provenance = provenanceText(d);
  return (
    <div className="diag-row" data-testid={"diagnostic-" + d.id}>
      <button
        type="button" className="diag-row-toggle mono"
        aria-expanded={expanded} aria-controls={"diagnostic-detail-" + d.id}
        onClick={onToggle}
      >
        <span className="mch-caret" aria-hidden="true">{expanded ? "▾" : "▸"}</span>
        <span className={"mchip diag-kind"} data-tone={d.kind === "auto" ? "mute" : undefined}>{d.kind}</span>
        <span>{formatDate(d.createdAt)}</span>
      </button>
      {expanded && (
        <div id={"diagnostic-detail-" + d.id} className="diag-detail">
          {provenance && (
            <p className="mono mch-note" data-testid="diagnostic-provenance">{provenance}</p>
          )}
          <PlatformBlock d={d} />
          <ContentBlock d={d} />
        </div>
      )}
    </div>
  );
}

export function DiagnosticsPanel({ serverId, serverType, serverVersion, initial }: {
  serverId: string; serverType?: string; serverVersion?: string; initial?: Diagnostic[];
}) {
  const [items, setItems] = useState<Diagnostic[]>(initial ?? []);
  const [open, setOpen] = useState(false);
  const [expandedId, setExpandedId] = useState<string | null>(null);
  const [listFailed, setListFailed] = useState(false);
  const [running, setRunning] = useState(false);
  const [runError, setRunError] = useState<string | null>(null);
  // AssistantPanel is the only writer of this store (its own thread GET —
  // 404 means not in the beta / not a member, task-15 review r1 finding 2).
  // Defaults to false until that GET resolves, so this button cannot open a
  // drawer AssistantPanel has already decided not to render.
  const assistantAvailable = useAssistantAvailable(serverId);

  useEffect(() => {
    // Недоступное хранилище (приватный режим) не должно ронять панель.
    try { if (localStorage.getItem(OPEN_KEY) === "1") setOpen(true); } catch { /* не помним */ }
  }, []);

  // A marker click on the tick chart (TickChart.tsx's DIAGNOSTIC_SELECT_EVENT)
  // names the id it wants shown. This card is the one that owns the detail
  // view, so it reacts by opening itself and expanding that row — the same
  // "click on the dip becomes a diagnosis" the spec asks for, wired without
  // page.tsx (a server component) needing to hold any shared client state
  // between two otherwise-independent cards.
  useEffect(() => {
    function onSelect(e: Event) {
      const id = (e as CustomEvent<unknown>).detail;
      if (typeof id !== "string") return;
      setOpen(true);
      try { localStorage.setItem(OPEN_KEY, "1"); } catch { /* не помним */ }
      setExpandedId(id);
    }
    window.addEventListener(DIAGNOSTIC_SELECT_EVENT, onSelect);
    return () => window.removeEventListener(DIAGNOSTIC_SELECT_EVENT, onSelect);
  }, []);

  // Scrolls the newly-expanded row into view — mainly for the marker-click
  // path above, where the row that just opened may be off-screen (the chart
  // that was clicked sits above this card).
  useEffect(() => {
    if (!expandedId) return;
    const el = document.querySelector(`[data-testid="diagnostic-${expandedId}"]`);
    // jsdom (the test environment) does not implement scrollIntoView at all —
    // every real browser does, but this guard keeps a test render from
    // throwing instead of silently no-op'ing the way a real absence would.
    if (el && typeof (el as HTMLElement).scrollIntoView === "function") {
      (el as HTMLElement).scrollIntoView({ behavior: "smooth", block: "nearest" });
    }
  }, [expandedId]);

  const abortRef = useRef<AbortController | null>(null);
  const load = useCallback(async () => {
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    try {
      const r = await fetch(`/dashboard/servers/${serverId}/diagnostics`, { signal: ac.signal, cache: "no-store" });
      if (ac.signal.aborted) return;
      if (!r.ok) { setListFailed(true); return; }
      const json = await r.json();
      if (ac.signal.aborted) return;
      setItems(json.diagnostics ?? []);
      setListFailed(false);
    } catch {
      if (!ac.signal.aborted) setListFailed(true);
    }
  }, [serverId]);

  useEffect(() => {
    // Свёрнутая карточка не поллит — снапшоты редки (кулдаун 5 минут,
    // internal/api/diagnostics.go), а раскрыть её никто не может, пока она
    // свёрнута.
    if (!open) return;
    load();
    const t = setInterval(() => { if (!document.hidden) load(); }, DIAG_REFRESH_MS);
    return () => clearInterval(t);
  }, [open, load]);

  async function runNow() {
    setRunning(true);
    setRunError(null);
    try {
      const r = await fetch(`/dashboard/servers/${serverId}/diagnostics`, { method: "POST", cache: "no-store" });
      if (!r.ok) {
        setRunError(apiMessage(await r.text()));
        return;
      }
      const d: Diagnostic = await r.json();
      setItems((prev) => [d, ...prev.filter((p) => p.id !== d.id)]);
      setExpandedId(d.id);
    } catch {
      setRunError("Couldn't reach the diagnostics service.");
    } finally {
      setRunning(false);
    }
  }

  return (
    <div className="mcard" data-open={open} style={{ marginTop: 18 }}>
      <div className="mcard-head">
        <button
          type="button" className="mch-toggle"
          aria-expanded={open} aria-controls="lag-diagnostics-body"
          onClick={() => {
            const next = !open;
            setOpen(next);
            try { localStorage.setItem(OPEN_KEY, next ? "1" : "0"); } catch { /* не помним */ }
          }}
        >
          <span className="mch-caret" aria-hidden="true">▸</span>
          Lag diagnostics
          {!open && items.length > 0 && (
            <span className="mchip">{items.length} snapshot{items.length === 1 ? "" : "s"}</span>
          )}
        </button>
      </div>

      {open && (
        <div className="mcard-body" id="lag-diagnostics-body">
          <div className="diag-toolbar">
            <button type="button" className="btn" disabled={running} onClick={runNow}>
              {running ? "Diagnosing…" : "Diagnose now"}
            </button>
            {/* Opens the assistant drawer with a ready-made question — it never
                sends anything itself, the owner still presses Send (task-15
                brief). Gated on the shared availability store (review r1
                finding 2): AssistantPanel hides its own launch button when
                the thread isn't available (404 — not in the beta, not a
                member), and without this gate the click would open nothing,
                silently. */}
            {assistantAvailable && (
              <button
                type="button" className="btn"
                onClick={() => window.dispatchEvent(new CustomEvent(ASSISTANT_OPEN_EVENT, { detail: { prompt: "Explain my latest lag diagnosis." } }))}
              >
                Explain this
              </button>
            )}
            {runError && <p className="mono diag-line" style={{ color: "var(--warn)" }}>{runError}</p>}
          </div>
          {/* CONTENT_CENSUS_ABSENT_CORE states a PERMANENT fact about a core,
              and its own doc comment scopes it to "the surface that has to say
              the same permanent thing BEFORE any probe has run at all". Two
              conditions enforce that scope, and both are load-bearing:

              items.length === 0 — once even one diagnosis is listed, this
              header sat directly above measured census data that contradicts
              it. A server diagnosed on Paper and since switched to Vanilla
              (self-service) showed "This core has no content census" above
              2871 ticking entities and seven mob caps. The per-row version of
              this note was removed for exactly that reason; moving it to the
              header moved the contradiction, it did not resolve it.

              serverType — an unknown core is not a known-absent one.
              contentCensusSupportedCore returns false for both "VANILLA" and
              "", and only the first of those is something we know. */}
          {items.length === 0 && serverType && !contentCensusSupportedCore(serverType) && (
            <p className="mono mch-note">{CONTENT_CENSUS_ABSENT_CORE}</p>
          )}
          {listFailed && items.length === 0 && (
            <p className="mono diag-line">Couldn&apos;t load diagnostics.</p>
          )}
          {items.length === 0 ? (
            <p className="mono diag-line">No diagnostics yet. Click Diagnose now to take one.</p>
          ) : (
            <div className="diag-list">
              {items.map((d) => (
                <DiagnosticRow
                  key={d.id} d={d}
                  expanded={expandedId === d.id}
                  onToggle={() => setExpandedId((cur) => (cur === d.id ? null : d.id))}
                />
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
