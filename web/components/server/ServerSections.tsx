"use client";
import { useEffect, useState, type ReactNode } from "react";
import { Rail, RailItem, RailGroup, PaneHead, HelpLink } from "@/components/ui";
import { HELP_BY_SECTION } from "@/lib/helpMap";

// Canonical list of section ids the server page can render, in rail order.
// Single source of truth for the `ServerSection.id` type below AND for
// help-map.test.ts's completeness check — before this array existed, both
// page.tsx's literal `id:` values and the test's own SECTION_IDS list were
// separately hand-maintained copies, so a 13th section (or a renamed id)
// could go completely unmapped without either side catching it: `id` was a
// bare `string`, so page.tsx compiled regardless, and a hand-copied test
// list just silently omits an id it was never told about — it can't fail
// in the one direction it exists for. Typing `id` against this tuple below
// makes page.tsx fail to compile on any id this array doesn't list; the
// test importing this same array (instead of retyping it) makes it fail at
// runtime the moment the array grows without a matching HELP_BY_SECTION
// entry. See helpMap.ts's `Record<SectionId, string>` for the compile-time
// half of the same guarantee.
export const SECTION_IDS = [
  "console", "files", "worlds", "players", "mods",
  "backups", "schedules", "database",
  "network", "settings", "discord", "audit",
] as const;

export type SectionId = typeof SECTION_IDS[number];

export type ServerSection = {
  id: SectionId;
  /** Group label — items sharing a group are listed under one RailGroup header. */
  group: string;
  label: string;
  icon?: ReactNode;
  /** Trailing rail badge (e.g. a live `.rb-dot` or a `.rb-count`). */
  end?: ReactNode;
  /** When set, ServerSections renders a `.pane-head` above the content. Rich panes
   *  that render their own PaneHead (dynamic sub/end) leave this undefined. */
  title?: string;
  sub?: string;
  content: ReactNode;
};

// Grouped vertical rail + content pane — the redesigned replacement for the
// server-detail <Tabs>. Like Tabs, every pane STAYS MOUNTED (hidden via the
// `hidden` attribute) so Console live logs / unsaved file edits survive switches.
// The shrinking-set fallback guards against a section disappearing across
// refreshes (e.g. Plugins gone after a core change).
export function ServerSections({ sections, above, hideAboveFor = [] }: {
  sections: ServerSection[];
  /** Rendered above the rail — on the server page, the metric strip and tick
   *  history. Kept MOUNTED and merely `hidden` on the sections that don't want
   *  it, for exactly the reason the panes below are: unmounting throws away
   *  live state, and the strip is a server-rendered subtree the page would have
   *  to re-render to get back. */
  above?: ReactNode;
  /** Sections that are read and typed into rather than watched. The strip above
   *  them cost ~470px on every visit (ADR-0072) and told the reader nothing
   *  they came to that pane for. */
  hideAboveFor?: readonly SectionId[];
}) {
  const [active, setActive] = useState(sections[0]?.id);
  const current = sections.some((s) => s.id === active) ? active : sections[0]?.id;

  // `#section-<id>` selects the section. Without this the anchor pointed at a
  // pane wrapper carrying `hidden`, so ServerSpecLine's "change" link scrolled
  // to nothing and looked broken (QA: "what does the change button do?"). The
  // rail owns which pane is visible, so the hash has to reach that state — the
  // browser cannot reveal a `hidden` element on its own.
  const ids = sections.map((s) => s.id).join(",");
  useEffect(() => {
    const apply = () => {
      const id = window.location.hash.replace(/^#section-/, "");
      if (id && ids.split(",").includes(id)) setActive(id as SectionId);
    };
    apply();
    window.addEventListener("hashchange", apply);
    return () => window.removeEventListener("hashchange", apply);
  }, [ids]);

  const railItems: ReactNode[] = [];
  let lastGroup: string | undefined;
  for (const s of sections) {
    if (s.group !== lastGroup) {
      railItems.push(<RailGroup key={`g-${s.group}`}>{s.group}</RailGroup>);
      lastGroup = s.group;
    }
    railItems.push(
      <RailItem
        key={s.id}
        active={current === s.id}
        icon={s.icon}
        end={s.end}
        onClick={() => setActive(s.id)}
      >
        {s.label}
      </RailItem>,
    );
  }

  return (
    <>
      {above !== undefined && (
        <div className="rail-above" hidden={current !== undefined && hideAboveFor.includes(current)}>
          {above}
        </div>
      )}
      <div className="block rail-layout rail-sticky">
        <Rail>{railItems}</Rail>
        <div className="rail-pane">
        {sections.map((s) => (
          <div key={s.id} id={`section-${s.id}`} className="pane-wrap" role="tabpanel" hidden={current !== s.id}>
            {/* Pinned to the pane's top-right corner (see .pane-wrap /
             *  .pane-help-row in components.css), not a row of its own and
             *  not routed through PaneHead's `end` slot: six sections set
             *  `title` and get PaneHead as this div's next sibling, but the
             *  other six render their own PaneHead (sometimes nested, e.g.
             *  Worlds' maxWidth wrapper) inside `content`, where this isn't a
             *  sibling at all. Absolute positioning against .pane-wrap (this
             *  div, which also carries `hidden`) is the one thing that holds
             *  for both shapes without ServerSections knowing anything about
             *  a pane's internals — and staying inside the `hidden` element
             *  means an inactive pane's chip is exactly as invisible and
             *  unclickable as the rest of its content.
             *  Unconditional and derived from `s.id` through HELP_BY_SECTION
             *  (a total Record<SectionId, string>) rather than a per-section
             *  prop page.tsx had to remember to set: a hand-wired `helpSlug`
             *  field used to let a 13th section compile, pass every test, and
             *  still render no "?" if the one-line wiring was forgotten. There
             *  is nothing left to forget — every SectionId maps to a slug by
             *  construction, so every pane gets the link. */}
            <div className="pane-help-row">
              <HelpLink slug={HELP_BY_SECTION[s.id]} sectionId={s.id} />
            </div>
            {s.title ? <PaneHead title={s.title} sub={s.sub} /> : null}
            {s.content}
          </div>
          ))}
        </div>
      </div>
    </>
  );
}
