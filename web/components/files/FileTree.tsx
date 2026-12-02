"use client";
import { useEffect, useRef, useState } from "react";
import { listFilesAction } from "@/app/actions";
import type { FileEntry } from "@/lib/api";

// A folder-only navigation tree, built entirely from the existing per-folder
// listFilesAction — one call per node, the first time (and only the first
// time) it is expanded. Deliberately NOT backed by a recursive-listing RPC:
// that belongs to tree SEARCH, a different slice (S2b-2d design doc), and
// adding one here would also mean fetching every node's children up front,
// which this component must not do — a node's children are unknown until it
// is expanded, on purpose.
//
// This is the component in isolation (S2b-2d Task 3; wiring into the panel
// is Task 4). It does not call useFileListing and is not handed that hook's
// `load`. Task 1's review (see docs/superpowers/sdd .../progress.md,
// "CARRY INTO TASK 3/4") flagged that useFileListing's only protection
// against a caller reaching its RAW load (which cannot close the editor,
// cannot prune the selection, cannot run the discard prompt FileBrowser
// wraps around it) is naming and local scope in FileBrowser.tsx, not types —
// a child prop typed `(path: string) => void` fits BOTH the raw load and a
// safely wrapped one, so nothing stops the wrong one from being passed
// in silently. `onSelectFolder` below is that exact shape on purpose: this
// component only reports "a folder was chosen, here is its path" — the same
// contract FileList already uses for onOpenDir/onOpenFile. It is the
// PARENT's job (Task 4) to decide what choosing a folder means (confirm
// discard, close the editor, refresh the listing, ...) and to supply its own
// wrapper, exactly the way FileBrowser.tsx already wraps load() for FileList.
export type FileTreeProps = {
  id: string;
  /** The folder currently open in the file list, so this can mark the one
   *  matching node — the ONLY thing this prop is used for. This component
   *  never reads or writes the listing itself. */
  selectedPath: string;
  /** A folder node was clicked. See the module comment above for why this is
   *  a plain (path) => void and not the hook's `load`. */
  onSelectFolder: (path: string) => void;
  /** Whole-branch review (Important, I2): a mutation made through the LIST
   *  (delete/rename/copy/newFile/newFolder/upload — anything that goes
   *  through FileBrowser's reloadThenReport wrapper) changes a folder's
   *  contents without this component ever hearing about it — its own cache
   *  (`nodes`, below) has no other way to learn a node it already fetched has
   *  gone stale. `path` names the folder whose CHILD LIST just changed;
   *  `token` increments on every such mutation whose OWN underlying request
   *  succeeded, regardless of how the LIST's own follow-up reload went
   *  (whole-branch review round 3, Important 2 — "ok"-only used to miss a
   *  mutation whose reload came back "cancelled" or "failed", even though
   *  the mutation itself had already happened; see FileBrowser.tsx's own
   *  comment on where this is set) — never on a plain navigation — so a
   *  repeat mutation on the SAME path (delete another file from an
   *  already-invalidated folder) is still a distinct signal, not a value the
   *  effect below could mistake for "already handled". Optional so a caller
   *  that never mutates anything (there is only one today — FileBrowser.tsx
   *  — but a future isolated use of this component, matching how the
   *  existing tests render it standalone, must not be forced to invent one)
   *  can simply omit it. */
  invalidate?: { path: string; token: number };
};

type NodeStatus = "loading" | "loaded" | "error";

