"use client";
import type { SlotId } from "@/lib/serverDraft";
import type { SlotRow, SlotView } from "@/lib/craftSlots";

const ROWS: SlotRow[] = ["Game", "Community", "Hosting"];

// 3×3 crafting grid. Each slot is a real button (keyboard + aria-expanded);
// the value span is keyed by its text so a new item replays the pop animation.
export function CraftingGrid({ slots, open, onToggle }: { slots: SlotView[]; open: SlotId | null; onToggle: (id: SlotId) => void }) {
  return (
    <div className="craft-grid">
      {ROWS.map(row => (
        <div key={row} className="craft-row">
          <span className="craft-row-label">{row}</span>
          {slots.filter(s => s.row === row).map(s => (
            <button
              key={s.id}
              type="button"
              className={`craft-slot is-${s.state}${open === s.id ? " is-open" : ""}`}
              aria-expanded={open === s.id}
              aria-controls="craft-panel"
              aria-label={`${s.caption}: ${s.value}${s.state === "locked" ? " (locked)" : s.state === "need" ? " (needed)" : ""}`}
              onClick={() => onToggle(s.id)}
            >
              <span key={s.value} className="craft-slot-value">{s.value}</span>
              <span className="craft-slot-caption">{s.caption}</span>
            </button>
          ))}
        </div>
      ))}
    </div>
  );
}
