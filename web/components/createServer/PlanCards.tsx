import type { ReactNode } from "react";
import { IconClock, IconZap, IconGrassBlock } from "@/components/icons";

// The three billing plans, presented as the first, form-shaping decision in
// the two-pane create-server cockpit. Presentational only — the parent
// (CreateServerForm) owns `plan` state and all gating; this just renders the
// cards and calls back on pick. The Free card is rendered only when the
// parent has decided Free is actually offered (freeVisible), and its blurb
// carries the REAL operator-configured grant hours (never a hardcoded number).
type Plan = "metered" | "flat" | "free";

export type PlanMeta = { id: Plan; name: string; tag: string; icon: ReactNode; blurb: string };

export function planMeta(grantHours: number): PlanMeta[] {
  return [
    // Awake, not played: the meter bills every running minute, players or
    // not, the idle wait before sleep included (internal/billing/meter.go).
    { id: "metered", name: "Metered", tag: "PAY WHILE AWAKE", icon: <IconClock size={20} />, blurb: "Pay only for active GB-hours. Sleeps when empty, and sleeping is free." },
    // Billed per UTC day it runs (internal/billing/flat.go), not per month: a
    // day it stays stopped isn't charged. "Never sleeps" = exempt from idle
    // hibernation (internal/idle/monitor.go), not from a manual Stop.
    { id: "flat", name: "Flat 24/7", tag: "ALWAYS ON", icon: <IconZap size={20} />, blurb: "Always online, billed per UTC day it runs. Never sleeps." },
    { id: "free", name: "Free", tag: "GRANTED", icon: <IconGrassBlock size={20} />, blurb: `${grantHours} h/mo, then it sleeps until the 1st. Plugins, 2 GB.` },
  ];
}

function PlanCard({ p, active, onPick }: { p: PlanMeta; active: boolean; onPick: (id: Plan) => void }) {
  return (
    <button
      type="button"
      aria-pressed={active}
      onClick={() => onPick(p.id)}
      className="block"
      style={{
        textAlign: "left", padding: "16px 16px 18px", cursor: "pointer",
        display: "grid", gap: 8, position: "relative", font: "inherit",
        borderColor: active ? "var(--grass)" : "var(--line)",
        boxShadow: active ? "var(--pix), var(--glow)" : "var(--pix)",
        background: active ? "var(--surface-2)" : "var(--surface)",
      }}
    >
      {/* flexWrap so a narrow card drops the tag pill to its own line as a
          whole unit, and nowrap on name + tag so their text never breaks
          mid-word ("PAY / WHILE / AWAKE", "Flat / 24/7"). */}
      <span style={{ display: "flex", alignItems: "center", gap: 8, rowGap: 6, flexWrap: "wrap" }}>
        <span style={{ display: "inline-flex", color: active ? "var(--grass-bright)" : "var(--text-dim)" }}>{p.icon}</span>
        <span style={{ fontFamily: "var(--f-display)", fontSize: 24, lineHeight: 1, whiteSpace: "nowrap", color: active ? "var(--grass-bright)" : "var(--text)" }}>{p.name}</span>
        <span className="mono" style={{ marginLeft: "auto", fontSize: 10, letterSpacing: ".12em", whiteSpace: "nowrap", color: "var(--text-mute)", border: "1px solid var(--line)", padding: "2px 6px" }}>{p.tag}</span>
      </span>
      <span className="mono" style={{ fontSize: 12.5, color: "var(--text-dim)", lineHeight: 1.5 }}>{p.blurb}</span>
    </button>
  );
}

export function PlanCards({
  plan,
  onPick,
  grantHours,
  freeVisible,
}: {
  plan: Plan;
  onPick: (id: Plan) => void;
  grantHours: number;
  freeVisible: boolean;
}) {
  const list = planMeta(grantHours).filter((p) => p.id !== "free" || freeVisible);
  return (
    <div className="plan-cards">
      {list.map((p) => <PlanCard key={p.id} p={p} active={plan === p.id} onPick={onPick} />)}
    </div>
  );
}
