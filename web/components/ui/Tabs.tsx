"use client";
import { useState, type ReactNode } from "react";
import { Button } from "./Button";

export type Tab = { id: string; label: string; content: ReactNode };

// Client tabs over server-rendered sections. All panels STAY MOUNTED (hidden
// via CSS) so console history / unsaved file edits survive tab switches.
// The shrinking-tabset fallback guards against a tab disappearing across
// refreshes (e.g. Mods tab gone after a core change).
export function Tabs({ tabs }: { tabs: Tab[] }) {
  const [active, setActive] = useState(tabs[0]?.id);
  // The tab set can shrink across refreshes (e.g. Mods disappears after a core
  // change) — fall back to the first tab instead of rendering nothing active.
  const current = tabs.some(t => t.id === active) ? active : tabs[0]?.id;
  return (
    <div>
      <div role="tablist" className="tabbar mono">
        {tabs.map(t => (
          <Button
            key={t.id}
            role="tab"
            aria-selected={current === t.id}
            aria-controls={`tab-${t.id}`}
            variant={current === t.id ? "primary" : "default"}
            onClick={() => setActive(t.id)}
          >
            {t.label}
          </Button>
        ))}
      </div>
      {tabs.map(t => (
        <div key={t.id} id={`tab-${t.id}`} role="tabpanel" hidden={current !== t.id}>
          {t.content}
        </div>
      ))}
    </div>
  );
}