interface TreeNodeState {
  status: NodeStatus;
  /** Whether this node's children are currently shown. Independent of
   *  `status` for a "loaded" node: collapsing and re-expanding only flips
   *  this, and the cached result is reused, never refetched. NOT
   *  independent for an "error" node — every click on that node's toggle
   *  (see toggle(), below) re-runs loadNode instead of just flipping this,
   *  because a failed read is exactly the case that must be retriable. */
  expanded: boolean;
  /** Subfolder names only (files are dropped) — the tree never shows a
   *  file. Sorted case-insensitively, same collation as FileList's own
   *  sortEntries (lib/files.ts). Meaningless while status === "loading";
   *  left at [] on "error" (there is nothing to show either way, and
   *  nothing here ever refetches a LOADED node on its own initiative —
   *  whole-branch review, Minor M3: toggle(), below, DOES refetch an "error"
   *  node on every click, by design, that being the retry — so a stale
   *  non-empty value could never silently survive under an "error" status,
   *  but a "loaded" one is never refetched merely by collapsing and
   *  re-expanding it; that only flips `expanded` and reuses whatever is
   *  already cached here. A SECOND trigger exists that DOES refetch a
   *  loaded, expanded node without any collapse/re-expand — the invalidate
   *  effect further down (see its own comment, whole-branch review round 3,
   *  Minor 6; round 4 widened it to every expanded DESCENDANT of the
   *  invalidated path, not just an exact match): a mutation elsewhere
   *  invalidating this path (or an ancestor of it) refetches it immediately
   *  if it was on screen. "Never refetched at all" was true only until that
   *  effect existed). */
  children: string[];
}

const ROOT = "";

function join(parent: string, name: string): string {
  return parent ? `${parent}/${name}` : name;
}

