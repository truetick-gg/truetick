"use client";
import { useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { useConfirm } from "@/components/ui";
import { IconAlert } from "@/components/icons";
import { importMessageFromBody } from "@/lib/importResult";

const MAX_BYTES = 512 * 1024 * 1024; // mirrors the control-plane's 512 MB upload cap

// The cap is on this route only: SFTP (Settings → SFTP access) takes a server
// of any size, so both the hint and the over-cap error name it — a modded
// server routinely weighs gigabytes, and "over the limit" alone reads as "you
// can't move here".
const SFTP_HELP = "/help/manage-files#sftp-access";
const OVER_CAP = "Archive is over the 512 MB limit. Upload the files over SFTP instead (Settings → SFTP access)";

// Self-serve world import: uploads a zip/tar.gz archive that REPLACES the
// server's whole /data (restore semantics). The route proxy enforces ownership;
// the control-plane enforces stopped-only, the size cap and archive safety —
// errors come back as plain text and are shown inline. Since R-N4 B7b the
// control-plane saves the current files first ("Before world import", 72
// hours), so the dialog no longer calls the replacement permanent; an import
// whose snapshot outlasts the request answers pending (lib/importResult).
//
// A 200 carries the import report (lib/importResult): an archive extracts
// verbatim, so its world folder may not be the one level-name points at. The
// control-plane repoints level-name when the archive brought exactly one
// world; the success line has to say which of those happened rather than
// always promising the world will load.
export function ImportWorld({ id, blocked }: { id: string; blocked: boolean }) {
  const fileRef = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [ok, setOk] = useState("");
  const router = useRouter();
  const confirm = useConfirm();

  async function submit() {
    const file = fileRef.current?.files?.[0];
    if (!file) { setErr("Pick a .zip or .tar.gz archive first"); setOk(""); return; }
    if (file.size > MAX_BYTES) { setErr(OVER_CAP); setOk(""); return; }
    const proceed = await confirm({
      tone: "danger",
      icon: <IconAlert size={16} />,
      title: "Replace all server files?",
      body: "This replaces the world, configs, and plugins with the contents of your archive.",
      consequences: [
        "The current files are saved first as a “Before world import” backup, kept for 72 hours",
        "The world, configs, plugins, and mods are replaced with the archive's contents",
        "To keep the current state longer, download that backup from the Backups tab",
      ],
      confirmLabel: "Replace & import",
    });
    if (!proceed) return;
    setBusy(true); setErr(""); setOk("");
    try {
      const res = await fetch(`/dashboard/servers/${id}/import`, { method: "POST", body: file });
      if (!res.ok) {
        setErr((await res.text()) || "Import failed");
        return;
      }
      setOk(importMessageFromBody(await res.text()));
      if (fileRef.current) fileRef.current.value = "";
      router.refresh();
    } catch {
      setErr("Import failed. Check your connection and try again");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div style={{ display: "grid", gap: 10 }}>
      <p className="mono fs-xs" style={{ color: "var(--text-mute)", margin: 0 }}>
        Migrating from another host? Upload your world as .zip or .tar.gz (up to 512 MB).
        This replaces all server files. Bigger than that?{" "}
        <a href={SFTP_HELP} target="_blank" rel="noopener">Upload the files over SFTP</a>{" "}
        instead (Settings → SFTP access).
      </p>
      <div style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
        <input
          ref={fileRef}
          type="file"
          accept=".zip,.tar.gz,.tgz,.tar"
          className="mono"
          disabled={busy || blocked}
          onChange={() => { setErr(""); setOk(""); }}
        />
        <button className="btn" disabled={busy || blocked}
          title={blocked ? "Stop the server first" : ""}
          onClick={submit}>
          {busy ? "Importing…" : "Import world"}
        </button>
      </div>
      {blocked && <p className="mono fs-xs" style={{ color: "var(--text-mute)", margin: 0 }}>Stop the server to import a world.</p>}
      {err && <p style={{ color: "var(--bad)", margin: 0 }}>{err}</p>}
      {ok && <p style={{ color: "var(--good)", margin: 0 }}>{ok}</p>}
    </div>
  );
}
