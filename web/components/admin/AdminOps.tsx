"use client";
import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import {
  adminPowerAction,
  adminResizeRamAction,
  adminSetPlanAction,
  adminSetVersionAction,
} from "@/app/actions";
import { Button, useConfirm } from "@/components/ui";
import { IconPlay, IconPause, IconReload, IconSliders, IconAlert } from "@/components/icons";
import { ALL_TYPES } from "@/lib/minecraft";
import type { AdminServer } from "@/lib/api";

// 2048..57344 MB in 2048 steps — up to a whole node, the API's hard ceiling
// (maxServerRamMB) and what AdminMaxRamForm can raise an account to.
const RAM_OPTIONS = Array.from({ length: 28 }, (_, i) => (i + 1) * 2048);

function ErrorLine({ msg }: { msg: string }) {
  if (!msg) return null;
  return (
    <p role="alert" className="mono fs-sm" style={{ color: "var(--bad)", margin: "6px 0 0"}}>
      {msg}
    </p>
  );
}

// Admin operations console (admin-ops, slice 3, Task 8): power/resize/plan/
// version overrides on a single server, from the admin forensics detail page.
// Mirrors the owner-facing ServerControls/VersionChange/PlanSwitch UX
// (confirm-gated mutations, honest backend refusal text surfaced verbatim —
// see app/actions.ts adminResizeRamAction et al.) but drives the admin-only
// actions from Task 7, which are scoped to the ADMIN's own session account
// rather than the server owner's. `server` must stay plain serializable data
// (AdminServer, as returned by adminGetServer) — no function props across the
// RSC boundary (slice-2 lesson).
export function AdminOps({ server }: { server: AdminServer }) {
  const s = server.server;
  const router = useRouter();
  const confirm = useConfirm();

  // --- Power ---
  const [powerPending, startPower] = useTransition();
  const [powerMsg, setPowerMsg] = useState("");
  const running = s.state === "running";
  // Stop is also allowed while "starting", same as owner ServerControls: a
  // stuck start must be escapable from the admin console too.
  const canStop = running || s.state === "starting";

  function playerBody(verb: string): string {
    if (server.live && server.players > 0) {
      return `${server.players} player${server.players === 1 ? "" : "s"} online will be ${verb}.`;
    }
    return "The server will go offline.";
  }

  function runPower(action: "start" | "stop" | "restart") {
    startPower(async () => {
      const r = await adminPowerAction(s.id, action);
      setPowerMsg(r.error ?? "");
      if (!r.error) router.refresh();
    });
  }

  async function handleStop() {
    const ok = await confirm({
      tone: "danger",
      icon: <IconPause size={16} />,
      title: "Stop server?",
      body: playerBody("disconnected"),
      confirmLabel: "Stop server",
      busyLabel: "Stopping…",
    });
    if (ok) runPower("stop");
  }

  async function handleRestart() {
    const ok = await confirm({
      tone: "default",
      icon: <IconReload size={16} />,
      title: "Restart server?",
      body:
        server.live && server.players > 0
          ? `${server.players} player${server.players === 1 ? "" : "s"} online will briefly disconnect while it restarts.`
          : "The server will restart.",
      confirmLabel: "Restart",
      busyLabel: "Restarting…",
    });
    if (ok) runPower("restart");
  }

  // --- Resize RAM ---
  const isFree = s.plan === "free";
  const ramOptions = s.ramMb && !RAM_OPTIONS.includes(s.ramMb) ? [s.ramMb, ...RAM_OPTIONS] : RAM_OPTIONS;
  const [ram, setRam] = useState(s.ramMb ?? 2048);
  const [ramPending, startRam] = useTransition();
  const [ramMsg, setRamMsg] = useState("");
  const ramUnchanged = ram === (s.ramMb ?? 0);

  async function handleResize() {
    const ok = await confirm({
      tone: "default",
      icon: <IconSliders size={16} />,
      title: "Resize RAM?",
      body: "Players will be disconnected if the server is running.",
      confirmLabel: "Resize",
      busyLabel: "Resizing…",
    });
    if (!ok) return;
    startRam(async () => {
      const r = await adminResizeRamAction(s.id, ram);
      setRamMsg(r.error ?? "");
      if (!r.error) router.refresh();
    });
  }

  // --- Plan ---
  const planOptions = s.plan && !["metered", "flat"].includes(s.plan) ? [s.plan, "metered", "flat"] : ["metered", "flat"];
  const [plan, setPlan] = useState(s.plan ?? "metered");
  const [planPending, startPlan] = useTransition();
  const [planMsg, setPlanMsg] = useState("");
  const planUnchanged = plan === (s.plan ?? "metered");

  async function handlePlan() {
    const ok = await confirm({
      tone: "default",
      icon: <IconSliders size={16} />,
      title: "Change plan?",
      body: `Move this server from ${s.plan ?? "metered"} to ${plan}. Takes effect immediately.`,
      confirmLabel: "Change plan",
      busyLabel: "Changing…",
    });
    if (!ok) return;
    startPlan(async () => {
      const r = await adminSetPlanAction(s.id, plan);
      setPlanMsg(r.error ?? "");
      if (!r.error) router.refresh();
    });
  }

  // --- Version ---
  const currentType = s.type ?? "PAPER";
  const [type, setType] = useState(currentType);
  const [version, setVersion] = useState(s.version ?? "");
  const [verPending, startVer] = useTransition();
  const [verMsg, setVerMsg] = useState("");
  const [verOk, setVerOk] = useState("");
  const versionUnchanged = type === currentType && version === (s.version ?? "");
  // The current value may be off the static list (modpacks, admin edits) —
  // keep it selectable instead of silently snapping to something else
  // (mirrors VersionChange's same accommodation). Compare against the same
  // fallback used for currentType/initial state so a missing s.type doesn't
  // get compared against "" and spuriously "off-list" prepend a duplicate
  // PAPER entry alongside ALL_TYPES' own PAPER.
  const types = ALL_TYPES.some(([v]) => v === currentType)
    ? ALL_TYPES
    : ([[currentType, currentType], ...ALL_TYPES] as [string, string][]);

  async function handleVersion() {
    const ok = await confirm({
      tone: "default",
      icon: <IconAlert size={16} />,
      title: "Change version?",
      body: "A backup snapshot is taken first. Applies on the server's next start.",
      confirmLabel: "Change version",
      busyLabel: "Changing…",
    });
    if (!ok) return;
    startVer(async () => {
      const r = await adminSetVersionAction(s.id, type, version);
      setVerMsg(r.error ?? "");
      // A large server's snapshot outlasts the request: the change goes on,
      // and the server's activity log will say how it ended.
      setVerOk(r.pending ? "Version change started — the server's files are saved first; its activity log shows how it ended." : "");
      if (!r.error) router.refresh();
    });
  }

  return (
    <div style={{ display: "grid", gap: 24 }}>
      <section>
        <h3 className="mono fs-sm" style={{ color: "var(--text-mute)", margin: "0 0 8px" }}>
          Power
        </h3>
        <div style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
          {canStop ? (
            <>
              <Button disabled={powerPending} busy={powerPending} busyLabel="Stopping…" onClick={handleStop}>
                <IconPause size={15} /> Stop
              </Button>
              <Button disabled={powerPending || !running} busy={powerPending} busyLabel="Restarting…" onClick={handleRestart}>
                <IconReload size={15} /> Restart
              </Button>
            </>
          ) : (
            <Button variant="primary" disabled={powerPending} busy={powerPending} busyLabel="Starting…" onClick={() => runPower("start")}>
              <IconPlay size={15} /> Start
            </Button>
          )}
        </div>
        <ErrorLine msg={powerMsg} />
      </section>

      <section>
        <h3 className="mono fs-sm" style={{ color: "var(--text-mute)", margin: "0 0 8px" }}>
          Resize RAM
        </h3>
        <p className="mono fs-xs" style={{ color: "var(--text-mute)", margin: "0 0 8px" }}>
          Current: {s.ramMb ?? "?"} MB
        </p>
        <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
          <select
            className="field"
            value={ram}
            disabled={ramPending || isFree}
            title={isFree ? "free servers are fixed at 2048 MB" : ""}
            onChange={(e) => setRam(Number(e.target.value))}
            aria-label="RAM (MB)"
          >
            {ramOptions.map((v) => (
              <option key={v} value={v}>
                {v} MB
              </option>
            ))}
          </select>
          <Button
            disabled={ramPending || isFree || ramUnchanged}
            busy={ramPending}
            busyLabel="Resizing…"
            title={isFree ? "free servers are fixed at 2048 MB" : ""}
            onClick={handleResize}
          >
            Apply
          </Button>
        </div>
        <ErrorLine msg={ramMsg} />
      </section>

      <section>
        <h3 className="mono fs-sm" style={{ color: "var(--text-mute)", margin: "0 0 8px" }}>
          Plan
        </h3>
        <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
          <select className="field" value={plan} disabled={planPending} onChange={(e) => setPlan(e.target.value)} aria-label="Plan">
            {planOptions.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))}
          </select>
          <Button disabled={planPending || planUnchanged} busy={planPending} busyLabel="Changing…" onClick={handlePlan}>
            Apply
          </Button>
        </div>
        <ErrorLine msg={planMsg} />
      </section>

      <section>
        <h3 className="mono fs-sm" style={{ color: "var(--text-mute)", margin: "0 0 8px" }}>
          Version
        </h3>
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <select className="field" value={type} disabled={verPending} onChange={(e) => setType(e.target.value)} aria-label="Core">
            {types.map(([v, label]) => (
              <option key={v} value={v}>
                {label}
              </option>
            ))}
          </select>
          <input
            className="field"
            style={{ width: 140 }}
            value={version}
            disabled={verPending}
            onChange={(e) => setVersion(e.target.value)}
            placeholder="e.g. 1.21.1"
            aria-label="Version"
          />
          <Button disabled={verPending || versionUnchanged} busy={verPending} busyLabel="Changing…" onClick={handleVersion}>
            Apply
          </Button>
        </div>
        <ErrorLine msg={verMsg} />
        {verOk && <p role="status" className="mono fs-sm" style={{ color: "var(--good)", margin: "6px 0 0" }}>{verOk}</p>}
      </section>
    </div>
  );
}
