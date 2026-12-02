"use client";
import { useState, useTransition } from "react";
import { startServerAction } from "@/app/actions";

// Honest start-failure surface: a friendly translated cause + suggested fix, the
// raw crash log on demand, and a Retry (manual start clears the latch).
export function StartFailure({
  serverId, state, startError, summary, suggestion, code, baked = true,
}: {
  serverId: string; state: string; startError?: string; summary?: string; suggestion?: string; code?: string; baked?: boolean;
}) {
  const [err, setErr] = useState("");
  const [pending, start] = useTransition();
  const failed = state === "start_failed";
  const hibernatedWithError = state === "hibernated" && !!startError;
  if (!failed && !hibernatedWithError) return null;
  // Install-phase failures never reached the server jar — "crash log" is wrong
  // copy for them, and they are all fixable in the Mods tab.
  const installClass =
    code === "plugin_no_build_for_version" ||
    code === "plugin_prerelease_only" ||
    code === "plugin_file_not_found" ||
    code === "plugin_unknown";
  const modRelated = installClass || code === "missing_dependency" || code === "loader_mismatch" || code === "duplicate_mod" || code === "mc_version_mismatch";
  return (
    <div className="block mono" style={{ padding: 16, borderColor: "var(--bad)" }}>
      <p style={{ color: "var(--bad)", margin: 0 }}>
        {/* Unbaked: no retry promise — an unfunded account gets none (ADR-0020). */}
        {failed ? "Server failed to start." : baked ? "Last start attempt failed. It will retry on the next join." : "First boot attempt failed."}
      </p>
      {summary ? <p style={{ margin: "6px 0 0" }}>{summary}</p> : null}
      {suggestion ? <p style={{ margin: "4px 0 0", color: "var(--text-mute)" }}>{suggestion}</p> : null}
      {startError ? (
        <details style={{ marginTop: 8 }}>
          <summary style={{ cursor: "pointer", color: "var(--text-mute)" }}>{installClass ? "Show install log" : "Show crash log"}</summary>
          <pre className="fs-xs" style={{ whiteSpace: "pre-wrap", color: "var(--text-mute)", maxHeight: 240, overflow: "auto" }}>{startError}</pre>
        </details>
      ) : null}
      <button className="btn" disabled={pending} style={{ marginTop: 10 }}
        onClick={() => start(async () => { const r = await startServerAction(serverId); setErr(r.error ?? ""); })}>
        {pending ? "Retrying…" : "Retry start"}
      </button>
      {err ? <p style={{ color: "var(--bad)", margin: "6px 0 0" }}>{err}</p> : null}
      {modRelated ? (
        <p className="fs-xs" style={{ margin: "8px 0 0", color: "var(--text-mute)" }}>
          Fix it in the Mods or Settings tab, then retry.
        </p>
      ) : null}
    </div>
  );
}
