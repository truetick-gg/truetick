"use client";
import { useState, useTransition } from "react";
import { retryInstallAction } from "@/app/actions";

// Honest install progress: a real state with no fake percentages, and the
// actual failure log when an install breaks.
export function InstallStatus({ serverId, state, installError, summary, suggestion }: { serverId: string; state: string; installError?: string; summary?: string; suggestion?: string }) {
  const [err, setErr] = useState("");
  const [pending, start] = useTransition();
  if (state === "installing") {
    return (
      <div className="block mono" style={{ padding: 16 }}>
        Installing modpack… Large packs download gigabytes, so this can take several minutes.
      </div>
    );
  }
  if (state !== "install_failed") return null;
  return (
    <div className="block mono" style={{ padding: 16, borderColor: "var(--bad)" }}>
      <p style={{ color: "var(--bad)", margin: 0 }}>Modpack install failed.</p>
      {summary ? <p style={{ margin: "6px 0 0" }}>{summary}</p> : null}
      {suggestion ? <p style={{ margin: "4px 0 0", color: "var(--text-mute)" }}>{suggestion}</p> : null}
      {installError ? (
        <pre className="fs-xs" style={{ whiteSpace: "pre-wrap", color: "var(--text-mute)", maxHeight: 200, overflow: "auto" }}>{installError}</pre>
      ) : null}
      <button className="btn" disabled={pending}
        onClick={() => start(async () => { const r = await retryInstallAction(serverId); setErr(r.error ?? ""); })}>
        {pending ? "Retrying…" : "Retry install"}
      </button>
      {err ? <p style={{ color: "var(--bad)" }}>{err}</p> : null}
    </div>
  );
}
