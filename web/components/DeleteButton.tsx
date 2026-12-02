"use client";
import { useState, useTransition } from "react";
import { deleteServerAction } from "@/app/actions";
import { IconTrash } from "@/components/icons";
import { Button } from "@/components/ui/Button";
import { useConfirm } from "@/components/ui/Confirm";
import { isProxyType } from "@/lib/minecraft";

// serverType is optional so existing callers that predate this prop (if any)
// keep today's copy — a VELOCITY proxy is the only type this changes
// anything for. A proxy has no world (task-15 review round 1, live QA
// 2026-08-15): the confirm dialog used to tell EVERY server's owner "and its
// world"/"The world and all backups are removed", including a proxy's,
// which has nothing to generate or lose there. isProxyType is the single
// source for this check (web/lib/minecraft.ts), same as StatusChip/
// HibernatedHero/DangerPane. Backups themselves are NOT gated off here —
// the panel offers backups to a proxy the same as any server (Backups.tsx
// carries no type check), so "all backups are removed" stays true; only the
// word "world" is removed.
export function DeleteButton({ id, hostname, serverType }: { id: string; hostname: string; serverType?: string }) {
  const [pending, start] = useTransition();
  const [msg, setMsg] = useState("");
  const confirm = useConfirm();
  const proxy = isProxyType(serverType);
  return (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 10 }}>
      <Button
        variant="danger"
        icon={<IconTrash size={16} />}
        busy={pending}
        busyLabel="Deleting…"
        onClick={async () => {
          const ok = await confirm({
            tone: "danger",
            icon: <IconTrash size={16} />,
            title: "Delete server",
            body: `Permanently delete "${hostname}"${proxy ? "" : " and its world"}. This cannot be undone.`,
            consequences: [
              proxy ? "All backups are removed" : "The world and all backups are removed",
              "The connect address is released",
            ],
            requireText: hostname,
            confirmLabel: "Delete server",
          });
          if (!ok) return;
          start(async () => {
            const r = await deleteServerAction(id);
            setMsg(r?.error ?? "");
          });
        }}
      >
        Delete server
      </Button>
      {msg && (
        <span role="alert" style={{ color: "var(--bad)" }}>
          {msg}
        </span>
      )}
    </span>
  );
}
