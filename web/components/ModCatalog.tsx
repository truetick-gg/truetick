"use client";
import { useEffect, useRef, useState, useTransition } from "react";
import { browseProjectsAction, searchProjectsAction } from "@/app/actions";
import type { ProjectHit } from "@/lib/api";
import { Button, ScrollArea } from "@/components/ui";
import { modKindFor } from "@/lib/modKind";

// Modrinth category slugs, checked live against a PAPER 1.21.11 facet on
// 2026-08-10 — every one of them returns a non-empty list.
const CATEGORIES = ["management", "economy", "optimization", "adventure", "social", "utility"] as const;

// Server types projectFacets (internal/catalog/modrinth.go) actually knows a
// loader facet for. Anything else falls through to a bare "project_type:mod"
// facet with no loader filter, so browse would open on a top-20 list of
// Fabric/Forge mods that cannot run on, say, a VELOCITY proxy or a PUMPKIN
// server — and catalog.Checkable is false for those too, so AddServerMod's
// compatibility gate would wave the install through instead of catching it.
const MODELLED = new Set(["PAPER", "PURPUR", "FORGE", "NEOFORGE", "FABRIC"]);

// The catalog half of the plugins panel: search plus browse. It is a separate
// component from ModsManager because it owns a different data source and a
// different lifecycle — installed rows come from the server render, these come
// from an upstream call on every keystroke or chip.
//
// Browse exists because a search box can only answer a name you already know.
// Measured 2026-08-10 (method, queries and its known false-negative caveat in
// docs/superpowers/specs/2026-08-10-plugin-browse-and-provenance-design.md):
// 82% of the 427 catalog-managed install rows on this fleet arrived as
// hand-uploaded jars (350 of 427, counting all three sources), while 63 of
// the 73 distinct uploaded plugins were in this catalog all along.
export function ModCatalog({ serverId, serverType, platform, onAdd, pending, alternatives, installed }: {
  serverId: string; serverType: string; platform: string;
  onAdd: (h: ProjectHit) => void; pending: boolean; alternatives: string[];
  // Keyed exactly like ModsManager's own installed-row key (`m.source +
  // m.projectId`, both already lower-case there) so a hit already on the
  // server can be marked, not re-offered as addable. ProjectHit.platform is
  // upper-case ("MODRINTH"), so callers/renderers on this side must
  // lower-case it before comparing — see the render below.
  installed: Set<string>;
}) {
  const [hits, setHits] = useState<ProjectHit[]>([]);
  const [category, setCategory] = useState("");
  const [query, setQuery] = useState("");
  const [degraded, setDegraded] = useState(false);
  const [err, setErr] = useState("");
  const [busy, start] = useTransition();
  const debounce = useRef<ReturnType<typeof setTimeout> | null>(null);
  const seq = useRef(0);

  const browsable = platform === "MODRINTH" && MODELLED.has(serverType);
  // Found by a repo-wide grep after four other inline copies of this exact
  // split had each shipped wrong at least once (see web/lib/modKind.ts for
  // the full history) — this one predates the feature that found it
  // (2026-08-10) and was still correct today, which is exactly the risk: a
  // copy nobody is watching that the next author edits independently and
  // gets wrong. modKindFor is the one place allowed to compute this now.
  const noun = modKindFor(serverType).plural;

  useEffect(() => () => { if (debounce.current) clearTimeout(debounce.current); }, []);

  // Browse whenever there is no query to search. This is the fix: an untouched
  // box shows the catalog instead of nothing.
  //
  // The guard is split in two on purpose. Search always owns the list once
  // there's a real query, regardless of platform or server type. Below that,
  // an unbrowsable rail (CurseForge, or a server type MODELLED doesn't cover)
  // must clear whatever an earlier browsable render populated — otherwise
  // switching the platform selector leaves the previous rail's hits on
  // screen with live Add buttons under a selector that now reads differently.
  useEffect(() => {
    if (query.trim().length >= 2) return; // search owns the list
    if (!browsable) { setHits([]); setErr(""); setDegraded(false); return; }
    const my = ++seq.current;
    start(async () => {
      const r = await browseProjectsAction(serverId, category, platform);
      if (my !== seq.current) return;
      setErr(r.error ?? "");
      setHits(r.hits ?? []);
      setDegraded(false);
    });
  }, [serverId, category, platform, query, browsable]);

  function onQuery(q: string) {
    setQuery(q);
    if (debounce.current) clearTimeout(debounce.current);
    if (q.trim().length < 2) return; // the browse effect takes over
    const my = ++seq.current;
    debounce.current = setTimeout(() => start(async () => {
      const r = await searchProjectsAction(serverId, q, platform);
      if (my !== seq.current) return;
      setErr(r.error ?? "");
      setHits(r.hits ?? []);
      setDegraded(r.degraded === true);
    }), 350);
  }

  return (
    <div style={{ display: "grid", gap: 8 }}>
      <input className="field" placeholder={`Search ${noun}…`} value={query}
        onChange={e => onQuery(e.target.value)} />
      {browsable ? (
        <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
          <Button disabled={busy || pending} onClick={() => setCategory("")}
            aria-pressed={category === ""}>all</Button>
          {CATEGORIES.map(c => (
            <Button key={c} disabled={busy || pending} onClick={() => setCategory(c)}
              aria-pressed={category === c}>{c}</Button>
          ))}
        </div>
      ) : null}
      {degraded ? (
        <p className="mono" style={{ fontSize: 12, color: "var(--warn)" }}>
          {platform === "CURSEFORGE" ? "CurseForge" : "Modrinth"} search is down on their side. This is an exact-name match, not full results.
        </p>
      ) : null}
      {hits.length > 0 ? (
        <ScrollArea maxHeight={260}>
          <ul className="mono" style={{ listStyle: "none", margin: 0, padding: 0, border: "2px solid var(--line)" }}>
            {hits.map(h => {
              // Match on id OR slug: server_mods.project_id does not always
              // hold the Modrinth project id — production carries historical
              // rows keyed by slug instead ("chunky", "viaversion"). Matching
              // id alone misses those, so an already-installed plugin shows a
              // live Add button; clicking it writes a second row for the same
              // plugin under a different key, and MODRINTH_PROJECTS then
              // lists it twice — which aborts itzg's init before Java starts.
              // The `!!h.slug` guard matters: slug can be absent/empty at
              // runtime, and without it an empty slug would probe the set
              // with a bare platform prefix and false-match a row whose
              // projectId also happens to be empty.
              const key = h.platform.toLowerCase();
              const isInstalled = installed.has(key + h.id) || (!!h.slug && installed.has(key + h.slug));
              return (
                <li key={h.platform + h.id} style={{ display: "flex", justifyContent: "space-between", alignItems: "center", padding: 8, borderTop: "1px solid var(--line)" }}>
                  <span style={{ display: "flex", gap: 8, alignItems: "center" }}>
                    {/* eslint-disable-next-line @next/next/no-img-element */}
                    {h.iconUrl ? <img src={h.iconUrl} alt="" width={24} height={24} /> : null}
                    <span>
                      {h.name}
                      {h.usedHere ? (
                        <span style={{ marginLeft: 6, fontSize: 11, color: "var(--text-mute)" }}>
                          used on other servers here
                        </span>
                      ) : null}
                      <br />
                      <span style={{ color: "var(--text-mute)", fontSize: 12 }}>{h.description}</span>
                    </span>
                  </span>
                  <Button disabled={isInstalled || pending || busy} onClick={() => onAdd(h)}>
                    {isInstalled ? "Installed" : "Add"}
                  </Button>
                </li>
              );
            })}
          </ul>
        </ScrollArea>
      ) : null}
      {/* attempted: a request actually went out (browse fires whenever the
          rail is browsable, search fires at 2+ characters) — without this,
          the untouched-box state (unbrowsable rail, no query yet) would read
          the same as "we asked and found nothing", which isn't true. */}
      {!busy && !err && hits.length === 0 && (browsable || query.trim().length >= 2) ? (
        <p className="mono" style={{ color: "var(--text-mute)", fontSize: 12 }}>
          {query.trim().length >= 2
            ? `No ${noun} found for "${query.trim()}".`
            : category
              ? `No ${noun} found in ${category}.`
              : `No ${noun} found.`}
        </p>
      ) : null}
      {err ? (
        <div style={{ display: "grid", gap: 4 }}>
          <p style={{ color: "var(--bad)", margin: 0 }}>{err}</p>
          {alternatives.length > 0 ? (
            <p className="mono" style={{ fontSize: 12, color: "var(--text-mute)", margin: 0 }}>
              Meanwhile you can {alternatives.join(", or ")}.
            </p>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
