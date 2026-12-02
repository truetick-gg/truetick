"use client";
import { useState, useTransition } from "react";
import { createBackupAction, restoreBackupAction, deleteBackupAction, setBackupKeptAction } from "@/app/actions";
import type { Backup } from "@/lib/api";
import { formatDate } from "@/lib/formatDate";
import { backupKindLabel } from "@/lib/backupKind";
import { Button, Chip, ScrollArea, useConfirm } from "@/components/ui";
import { IconArchive, IconDownload, IconReload, IconTrash } from "./icons";

// canKeep: the viewer is the account's owner — the only role the API lets
// keep or unkeep a backup (R-N4 B9, SetBackupKept). Anyone sees what is kept.
export function Backups({ id, backups, running, canKeep = false }: { id: string; backups: Backup[]; running: boolean; canKeep?: boolean }) {
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();
  const confirm = useConfirm();
  // `pending: true` means the control-plane handed the operation off to a
  // detached context (it outlived the request) and is still running — it is
  // NOT a failure and NOT a completion. `pendingMsg` must describe the start
  // ("started") and a future observable ("will appear / will be usable"),
  // never the finish: this list still shows the OLD backups until the new
  // one is actually done. See createBackupAction/restoreBackupAction.
  // deleteBackupAction never returns `pending` (delete is not a long op), so
  // its call site below doesn't pass pendingMsg — the default is unreachable
  // there but keeps the signature honest for callers that do. doneMsg is what
  // a success says.
  const run = (fn: () => Promise<{ error?: string; pending?: true }>, pendingMsg = "Started. It will finish in the background.", doneMsg = "Done") =>
    start(async () => { const r = await fn(); setMsg(r.pending ? pendingMsg : (r.error ?? doneMsg)); });

  async function handleRestore(b: Backup) {
    const ok = await confirm({
      tone: "danger",
      icon: <IconReload size={16} />,
      title: "Restore this backup?",
      body: `Restore the world from ${formatDate(b.createdAt)}? The current world is overwritten.`,
      consequences: [
        // First line carries the real scope on purpose: Restore replaces the
        // WHOLE /data tree (internal/backup/backup.go Manager.Restore stages,
        // removeAll(dst), renames the entire <dataRoot>/<serverID>) — configs
        // and plugins/mods too, not just the world (review round 3).
        //
        // Second line: since R-N4 B5 (ADR-0102 §5) RestoreBackup snapshots the
        // files it replaces first — kind preop, reason restore, kept 72 hours
        // outside rotation, labelled "Before restore" in this list — and does
        // not restore at all when that snapshot fails or would not fit in the
        // server's backup space — except a server with no data directory on its
        // node, where there is nothing to save. So the restore can be undone for 72 hours,
        // and "This cannot be undone" (what this line said before B5) would
        // now be false. Restore is still refused unless the server is stopped
        // (restoreStoppedFirstText), so there is no online player to
        // disconnect either.
        "The world, configs, plugins and mods are all overwritten",
        "The current files are saved first as a “Before restore” backup, kept for 72 hours",
      ],
      requireText: "restore",
      confirmLabel: "Restore backup",
      busyLabel: "Restoring…",
    });
    if (ok) run(
      () => restoreBackupAction(id, b.id),
      "Restore started. Large worlds take a few minutes. The server will be usable again once it finishes."
    );
  }

  async function handleDelete(b: Backup) {
    const ok = await confirm({
      tone: "danger",
      icon: <IconTrash size={16} />,
      title: "Delete backup?",
      body: `Delete the backup from ${formatDate(b.createdAt)}? This cannot be undone.`,
      confirmLabel: "Delete backup",
    });
    if (ok) run(() => deleteBackupAction(id, b.id));
  }

  // Keep takes a backup out of rotation until it is unkept (up to 3 a server);
  // nothing to confirm. Unkeep puts it back, where the server's next daily,
  // manual or scheduled backup can prune it — or, for a snapshot taken before
  // an operation (kind preop, which rotation never prunes), the hourly
  // clean-up once its 72 hours are over — so that one is confirmed, with the
  // risk that applies to its kind as a caveat (under a green check it would
  // read as good news). Deleting the server deletes a kept backup too.
  async function handleKeep(b: Backup) {
    if (!b.keptAt) {
      run(() => setBackupKeptAction(id, b.id, true), undefined, "Kept. It stays until you unkeep it or the server is deleted.");
      return;
    }
    const ok = await confirm({
      icon: <IconArchive size={16} />,
      title: "Unkeep this backup?",
      body: `The backup from ${formatDate(b.createdAt)} goes back to the normal rotation.`,
      caveats: [
        b.kind === "preop"
          ? "Snapshots taken before an operation are kept 72 hours: if this one is older, the next hourly clean-up deletes it"
          : "If rotation doesn't keep this backup (by its age or, for an automatic backup, by the automatic backups' size limit), the server's next daily, manual or scheduled backup deletes it",
      ],
      confirmLabel: "Unkeep",
    });
    if (ok) run(() => setBackupKeptAction(id, b.id, false), undefined, "Unkept. It's back in the normal rotation.");
  }

  return (
    <div style={{ display: "grid", gap: 10 }}>
      <div style={{ display: "flex", alignItems: "center", marginBottom: 4 }}>
        <span className="mono" style={{ fontSize: 12, color: "var(--text-mute)" }}>
          Daily auto-backups · download anytime
        </span>
        <Button
          variant="primary"
          disabled={pending}
          busy={pending}
          busyLabel="Backing up…"
          style={{ marginLeft: "auto" }}
          onClick={() => run(
            () => createBackupAction(id),
            "Snapshot started. Large worlds take a few minutes. It will appear in this list when it finishes."
          )}
        >
          <IconArchive size={14} /> Back up now
        </Button>
        {msg && <span className="mono" style={{ marginLeft: 12, color: "var(--text-mute)", fontSize: 13 }}>{msg}</span>}
      </div>
      <ScrollArea maxHeight={320}>
        {backups.length === 0 && (
          <p className="mono" style={{ color: "var(--text-mute)" }}>No backups yet.</p>
        )}
        {backups.length > 0 && (
          <div style={{ display: "grid", gap: 10 }}>
            {backups.map(b => {
              const kind = backupKindLabel(b.kind, b.reason);
              return (
              // Two groups that wrap as wholes: what the backup is, and what can
              // be done with it. Where one line can't hold both — a kept row
              // with its extra chip and Unkeep, a phone — the actions move to a
              // second line, right-aligned, instead of squeezing the date and
              // the size onto two lines each.
              <div key={b.id} className="block" style={{ padding: 14, display: "flex", alignItems: "center", flexWrap: "wrap", gap: "8px 12px" }}>
                <div style={{ display: "flex", alignItems: "center", flexWrap: "wrap", gap: "8px 12px" }}>
                <IconArchive size={18} style={{ color: "var(--grass)", flexShrink: 0 }} />
                <span className="mono" style={{ fontSize: 13, whiteSpace: "nowrap" }}>{formatDate(b.createdAt)}</span>
                {kind && <Chip style={{ whiteSpace: "nowrap" }}>{kind}</Chip>}
                {b.keptAt && <Chip dot="good" style={{ whiteSpace: "nowrap" }} title={`Kept since ${formatDate(b.keptAt)}, out of rotation until unkept`}>Kept</Chip>}
                </div>
                <div style={{ display: "flex", alignItems: "center", flexWrap: "wrap", gap: "8px 12px", marginLeft: "auto" }}>
                <span className="mono" style={{ color: "var(--text-mute)", fontSize: 12, whiteSpace: "nowrap" }}>
                  {(b.sizeBytes / 1024 / 1024).toFixed(1)} MB
                </span>
                <a className="btn" style={{ padding: "8px 12px", fontSize: 13 }} href={`/dashboard/servers/${id}/backups/${b.id}/download`}>
                  <IconDownload size={14} /> Download
                </a>
                <Button
                  style={{ padding: "8px 12px", fontSize: 13 }}
                  disabled={pending || running}
                  title={running ? "Stop the server first" : ""}
                  onClick={() => handleRestore(b)}
                >
                  <IconReload size={14} /> Restore
                </Button>
                {canKeep && (
                  <Button
                    className="fs-sm"
                    style={{ padding: "8px 12px" }}
                    disabled={pending}
                    title={b.keptAt ? "Put it back in the normal rotation" : "Keep it out of rotation until you unkeep it (up to 3)"}
                    onClick={() => handleKeep(b)}
                  >
                    {b.keptAt ? "Unkeep" : "Keep"}
                  </Button>
                )}
                <Button
                  style={{ padding: "8px 12px", fontSize: 13, color: "var(--bad)" }}
                  disabled={pending || !!b.keptAt}
                  title={b.keptAt ? (canKeep ? "Kept. Unkeep it first to delete it" : "Kept by the account's owner. Only they can unkeep it") : ""}
                  aria-label="Delete backup"
                  onClick={() => handleDelete(b)}
                >
                  <IconTrash size={14} />
                </Button>
                </div>
              </div>
              );
            })}
          </div>
        )}
      </ScrollArea>
      {running && backups.length > 0 && (
        <p className="mono" style={{ color: "var(--text-mute)" }}>Stop the server to restore a backup.</p>
      )}
    </div>
  );
}
