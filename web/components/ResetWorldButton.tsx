"use client";
import { useState, useTransition } from "react";
import { resetServerWorldAction } from "@/app/actions";
import { IconAlert } from "@/components/icons";
import { Button } from "@/components/ui/Button";
import { useConfirm } from "@/components/ui/Confirm";

export function ResetWorldButton({ id, hostname }: { id: string; hostname: string }) {
  const [pending, start] = useTransition();
  const [msg, setMsg] = useState("");
  // A reset snapshots the server's files first (R-N4 B7); on a large world it
  // outlives the request and finishes on its own — not an error.
  const [started, setStarted] = useState(false);
  const confirm = useConfirm();
  return (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 10 }}>
      <Button
        variant="danger"
        icon={<IconAlert size={16} />}
        busy={pending}
        busyLabel="Resetting…"
        onClick={async () => {
          const ok = await confirm({
            tone: "danger",
            icon: <IconAlert size={16} />,
            title: "Reset world",
            body: `Delete the world for "${hostname}" so it regenerates with the current world type.`,
            consequences: [
              "The current world and all in-world progress are deleted",
              "The current files are saved first as a “Before world reset” backup, kept for 72 hours",
              "A new world is generated on the next start",
              "The server must be stopped first",
            ],
            requireText: hostname,
            confirmLabel: "Reset world",
          });
          if (!ok) return;
          start(async () => {
            const r = await resetServerWorldAction(id);
            setStarted(!!r?.pending);
            setMsg(r?.error ?? "");
          });
        }}
      >
        Reset world
      </Button>
      {msg && (
        <span role="alert" style={{ color: "var(--bad)" }}>
          {msg}
        </span>
      )}
      {started && (
        <span role="status" style={{ color: "var(--text-mute)" }}>
          Reset started. Large worlds take a few minutes. The server can be started once it finishes; the Audit tab shows how it ended.
        </span>
      )}
    </span>
  );
}
