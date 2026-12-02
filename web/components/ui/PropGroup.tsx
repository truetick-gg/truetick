"use client";
import type { ReactNode } from "react";
import { cx } from "./cx";

export function PropGroup({
  title,
  count,
  changed,
  children,
}: {
  title: string;
  count?: number;
  changed?: boolean;
  children: ReactNode;
}) {
  return (
    <details className="pgroup" open={changed || undefined}>
      <summary>
        {changed && <span className="gdot" />}
        {title}
        {count !== undefined && <span className="cnt">{count}</span>}
        <span className="pm">+</span>
      </summary>
      <div className="pbody">{children}</div>
    </details>
  );
}

export function PropRow({
  label,
  sub,
  danger,
  changed,
  onReset,
  hint,
  children,
}: {
  label: string;
  sub?: string;
  danger?: boolean;
  changed?: boolean;
  onReset?: () => void;
  /** Optional explanatory line rendered BELOW the label/control line, still
   * inside this row's own `.prow` box (so it sits above THIS row's
   * border-bottom, not the next row's — see the CSS comment on `.prow >
   * .field-hint` for the bug this closes). Pass an element carrying its own
   * class (e.g. `field-hint`) for styling. */
  hint?: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="prow">
      <div className="pk">
        {/* One flex child, not three. `.pk` is display:flex and `.pk small` is
            display:block (app/styles/components.css) — that pair stacks the
            description under the label only while the two live inside a SINGLE
            flex item, which is how the design handoff's own markup had it
            (design_handoff_panel_redesign_v2/prototype/app.jsx wraps exactly
            these three in a <span>). Hoisted into `.pk` directly they became
            flex SIBLINGS laid out in a row, each shrinkable, so a long
            description squeezed the label's item: "Log player IPs" wrapped to
            three lines next to its one-line description (reported from the
            panel 2026-08-16). Pinned by test/ui/prop-row.test.tsx — jsdom does
            no layout, so that test pins the structure, not the wrap. */}
        <span>
          {label}
          {danger && <> <span className="danger-flag">DANGER</span></>}
          {sub && <small>{sub}</small>}
        </span>
      </div>
      <div className="pctl">
        {children}
        {changed && <span className="changed-dot" />}
        {changed && (
          <button type="button" className="reset" onClick={onReset}>
            reset
          </button>
        )}
      </div>
      {hint}
    </div>
  );
}
