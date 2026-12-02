"use client";
import type { ReactNode } from "react";
import { GrassCube } from "@/components/ui";
import { rulesLabel, worldLabel } from "@/lib/craftSlots";
import type { Draft, Derived } from "@/lib/serverDraft";

// The crafting result slot: what you are about to create, its real estimate
// (planEstimate via derive) and the one reason it can't be crafted yet.
export function CraftResult({ draft, x, children }: { draft: Draft; x: Derived; children: ReactNode }) {
  // Render a leading "~" small — at VT323 44px it merges into the "$" (cockpit lesson).
  const approx = x.est.big.startsWith("~");
  return (
    <div className="craft-result">
      <div className="craft-result-head">
        <GrassCube size={30} />
        <div className="mono craft-result-host" data-ok={x.hostnameValid}>{x.hostnameValid ? x.summaryHostname : "Name your server"}</div>
      </div>
      <p className="mono craft-result-line">{x.engineLabel} · {x.ramGb} GB · {x.regionLabel}</p>
      {draft.mode !== "proxy" ? <p className="mono craft-result-line">{rulesLabel(draft.rules)} · {worldLabel(draft.world.levelType)}</p> : null}
      <div className="craft-result-price">
        {approx ? <span className="mono fs-md" style={{ color: "var(--text-dim)" }}>~</span> : null}
        <span className="craft-result-big">{approx ? x.est.big.slice(1) : x.est.big}</span>
        <span className="mono fs-sm" style={{ color: "var(--text-dim)" }}>{x.est.unit}</span>
      </div>
      <p className="mono craft-result-foot">{x.est.detail} · {x.est.foot}</p>
      {!x.atCapacity ? <p className="field-hint ok craft-result-slots" style={{ margin: 0 }}>{x.slots} {x.slots === 1 ? "slot" : "slots"} free at {x.ramGb} GB</p> : null}
      {/* Only the notice and the block reason are announced — a live region on
          the whole card would read out every hostname keystroke. Always
          rendered (a live region must exist before its content changes). */}
      <div className="craft-result-status" aria-live="polite">
        {draft.notice ? <p className="field-hint" style={{ margin: 0 }}>{draft.notice}</p> : null}
        {x.blockReason ? <p className="field-hint bad" style={{ margin: 0 }}>{x.blockReason}</p> : null}
      </div>
      {children}
    </div>
  );
}