export function FileTree({ id, selectedPath, onSelectFolder, invalidate }: FileTreeProps) {
  // Keyed by full folder path ("" = root). Whole-branch review round 6
  // (Minor): the two claims this comment used to make — "a path absent from
  // this map has never been expanded" and "once a path reaches 'loaded' or
  // 'error' it stays in the map forever" — are both false, and have been
  // since round 3's invalidate effect (documented at length further down,
  // where it lives): a mutation elsewhere DELETES a path (and its cached
  // subtree — round 3, Minor 7) from this exact map, so a path CAN be
  // absent after having been fetched, and CAN stop being "loaded"/"error"
  // without ever going through "loading" again first. What is still true,
  // and is the actual invariant the brief's "loads a node's children once"
  // test pins: absent from the map means the NEXT expand has to fetch —
  // never fetched yet, or fetched-then-invalidated, look identical from
  // here, and both correctly trigger loadNode on the next expand. Collapsing
  // and re-expanding an entry that IS still in the map only flips
  // `expanded` and reuses whatever is cached — that part never changed.
  const [nodes, setNodes] = useState<Record<string, TreeNodeState>>({});

  // Mirrors `id` for loadNode (below) to read AFTER an in-flight fetch
  // resolves — same pattern as useFileListing.ts's own `pathRef`, and for
  // the identical reason: a plain closure over `id` only ever sees the value
  // from the render that STARTED the fetch, which is exactly the stale value
  // a just-resolved fetch must detect. Assigned directly during render (not
  // in an effect) — a read-only mirror with no side effects of its own.
  //
  // Review finding (Critical): ServerSections keeps one FileBrowser pane
  // mounted across a server switch — the same shape as Task 1's own Critical
  // (useFileListing's id-triggered load calling the wrong `load`) — so `id`
  // changing on a LIVE FileTree instance, with a node's fetch already in
  // flight for the OLD id, is ordinary use. Without this guard, that stale
  // fetch's write-back landed under the NEW id's tree: a folder name that
  // collides between servers (plugins/world/logs are common) silently
  // auto-expanded showing the OLD server's contents, and clicking it fired
  // onSelectFolder with a path that belongs to a different server than the
  // one on screen.
  const idRef = useRef(id);
  idRef.current = id;

  // Paths with a fetch currently in flight — checked and updated
  // SYNCHRONOUSLY, unlike `nodes` (React state, whose commit is not visible
  // to a second toggle() call dispatched in the same batch as the first).
  // Review finding (Minor): two clicks on the same never-expanded node
  // inside one event-handler batch both read `nodes[path]` as "never
  // fetched" — a check against committed state alone cannot tell them apart.
  const inFlightRef = useRef<Set<string>>(new Set());

  async function loadNode(path: string) {
    // Review finding (Important, round 2): `inFlightRef.current` is
    // REASSIGNED to a brand-new Set on every `id` change (the effect below).
    // Reading `inFlightRef.current` fresh inside `finally` — instead of the
    // Set this fetch actually added itself to — meant a fetch still in
    // flight from the OLD id, resolving after the switch, deleted from
    // whatever Set is CURRENT at that moment: the NEW id's Set. Two servers
    // sharing a folder name ("plugins", "world" — common) then lost their
    // own legitimate in-flight marker to a stranger's cleanup, reopening the
    // exact double-fetch window inFlightRef exists to close (see the Minor
    // finding above). Capturing the Set here, at fetch start, means this
    // fetch only ever cleans up its own bookkeeping.
    const inFlight = inFlightRef.current;
    inFlight.add(path);
    setNodes(prev => ({
      ...prev,
      [path]: { status: "loading", expanded: true, children: prev[path]?.children ?? [] },
    }));
    const forId = id; // the id THIS fetch was issued for, not whatever id is current when it resolves
    try {
      const r = await listFilesAction(forId, path);
      if (forId !== idRef.current) return; // the server changed under us — discard, do not write
      setNodes(prev => {
        if (r.error) {
          // A failed read is cached too, so it survives a re-render without
          // silently disappearing — but it is NOT a dead end: toggle()
          // (below) re-runs loadNode for any node whose status is "error"
          // on its very next click, so a transient failure (a network blip,
          // same shape file-browser-listing-wrapper.test.tsx already models
          // for the main listing) is one click away from a real retry, not
          // stuck until the owner reloads the page or switches servers.
          return { ...prev, [path]: { status: "error", expanded: prev[path]?.expanded ?? true, children: [] } };
        }
        const children = (r.entries ?? [])
          .filter((e: FileEntry) => e.isDir)
          .map((e: FileEntry) => e.name)
          .sort((a, b) => a.localeCompare(b, undefined, { sensitivity: "base" }));
        return { ...prev, [path]: { status: "loaded", expanded: prev[path]?.expanded ?? true, children } };
      });
    } finally {
      inFlight.delete(path);
    }
  }

  // Whole-branch review (Minor, M5): this reset used to live entirely inside
  // the mount/id effect below (`setNodes({}); inFlightRef.current = new
  // Set();`) — an effect runs AFTER React commits and paints, so for one
  // frame between "id changed" and "this effect ran" the tree still painted
  // the OLD server's cached folders, live and clickable: onSelectFolder(path)
  // in that frame would fire with a path from a server that is no longer on
  // screen. Same class of bug as C2 (useFileListing.ts) — a guard that only
  // closes the gap AFTER the fact, not before it can be seen or clicked.
  //
  // The fix is the "adjusting state during render" pattern (React's own
  // docs): comparing `id` against what the LAST commit rendered, and calling
  // setNodes synchronously as part of THIS render when they differ. React
  // reruns the component immediately when a render calls setState like this,
  // before ever committing/painting the stale cache — so there is no frame in
  // between. `inFlightRef` is reset in the same branch, for the same reason
  // it was reset in the effect before: a NEW id's expand of a same-named
  // folder must never be blocked by a stale in-flight marker left over from
  // before the switch (an in-flight fetch for the OLD id still cleans up its
  // OWN path entry when it resolves — loadNode's `finally` above — this is
  // just about not blocking the NEW id's own fetch of that path).
  const [renderedForId, setRenderedForId] = useState(id);
  if (renderedForId !== id) {
    setRenderedForId(id);
    setNodes({});
    inFlightRef.current = new Set();
  }

  // The root starts expanded ("Корень раскрыт" — the brief's own words) and
  // its content is exactly one listFilesAction call like any other node's
  // first expand, not a special-cased fetch: run it once, on mount, and again
  // whenever `id` changes — a different server has a different tree, and the
  // cache above is scoped to THIS component instance's lifetime, not to a
  // server id, so a remount-free id swap would otherwise go on showing the
  // previous server's cached folders. The fetch itself has to stay a real
  // effect (a side effect cannot run during render) — only the STATE RESET
  // moved out, above.
  useEffect(() => {
    loadNode(ROOT);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id]);

  // Mirrors `nodes` the same way `idRef` mirrors `id` — the invalidation
  // effect below needs to read whatever is CURRENTLY cached for the
  // invalidated path (specifically: was it expanded) without taking `nodes`
  // itself as a dependency, which would refire this effect on every render
  // that changes ANY node, not just on a genuine new invalidation signal.
  const nodesRef = useRef(nodes);
  nodesRef.current = nodes;

  // Whole-branch review (Important, I2): drops a mutated folder's cached
  // children so the next expand (or, if it's expanded right now, this
  // effect itself) re-fetches instead of going on showing what a delete/
  // rename/copy/create/upload just made stale. See FileTreeProps' own doc
  // comment on `invalidate` for what the signal means and who sets it.
  //
  // Guarded on `token === 0`: that is the signal's UNSET value (FileBrowser
  // .tsx's initial state, before any mutation has happened), not a real
  // invalidation — without this guard, every fresh mount of this component
  // (Expand opening for the first time, or the token happening to already be
  // nonzero, or — the direct constructor tests below — no `invalidate` prop
  // at all) would spuriously fire on mount, take no crash, but be responding
  // to noise instead of a signal.
  useEffect(() => {
    if (!invalidate || invalidate.token === 0) return;
    const { path } = invalidate;
    // Whole-branch review round 3 (Minor 7, folded into Important 2's fix):
    // dropping ONLY `path` itself left every cached DESCENDANT of it
    // untouched — expand a folder (caching its children), delete it, then
    // recreate an EMPTY folder with the same name: the parent's own refetch
    // (below, since the parent is what actually got invalidated — the
    // deleted/recreated entry is a CHILD of it) shows the name again, but
    // the recreated node's row still looked up the OLD node's cache under
    // that same key, which this effect never touched. `prefix` mirrors
    // join()'s own convention above (no separator when `path` is root ""),
    // so a root-level invalidation (prefix "") matches every cached key —
    // deliberately: the signal only ever names the folder whose CHILD LIST
    // changed, never WHICH child, so there is no narrower prefix that could
    // tell a legitimately-untouched sibling apart from the one that was
    // actually deleted-and-recreated without knowing its name.
    const prefix = path ? `${path}/` : "";
    const stale = Object.keys(nodesRef.current).filter(k => k === path || k.startsWith(prefix));
    if (stale.length === 0) return; // nothing cached to go stale
    // Whole-branch review round 4 (Important): captured BEFORE the drop
    // below, since dropping a key loses whatever `expanded` it held — this
    // is every stale key that was actually ON SCREEN right now, `path`
    // itself included. An earlier version of this effect only ever
    // refetched `path`, on the theory that a descendant `TreeRow` whose key
    // just got dropped "just shows its cached rows until the owner
    // collapses/re-expands it" — that was false: TreeRow's `expanded` is
    // `node?.expanded ?? false` (below), so a dropped key (node undefined)
    // renders COLLAPSED immediately, not cached — confirmed by expanding
    // `logs` and `logs/2026-08-14` and firing a root-level invalidate: both
    // collapsed and lost their children from the DOM, with no refetch, and
    // the owner had to re-click through every branch they'd had open. Since
    // a root-level mutation's prefix is "" (matches every key), that meant
    // ANY create/delete/rename/upload in the root folder silently wiped the
    // WHOLE tree's expand state.
    const toRefetch = stale.filter(k => nodesRef.current[k]?.expanded);
    // Drop every stale key from the cache first — a node that reaches
    // loadNode's own "loading" write finds nothing left to fall back on for
    // `children` (loadNode's `prev[path]?.children ?? []`), which is exactly
    // right: the whole point is that the OLD children must not survive as a
    // fallback while the refetch is in flight.
    setNodes(prev => {
      const next = { ...prev };
      for (const k of stale) delete next[k];
      return next;
    });
    // Re-fetch every stale key that was actually expanded, `path` included —
    // loadNode's own "loading" write (unconditionally `expanded: true`, see
    // that function above) puts each one straight back on screen as a
    // "Loading…" row instead of leaving it collapsed with no explanation.
    // Known cost, not hidden: for a root-level invalidation this can fire
    // one fetch per currently-expanded node anywhere in the tree, all at
    // once — accepted deliberately, since the signal never says which child
    // actually changed, so there is no cheaper way to keep every open branch
    // both open AND correct. A key that was cached but NOT expanded is left
    // dropped, unfetched — the ordinary "never fetched" -> expand -> fetch
    // path picks it up on its own, same as any other stale-but-collapsed
    // node.
    for (const k of toRefetch) loadNode(k);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [invalidate?.path, invalidate?.token]);

  function toggle(path: string) {
    const node = nodes[path];
    if (!node || node.status === "error") {
      // Never fetched, or a previous fetch failed — either way this click
      // asks to load it (a retry for the error case: nothing else in this
      // component recovers a node stuck on a transient failure like
      // file-browser-listing-wrapper.test.tsx's "network blip"). Guarded by
      // inFlightRef, not `node`, because `node` can still read "undefined"
      // for a second click dispatched before the first click's "loading"
      // state has committed.
      if (inFlightRef.current.has(path)) return;
      loadNode(path);
      return;
    }
    if (node.status === "loading") return; // belt-and-braces: also guarded by inFlightRef above
    setNodes(prev => ({ ...prev, [path]: { ...prev[path], expanded: !prev[path].expanded } }));
  }

  return (
    <ul className="mono fs-sm" aria-label="Folder tree" style={{ listStyle: "none", padding: 0, margin: 0}}>
      <TreeRow
        path={ROOT}
        label="/"
        depth={0}
        forceOpen
        node={nodes[ROOT]}
        nodes={nodes}
        selectedPath={selectedPath}
        onToggle={toggle}
        onSelectFolder={onSelectFolder}
      />
    </ul>
  );
}

function TreeRow({
  path, label, depth, forceOpen = false, node, nodes, selectedPath, onToggle, onSelectFolder,
}: {
  path: string;
  label: string;
  depth: number;
  /** The root is always open — the brief's own invariant, not a default
   *  someone could collapse away. No toggle control is rendered for it,
   *  UNLESS the root itself has errored (whole-branch review, Important I1)
   *  — see the render condition below for why. */
  forceOpen?: boolean;
  node: TreeNodeState | undefined;
  nodes: Record<string, TreeNodeState>;
  selectedPath: string;
  onToggle: (path: string) => void;
  onSelectFolder: (path: string) => void;
}) {
  const expanded = forceOpen || (node?.expanded ?? false);
  const isCurrent = path === selectedPath;
  const indent = depth * 14;
  const errored = node?.status === "error";
  const loadingNode = node?.status === "loading";
  return (
    <li>
      <div style={{ display: "flex", alignItems: "center", gap: 4, paddingLeft: indent }}>
        {/* Whole-branch review (Important, I1): this used to render only for
            `!forceOpen` — the root is always forceOpen, so a root-level read
            failure (the FIRST fetch this component ever makes, fired the
            instant Expand opens — the highest-probability error state here)
            hit the SAME "click ▼ above to retry" error row every other
            errored node gets, with no ▼ ever rendered anywhere for the root.
            toggle("") already retries correctly (it does not care about
            forceOpen) — the only fix is rendering the control for this one
            case: root PLUS errored. A non-errored root still renders no
            toggle — it is always open, and there is nothing to retry. */}
        {(!forceOpen || errored) && (
          <button
            type="button"
            // Review finding (Important, round 2): this used to keep the
            // "Collapse X" / "Expand X" name even on an errored node, even
            // though that click never collapses anything — toggle() (above)
            // re-runs loadNode for ANY "error" status regardless of
            // `expanded`. A screen-reader user told "Collapse plugins" who
            // clicks expecting a collapse and gets a refetch is actively
            // misdirected, not just under-described — so an errored node
            // gets its OWN accessible name naming what the click actually
            // does, instead of borrowing the collapse/expand pair's name.
            //
            // Whole-branch review (Minor, M1): the loading case had the same
            // problem one state over — "Collapse X" while a fetch is in
            // flight (expanded is set true the instant loadNode starts, well
            // before the fetch resolves) names an action the click cannot
            // perform (toggle()'s own `if (status === "loading") return`
            // guard makes it a no-op) without saying so, and the control
            // stayed enabled through it. Named for the loading state, and
            // disabled, same class as the error-state fix just above it.
            aria-label={errored ? `Retry ${label}` : loadingNode ? `Loading ${label}` : expanded ? `Collapse ${label}` : `Expand ${label}`}
            onClick={() => onToggle(path)}
            disabled={loadingNode}
            className="mono"
            style={{ flex: "none", width: 16, color: "var(--text-mute)", cursor: loadingNode ? "default" : "pointer", background: "none", border: "none", padding: 0 }}
          >
            {expanded ? "▼" : "▶"}
          </button>
        )}
        <button
          type="button"
          onClick={() => onSelectFolder(path)}
          aria-current={isCurrent ? "true" : undefined}
          className="mono"
          style={{
            color: isCurrent ? "var(--grass-bright)" : "var(--text)",
            fontWeight: isCurrent ? 600 : 400,
            cursor: "pointer",
            background: "none",
            border: "none",
            padding: "2px 0",
            textAlign: "left",
          }}
        >
          {label}
        </button>
      </div>
      {expanded && (
        <ul style={{ listStyle: "none", padding: 0, margin: 0 }}>
          {node?.status === "loading" && (
            <li style={{ paddingLeft: indent + 20, color: "var(--text-mute)" }}>Loading…</li>
          )}
          {/* "Could not read" and "No subfolders" are deliberately different
              sentences, not the same empty row with different wording bolted
              on — a folder that could not be read and a folder that genuinely
              has none must never look interchangeable. See the module
              comment and this project's file-delete incident (folderDeleteBody,
              lib/files.ts) for why: a partial/failed read printed as a count
              of zero is the same category of lie either place it happens. */}
          {node?.status === "error" && (
            // Review finding (Important, round 2): the retry affordance used
            // to be a hover-only `title` — invisible on touch, and a mouse
            // user has to already suspect the arrow does something unusual
            // before hovering to find out. This line was already visible at
            // zero extra width, so it carries the retry hint instead of a
            // tooltip. "▼" (not "▶") because an errored node's `expanded` is
            // always true here: the FIRST-ever click that reaches loadNode
            // (toggle()'s `!node` branch, above) sets `expanded: true` before
            // the fetch even starts, and every later click on an "error"
            // status re-runs loadNode without ever flipping `expanded` back
            // — there is no code path that leaves an errored node collapsed.
            <li style={{ paddingLeft: indent + 20, color: "var(--bad)" }}>
              Could not read this folder. Click ▼ above to retry.
            </li>
          )}
          {node?.status === "loaded" && node.children.length === 0 && (
            <li style={{ paddingLeft: indent + 20, color: "var(--text-mute)" }}>No subfolders</li>
          )}
          {node?.status === "loaded" && node.children.map(name => {
            const childPath = join(path, name);
            return (
              <TreeRow
                key={name}
                path={childPath}
                label={name}
                depth={depth + 1}
                node={nodes[childPath]}
                nodes={nodes}
                selectedPath={selectedPath}
                onToggle={onToggle}
                onSelectFolder={onSelectFolder}
              />
            );
          })}
        </ul>
      )}
    </li>
  );
}
