"use client";
import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { startServerAction, stopServerAction, restartServerAction } from "@/app/actions";
import { Button, useConfirm } from "@/components/ui";
import { IconPlay, IconPause, IconReload } from "./icons";

// startHint explains why Start is disabled (e.g. "At capacity…" vs "Top up to
// start") so the reason — node capacity vs empty wallet (ADR-0020) — is visible.
// It rides the Start button's `title` here; the VISIBLE copy is rendered by
// ServerBar as a row of its own. It used to be a <p> inside this flex cluster,
// which in the compact bar wrapped the whole row and pushed Stop/Restart onto a
// second line — and, because the old condition was only `!canStart && !running`,
// it also claimed "At capacity" over a server that was merely `starting`.
export function ServerControls({
  id,
  state,
  canStart,
  startHint = "At capacity — we don't oversell. Try again shortly.",
  playerCount,
}: {
  id: string;
  state: string;
  canStart: boolean;
  startHint?: string;
  /** Live player count from metrics — used to make Stop/Restart body honest. */
  playerCount?: number;
}) {
  const [pending, start] = useTransition();
  const [msg, setMsg] = useState("");
  const router = useRouter();
  const confirm = useConfirm();
  const running = state === "running";
  // Stop is also allowed while "starting": a stuck start must be escapable from the UI.
  const canStop = running || state === "starting";
  // Stop is now async (submit returns immediately with `stopping`; LivePoller
  // drives it to `hibernated`). Intercept before the canStop/Start branches so
  // this window never shows an active Start button (which would 400).
  const stopping = state === "stopping";

  // Start now returns immediately with state `starting` (the boot continues in the
  // background), so refresh the view at once; LivePoller drives subsequent updates.
  const run = (action: () => Promise<{ error?: string }>) =>
    start(async () => {
      const r = await action();
      setMsg(r.error ?? "");
      if (!r.error) router.refresh();
    });

  // Player-count copy: be honest — use real count if available, generic otherwise.
  function playerBody(verb: string): string {
    if (typeof playerCount === "number" && playerCount > 0) {
      return `${playerCount} player${playerCount === 1 ? "" : "s"} online will be ${verb}.`;
    }
    return "The server will go offline.";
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
    if (ok) run(() => stopServerAction(id));
  }

  async function handleRestart() {
    const ok = await confirm({
      tone: "default",
      icon: <IconReload size={16} />,
      title: "Restart server?",
      body: (() => {
        if (typeof playerCount === "number" && playerCount > 0) {
          return `${playerCount} player${playerCount === 1 ? "" : "s"} online will briefly disconnect while it restarts.`;
        }
        return "The server will restart.";
      })(),
      confirmLabel: "Restart",
      busyLabel: "Restarting…",
    });
    if (ok) run(() => restartServerAction(id));
  }

  return (
    <div style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
      {stopping ? (
        <Button disabled busy busyLabel="Stopping…">
          <IconPause size={15} /> Stopping…
        </Button>
      ) : canStop ? (
        <>
          <Button
            disabled={pending || !canStop}
            busy={pending}
            busyLabel="Stopping…"
            onClick={handleStop}
          >
            <IconPause size={15} /> Stop
          </Button>
          <Button
            disabled={pending || !running}
            busy={pending}
            busyLabel="Restarting…"
            onClick={handleRestart}
          >
            <IconReload size={15} /> Restart
          </Button>
        </>
      ) : (
        <Button
          variant="primary"
          disabled={pending || running || !canStart}
          busy={pending}
          busyLabel="Starting…"
          title={!canStart && !running ? startHint : ""}
          onClick={() => run(() => startServerAction(id))}
        >
          <IconPlay size={15} /> Start
        </Button>
      )}
      {msg && (
        <p role="alert" className="mono fs-sm" style={{ color: "var(--bad)", margin: 0}}>
          {msg}
        </p>
      )}
    </div>
  );
}
