"use client";
import { useState, useTransition } from "react";
import { setServerPlanAction, getPlanPriceAction } from "@/app/actions";
import { Button, useConfirm } from "@/components/ui";
import { IconSliders } from "./icons";
import { PLAN_LABEL, PLAN_PRICE_WAIT_MS, planSwitchConsequences, isPlanSwitchCaveat, type Plan, type PlanPrice } from "@/lib/plan";

const LABEL = PLAN_LABEL;

// The price comes from the API's resize quote, and a quote asks the server's
// node for capacity. Two bounds keep a node that doesn't answer from holding
// the switch: after PLAN_PRICE_WAIT_MS the dialog opens without a number and
// says the price couldn't be loaded, and getPlanPriceAction bounds the quote
// itself below that (PLAN_PRICE_QUOTE_TIMEOUT_MS) — this race alone would not
// do it, since Next runs a tab's server actions one at a time and the
// confirmed switch waits for the price action to return (lib/plan.ts).

/**
 * The quoted price, or null when the action refused, threw, or didn't answer
 * within `ms` — the dialog then states the rule without a number rather than
 * wait or guess. Exported for tests.
 */
export async function priceWithin(p: Promise<{ price?: PlanPrice; error?: string }>, ms: number): Promise<PlanPrice | null> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    const r = await Promise.race([
      p,
      new Promise<null>((resolve) => {
        timer = setTimeout(() => resolve(null), ms);
      }),
    ]);
    return r?.price ?? null;
  } catch {
    return null;
  } finally {
    if (timer !== undefined) clearTimeout(timer);
  }
}

export function PlanSwitch({ id, plan, running }: { id: string; plan: string; running: boolean }) {
  const [pending, start] = useTransition();
  const [pricing, setPricing] = useState(false);
  const [msg, setMsg] = useState("");
  const confirm = useConfirm();

  async function switchTo(target: "metered" | "flat") {
    setPricing(true);
    // The action call sits inside the promise so a synchronous throw lands in
    // priceWithin's catch like any other failure.
    const price = await priceWithin(Promise.resolve().then(() => getPlanPriceAction(id)), PLAN_PRICE_WAIT_MS);
    setPricing(false);
    // SetServerPlan writes the plan the moment it's confirmed (internal/api/
    // service.go), so the dialog says "now" — it used to say "at the next
    // billing cycle", which no code path does. What the switch doesn't refund,
    // and a missing price, go under a warn mark, not the plan terms' check.
    const lines = planSwitchConsequences(plan, target, price);
    const ok = await confirm({
      tone: "default",
      icon: <IconSliders size={16} />,
      title: "Switch plan?",
      body: `Move this server from ${LABEL[plan as Plan] ?? LABEL.metered} to ${LABEL[target]}? Takes effect now.`,
      consequences: lines.filter((l) => !isPlanSwitchCaveat(l)),
      caveats: lines.filter(isPlanSwitchCaveat),
      confirmLabel: "Switch plan",
    });
    if (!ok) return;
    start(async () => {
      const r = await setServerPlanAction(id, target);
      setMsg(r.error ?? "");
    });
  }

  const busy = pending || pricing;
  const busyLabel = pricing ? "Checking price…" : "Switching…";

  // Free has no single "opposite" plan to toggle to (the old binary
  // `plan === "flat" ? "metered" : "flat"` rendered "Switch plan (from
  // undefined)" for free and silently defaulted the target to flat) — offer
  // both real upgrade targets explicitly instead of guessing one. Neither
  // label carries a price claim: the dialog quotes this server's price. (The
  // metered one used to say "pay per played hour", but the meter bills every
  // minute a server is awake, players or not.)
  if (plan === "free") {
    return (
      <>
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
          <Button
            disabled={busy || running}
            busy={busy}
            busyLabel={busyLabel}
            title={running ? "Stop the server first" : ""}
            onClick={() => switchTo("metered")}
          >
            <IconSliders size={15} /> Switch to Metered
          </Button>
          <Button
            disabled={busy || running}
            busy={busy}
            busyLabel={busyLabel}
            title={running ? "Stop the server first" : ""}
            onClick={() => switchTo("flat")}
          >
            <IconSliders size={15} /> Switch to Flat 24/7
          </Button>
        </div>
        {msg && <p style={{ color: "var(--bad)", margin: 0}} className="mono fs-sm">{msg}</p>}
      </>
    );
  }

  const target: "metered" | "flat" = plan === "flat" ? "metered" : "flat";
  return (
    <>
      <Button
        disabled={busy || running}
        busy={busy}
        busyLabel={busyLabel}
        title={running ? "Stop the server first" : ""}
        onClick={() => switchTo(target)}
      >
        <IconSliders size={15} /> Switch plan
      </Button>
      {msg && <p style={{ color: "var(--bad)", margin: 0}} className="mono fs-sm">{msg}</p>}
    </>
  );
}
