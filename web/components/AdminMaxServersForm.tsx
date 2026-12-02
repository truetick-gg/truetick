"use client";
import { useState, useTransition } from "react";
import { adminSetAccountMaxServersAction } from "@/app/actions";

// Mirrors AdminMaxRamForm.tsx exactly (final review #3, 2026-08-16): the
// per-account server-count cap override (accounts.max_servers) had a reader
// but no writer anywhere — this is that writer's admin control. "0" clears
// the override, falling back to the config default (same convention as the
// disk-quota override control).
export function AdminMaxServersForm({ accountId, current }: { accountId: string; current?: number }) {
  const [n, setN] = useState(current != null ? String(current) : "0");
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();
  function submit(e: React.FormEvent) {
    e.preventDefault();
    setMsg("");
    start(async () => {
      const r = await adminSetAccountMaxServersAction(accountId, n);
      setMsg(r.error ?? (r.maxServers === 0 ? "OK, using the config default" : `OK, server cap ${r.maxServers}`));
    });
  }
  return (
    <form onSubmit={submit} className="mono" style={{ display: "flex", gap: 8, alignItems: "center", marginTop: 12 }}>
      <span className="field-label" style={{ marginBottom: 0 }}>Max servers (0 = default)</span>
      <input className="field" style={{ width: 90 }} value={n} onChange={(e) => setN(e.target.value)} placeholder="0" disabled={pending} aria-label="Max servers" />
      <button className="btn" type="submit" disabled={pending}>Set</button>
      {msg && <span className="fs-xs">{msg}</span>}
    </form>
  );
}
