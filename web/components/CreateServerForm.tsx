"use client";
import { useActionState, useCallback, useEffect, useReducer, useState, useTransition } from "react";
import { createServerAction, joinFreeWaitlistAction, waitlistStatusAction } from "@/app/actions";
import type { Capacity } from "@/lib/capacity";
import type { Region, WaitlistStatus } from "@/lib/api";
import { versionOptions } from "@/lib/minecraft";
import { validHostname, meteredEstimate, flatEstimate, freeEstimate, RAM_MAX, ramOptions } from "@/lib/createServer";
import { draftReducer, initialDraft, derive, classicFooterReason, type ModpackSel } from "@/lib/serverDraft";
import { SummaryPanel } from "@/components/createServer/SummaryPanel";
import { ClassicView } from "@/components/createServer/ClassicView";
import { CreateFooter } from "@/components/createServer/CreateFooter";
import { DraftHiddenInputs } from "@/components/createServer/DraftHiddenInputs";
import { GuidedView } from "@/components/createServer/GuidedView";
import { ModeSwitch, useCreateMode } from "@/components/createServer/ModeSwitch";

// Re-export so callers can import from either the component module or lib/
export { validHostname, meteredEstimate, flatEstimate, freeEstimate };

const PLAN_NAMES = { metered: "Metered", flat: "Flat 24/7", free: "Free" } as const;

