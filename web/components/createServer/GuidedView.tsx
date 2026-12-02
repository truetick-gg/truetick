"use client";
import { useState, type ReactNode } from "react";
import { IconChevronRight } from "@/components/icons";
import { slotViews } from "@/lib/craftSlots";
import type { Draft, DraftAction, Derived, ModpackSel, SlotId } from "@/lib/serverDraft";
import { RecipeBook } from "@/components/createServer/RecipeBook";
import { CraftingGrid } from "@/components/createServer/CraftingGrid";
import { SlotPanel } from "@/components/createServer/SlotPanel";
import { CraftResult } from "@/components/createServer/CraftResult";

export type GuidedViewProps = {
  draft: Draft;
  x: Derived;
  dispatch: (a: DraftAction) => void;
  cfEnabled: boolean;
  vopts: string[];
  ramOpts: number[];
  grantHours?: number | null;
  discountBps: number;
  initialModpack?: { slug: string; platform: string };
  onModpackSelect: (sel: ModpackSel | null) => void;
  footer: ReactNode;
};

// Guided create mode: recipe book + 3×3 crafting table + result
// (spec docs/superpowers/specs/2026-09-22-create-server-guided-builder-design.md §5).
export function GuidedView(props: GuidedViewProps) {
  const { draft, x, dispatch, footer } = props;
  // A modpack deep-link lands with the version slot (the pack picker) open.
  const [open, setOpen] = useState<SlotId | null>(() => (draft.mode === "modpack" && !draft.modpack ? "version" : null));
  return (
    <div className="craft">
      <RecipeBook active={draft.recipe} onPick={id => { dispatch({ type: "recipe", id }); if (id === "modpack") setOpen("version"); }} />
      <div className="craft-bench">
        <div style={{ minWidth: 0 }}>
          <CraftingGrid slots={slotViews(draft, x)} open={open} onToggle={id => setOpen(o => (o === id ? null : id))} />
          {open ? <SlotPanel slot={open} {...props} /> : null}
        </div>
        <div className="craft-arrow" aria-hidden="true"><IconChevronRight size={24} /></div>
        <CraftResult draft={draft} x={x}>{footer}</CraftResult>
      </div>
    </div>
  );
}
