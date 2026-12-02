import type { ReactNode } from "react";

// Header for a section pane (mono title + optional sub-line + trailing slot).
// Used by ServerSections for the simple reused panes (Console/Files/Backups/
// Plugins) and directly by the rich panes that need a dynamic sub/end.
export function PaneHead({ title, sub, end }: { title: ReactNode; sub?: ReactNode; end?: ReactNode }) {
  return (
    <div className="pane-head">
      <h3>{title}</h3>
      {sub ? <span className="ph-sub">{sub}</span> : null}
      {end ? <span className="ph-end">{end}</span> : null}
    </div>
  );
}