// Create-server container: owns the shared draft (lib/serverDraft), the
// create action and the free-waitlist side-flow; renders a view over the
// draft. Spec docs/superpowers/specs/2026-09-22-create-server-guided-builder-design.md.
export function CreateServerForm({
  cap,
  cfEnabled,
  domain,
  count = 0,
  accountCap = 0,
  regions = [],
  versions,
  latest,
  maxRamMb,
  initialModpack,
  initialPlan,
  grantHours,
  discountBps,
}: {
  cap: Capacity;
  cfEnabled: boolean;
  domain?: string;
  count?: number;
  accountCap?: number;
  regions?: Region[];
  versions?: string[];
  latest?: string;
  maxRamMb?: number;
  // Deep-link prefill from marketing modpack pages (?modpack=<slug>&platform=…) —
  // starts in modpack mode with the picker's search pre-seeded; never auto-submits.
  initialModpack?: { slug: string; platform: string };
  // ?plan=free (a /free visitor's signup) or ?plan=flat (the landing
  // calculator's "Start with flat"). Free needs grantHours known (the Free card
  // isn't rendered otherwise); initialDraft adds the other half of that
  // condition — a region with a free pool. Flat has no such gate.
  initialPlan?: "free" | "flat";
  // Real operator-configured free-tier monthly grant, in hours. null/undefined
  // = the usage fetch failed: fail-soft, the Free option is not rendered.
  grantHours?: number | null;
  // Account's EFFECTIVE partner discount in basis points (ADR-0076); only
  // shapes the estimate text.
  discountBps?: number;
}) {
  const opts = ramOptions(maxRamMb ?? RAM_MAX);
  const ramMax = opts[opts.length - 1];
  // Version dropdown: live Mojang list (LATEST pinned first), or the static
  // fallback; default to the newest release, not the LATEST sentinel.
  const vopts = versionOptions(versions);
  const defaultVersion = (latest && vopts.includes(latest)) ? latest : (vopts[1] ?? vopts[0]);

  const [draft, dispatch] = useReducer(draftReducer, undefined, () =>
    initialDraft({ regions, ramMax, defaultVersion, initialModpack: !!initialModpack, initialPlan: initialPlan === "free" && grantHours == null ? undefined : initialPlan }));
  const [createMode, setCreateMode] = useCreateMode();
  const [err, action, pending] = useActionState(createServerAction, "");

  // errFreePoolFull is the one free-create rejection that offers an action.
  // Matched on a short, stable substring of createServerAction's copy (known
  // fragile FE↔BE coupling, free-tier spec §16).
  const poolFull = err.toLowerCase().includes("free pool is full");
  const [waitlist, setWaitlist] = useState<WaitlistStatus | null>(null);
  const [waitlistErr, setWaitlistErr] = useState("");
  const [joining, startJoining] = useTransition();
  // The region that was actually pool-full at submit time — captured once, not
  // the live picker value (a later reselect must not retarget the join).
  const [poolFullRegion, setPoolFullRegion] = useState<string | null>(null);

  // Check waitlist status on mount (FIX 1.3, free-funnel review) so a signup
  // that auto-joined sees confirmation; never fabricates a position.
  useEffect(() => {
    let cancelled = false;
    waitlistStatusAction().then(r => {
      if (cancelled) return;
      if (!("error" in r)) setWaitlist(r);
    });
    return () => { cancelled = true; };
  }, []);

  // Fallback re-check when the pool-full error appears before the mount fetch landed.
  useEffect(() => {
    if (!poolFull || waitlist !== null) return;
    let cancelled = false;
    waitlistStatusAction().then(r => {
      if (cancelled) return;
      if (!("error" in r)) setWaitlist(r);
    });
    return () => { cancelled = true; };
  }, [poolFull, waitlist]);

  useEffect(() => {
    if (poolFull && poolFullRegion === null) setPoolFullRegion(draft.region);
  }, [poolFull, poolFullRegion, draft.region]);

  function joinWaitlist() {
    setWaitlistErr("");
    const targetRegion = poolFullRegion ?? draft.region;
    startJoining(async () => {
      const r = await joinFreeWaitlistAction(targetRegion);
      if (r.error) { setWaitlistErr(r.error); return; }
      const status = await waitlistStatusAction();
      if ("error" in status) { setWaitlistErr(status.error); return; }
      setWaitlist(status);
    });
  }

  // Prefer the RPC's own region; fall back to the captured pool-full region —
  // never blank.
  const waitlistRegionCode = waitlist?.region || poolFullRegion || "";
  const waitlistRegionLabel = regions.find(r => r.region === waitlistRegionCode)?.label ?? waitlistRegionCode;

  const x = derive(draft, { cap, regions, accountCap, count, grantHours, discountBps: discountBps ?? 0, domain });
  const onModpackSelect = useCallback((sel: ModpackSel | null) => dispatch({ type: "modpack", sel }), []);

  const footer = (submitLabel: string, busyLabel: string, gateNotice: boolean, blockReason?: string) => (
    <CreateFooter
      err={err}
      poolFull={poolFull}
      waitlist={waitlist}
      waitlistErr={waitlistErr}
      waitlistRegionLabel={waitlistRegionLabel}
      joining={joining}
      onJoinWaitlist={joinWaitlist}
      gateNotice={gateNotice}
      regionLabel={x.regionLabel}
      accountCap={accountCap}
      count={count}
      atAccountCap={x.atAccountCap}
      canCreate={x.canCreate && !pending}
      pending={pending}
      submitLabel={submitLabel}
      busyLabel={busyLabel}
      blockReason={blockReason}
    />
  );

  return (
    <form action={action}>
      <div className="create-head"><ModeSwitch mode={createMode} onChange={setCreateMode} /></div>
      <DraftHiddenInputs draft={draft} />
      {createMode === "guided" ? (
        <GuidedView
          draft={draft}
          x={x}
          dispatch={dispatch}
          cfEnabled={cfEnabled}
          vopts={vopts}
          ramOpts={opts}
          grantHours={grantHours}
          discountBps={discountBps ?? 0}
          initialModpack={initialModpack}
          onModpackSelect={onModpackSelect}
          footer={footer("Craft server", "Crafting…", false)}
        />
      ) : (
        <div className="create-cockpit">
          <ClassicView
            draft={draft}
            x={x}
            dispatch={dispatch}
            cfEnabled={cfEnabled}
            vopts={vopts}
            ramMax={ramMax}
            grantHours={grantHours}
            initialModpack={initialModpack}
            onModpackSelect={onModpackSelect}
          />
          <div className="cockpit-aside" style={{ display: "grid", gap: 14, minWidth: 0 }}>
            <div className="mono fs-2xs" style={{ letterSpacing: ".14em", textTransform: "uppercase", color: "var(--text-mute)" }}>Your server</div>
            <SummaryPanel
              hostname={x.summaryHostname}
              hostnameValid={x.hostnameValid}
              planName={PLAN_NAMES[draft.plan]}
              typeLabel={x.typeLabel}
              engineLabel={x.engineLabel}
              regionLabel={x.regionLabel}
              ramGb={x.ramGb}
              est={x.est}
            />
            {footer("Create server", "Creating…", x.atCapacity, classicFooterReason(x, draft))}
          </div>
        </div>
      )}
    </form>
  );
}
