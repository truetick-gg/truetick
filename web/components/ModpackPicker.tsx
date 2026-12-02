"use client";
import { useEffect, useRef, useState, useTransition } from "react";
import { searchModpacksAction, getModpackVersionsAction } from "@/app/actions";
import type { ModpackHit, PackVersion } from "@/lib/api";
import type { ModpackSel } from "@/lib/serverDraft";

const fieldLayout = { display: "block", width: "100%", marginTop: 8 } as const;

// CF refs are slugs (CF_SLUG env), Modrinth refs are project ids.
const refOf = (h: ModpackHit) => (h.platform === "CURSEFORGE" ? h.slug : h.id);

// Search-and-pick UI for modpacks.
//
// Two ownership modes:
//  - No `onSelect` (legacy): writes the selection into its own hidden form
//    fields (modpackPlatform/modpackRef/modpackVersion) for createServerAction.
//  - `onSelect` given: the parent owns the selection (create-server draft —
//    spec 2026-09-22 §4.3). No hidden fields here; every change is reported
//    synchronously from the event handler that made it, so the parent's
//    hidden fields never lag behind a keystroke. `initialSelection` restores a
//    previously picked pack when this picker remounts (mode switch, slot
//    panel reopened) — without searching again.
//
// `initialQuery` seeds a deep-link (?modpack=<slug>) — it prefills the search
// box, fires the same search path as manual typing (immediately, no debounce),
// and auto-selects the hit whose slug matches exactly once results land.
// `initialPlatform` (already uppercased, e.g. "CURSEFORGE") picks which
// catalog that initial search runs against; defaults to Modrinth like the
// manual picker does. Irrelevant when cfEnabled is false — CurseForge is
// config-gated regardless of the deep link. When that gate silently
// substitutes Modrinth for a requested CurseForge deep link, auto-select is
// disabled (see effectiveInitialPlatform below) — the user still sees
// results and can pick manually, but we don't auto-select a pack on a
// platform they didn't ask for.
export function ModpackPicker({
  cfEnabled,
  initialQuery,
  initialPlatform,
  onSelect,
  initialSelection,
}: {
  cfEnabled: boolean;
  initialQuery?: string;
  initialPlatform?: string;
  onSelect?: (sel: ModpackSel | null) => void;
  initialSelection?: ModpackSel | null;
}) {
  const effectiveInitialPlatform = cfEnabled && initialPlatform === "CURSEFORGE" ? "CURSEFORGE" : "MODRINTH";
  const [platform, setPlatform] = useState(initialSelection?.platform ?? effectiveInitialPlatform);
  const [query, setQuery] = useState(initialSelection ? "" : initialQuery ?? "");
  const [hits, setHits] = useState<ModpackHit[]>([]);
  const [picked, setPicked] = useState<ModpackHit | null>(() =>
    initialSelection ? { platform: initialSelection.platform, id: initialSelection.ref, slug: initialSelection.ref, name: initialSelection.title, downloads: 0 } : null,
  );
  const [versions, setVersions] = useState<PackVersion[]>([]);
  const [versionId, setVersionId] = useState(initialSelection?.version ?? "");
  const [err, setErr] = useState("");
  const [, start] = useTransition();
  const debounce = useRef<ReturnType<typeof setTimeout> | null>(null);
  // seq discards out-of-order async responses (search and version loads race
  // when the user types or picks again before the previous call lands).
  const seq = useRef(0);
  // Guards the deep-link auto-select so it only fires once, for the initial
  // query's results — not for every later search that happens to match.
  // Also disarmed permanently the moment the user types manually (onQuery),
  // so a later manual search that happens to surface the deep-linked slug
  // never auto-selects it. A restored selection counts as already selected.
  const autoSelected = useRef(!!initialSelection);

  const emit = (p: ModpackHit | null, vId: string) => {
    onSelect?.(p ? { platform: p.platform, ref: refOf(p), version: vId, title: p.name } : null);
  };

  // An unmounted picker (slot panel closed, view switched mid-load) must not
  // report a late version load over what a newer instance has chosen since.
  const mounted = useRef(true);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      if (debounce.current) clearTimeout(debounce.current);
    };
  }, []);

  // Shared search path: both manual typing (debounced) and the deep-link
  // prefill (immediate, on mount) call this. Only the fetch itself —
  // clearing any existing selection is the caller's job (see onQuery) so it
  // happens synchronously on keystroke, not delayed behind the debounce.
  function runSearch(q: string) {
    const my = ++seq.current;
    start(async () => {
      const r = await searchModpacksAction(q, platform);
      if (my !== seq.current) return; // stale response — a newer query is in flight
      setErr(r.error ?? "");
      setHits(r.hits ?? []);
    });
  }

  function onQuery(q: string) {
    setQuery(q);
    // Clear any existing selection synchronously, on every keystroke — not
    // inside the debounced runSearch. Otherwise a picked pack (and its
    // hidden modpackPlatform/modpackRef/modpackVersion fields) stays live
    // for up to 350ms after the user starts typing something else, and a
    // "Create Server" click in that window would silently submit the old
    // pack.
    setPicked(null); setVersions([]); setVersionId("");
    // Invalidate any in-flight version load NOW — runSearch bumps seq only
    // after the debounce, and a load landing in that window would re-select
    // the pack just cleared.
    seq.current++;
    emit(null, "");
    // Manual typing permanently disarms the deep-link auto-select — once the
    // user has taken the wheel, a later search result matching the original
    // slug should never auto-select out from under them.
    autoSelected.current = true;
    if (debounce.current) clearTimeout(debounce.current);
    debounce.current = setTimeout(() => runSearch(q), 350);
  }

  // Loads the pack's versions; keeps `keep` when it is still offered, else the
  // newest usable one. Shared by a fresh pick and a restored selection.
  function loadVersions(h: ModpackHit, keep: string) {
    const my = ++seq.current;
    start(async () => {
      const r = await getModpackVersionsAction(h.platform, refOf(h));
      if (my !== seq.current || !mounted.current) return; // stale: user picked/cleared again, or unmounted
      setErr(r.error ?? "");
      const usable = (r.versions ?? []).filter(v => v.loader !== "");
      setVersions(usable);
      const v = usable.some(x => x.id === keep) ? keep : usable[0]?.id ?? "";
      setVersionId(v);
      emit(h, v);
    });
  }

  // Deep-link prefill: run the initial search right away (no debounce, no
  // waiting on user input) so a `?modpack=` link shows results immediately.
  // A restored selection loads its versions instead of searching.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => {
    if (picked && initialSelection) loadVersions(picked, initialSelection.version);
    else if (initialQuery) runSearch(initialQuery);
  }, []);

  function pick(h: ModpackHit) {
    setPicked(h); setHits([]); setVersions([]); setVersionId("");
    emit(h, "");
    loadVersions(h, "");
  }

  // Deep-link auto-select: once the initial search's results land, if one
  // hit's slug matches the deep-linked slug exactly, select it via the same
  // handler a click would use — no auto-submit of the surrounding form.
  // Scoped to the initial deep-link search only, two ways:
  //  - `query === initialQuery` — a manual search that happens to surface
  //    the original slug must not auto-select (onQuery also disarms
  //    autoSelected.current directly, so this is defense in depth).
  //  - `effectiveInitialPlatform === initialPlatform` — if the requested
  //    platform got silently substituted (e.g. CurseForge requested but
  //    cfEnabled is false, falling back to Modrinth), don't auto-select a
  //    same-slug pack on the substituted platform the user didn't ask for;
  //    they still see results and can pick manually.
  useEffect(() => {
    if (!initialQuery || autoSelected.current || hits.length === 0 || query !== initialQuery) return;
    if (initialPlatform && effectiveInitialPlatform !== initialPlatform) return;
    const match = hits.find(h => h.slug === initialQuery);
    if (match) {
      autoSelected.current = true;
      pick(match);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hits, initialQuery, query]);

  const version = versions.find(v => v.id === versionId);
  return (
    <div style={{ display: "grid", gap: 12 }}>
      {cfEnabled ? (
        <label className="mono">Platform
          <select value={platform} onChange={e => { setPlatform(e.target.value); setHits([]); setPicked(null); setVersions([]); setVersionId(""); seq.current++; emit(null, ""); }} className="field" style={fieldLayout}>
            <option value="MODRINTH">Modrinth</option>
            <option value="CURSEFORGE">CurseForge</option>
          </select>
        </label>
      ) : null}
      <label className="mono">Modpack
        <input placeholder="Search packs…" value={query} onChange={e => onQuery(e.target.value)} className="field" style={fieldLayout} />
      </label>
      {hits.length > 0 ? (
        <ul className="mono" style={{ listStyle: "none", margin: 0, padding: 0, border: "2px solid var(--line)" }}>
          {hits.map(h => (
            <li key={h.platform + h.id}>
              <button type="button" onClick={() => pick(h)}
                style={{ display: "flex", gap: 10, width: "100%", textAlign: "left", padding: 10, background: "transparent", border: 0, borderTop: "1px solid var(--line)", color: "var(--text)", cursor: "pointer" }}>
                {/* eslint-disable-next-line @next/next/no-img-element */}
                {h.iconUrl ? <img src={h.iconUrl} alt="" width={28} height={28} /> : null}
                <span>
                  <strong>{h.name}</strong>
                  <br />
                  <span className="fs-xs" style={{ color: "var(--text-mute)"}}>{h.description}</span>
                </span>
              </button>
            </li>
          ))}
        </ul>
      ) : null}
      {picked ? (
        <div className="mono" style={{ padding: 10, border: "2px solid var(--line)" }}>
          Selected: <strong>{picked.name}</strong>
          <label style={{ display: "block", marginTop: 8 }}>Pack version (pinned, upgrades only when you choose)
            <select value={versionId} onChange={e => { setVersionId(e.target.value); emit(picked, e.target.value); }} className="field" style={fieldLayout}>
              {versions.map(v => <option key={v.id} value={v.id}>{v.name} — MC {v.mcVersion} ({v.loader})</option>)}
            </select>
          </label>
        </div>
      ) : null}
      {err ? <p style={{ color: "var(--bad)" }}>{err}</p> : null}
      {onSelect ? null : (
        <>
          <input type="hidden" name="modpackPlatform" value={picked && versionId ? picked.platform : ""} />
          <input type="hidden" name="modpackRef" value={picked ? refOf(picked) : ""} />
          <input type="hidden" name="modpackVersion" value={versionId} />
        </>
      )}
      {version ? <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>Loader {version.loader} is set by the pack. First install can take several minutes.</p> : null}
    </div>
  );
}
