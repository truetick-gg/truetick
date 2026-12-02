"use client";
import { useState, useTransition } from "react";
import { adminSetAccountMaxRamAction } from "@/app/actions";

export function AdminMaxRamForm({ accountId, currentMb }: { accountId: string; currentMb?: number }) {
  const [gb, setGb] = useState(currentMb ? String(Math.round(currentMb / 1024)) : "16");
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();
  function submit(e: React.FormEvent) {
    e.preventDefault();
    setMsg("");
    start(async () => {
      const r = await adminSetAccountMaxRamAction(accountId, gb);
      setMsg(r.error ?? `OK, RAM ceiling ${Math.round((r.maxRamMb ?? 0) / 1024)} GB`);
    });
  }
  return (
    <form onSubmit={submit} className="mono" style={{ display: "flex", gap: 8, alignItems: "center", marginTop: 12 }}>
      <span className="field-label" style={{ marginBottom: 0 }}>Max RAM (GB)</span>
      <input className="field" style={{ width: 90 }} value={gb} onChange={(e) => setGb(e.target.value)} placeholder="2–56" disabled={pending} aria-label="Max RAM in GB" />
      <button className="btn" type="submit" disabled={pending}>Set</button>
      {msg && <span className="fs-xs">{msg}</span>}
    </form>
  );
}
