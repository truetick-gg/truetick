"use client";
import { useState, useTransition } from "react";
import { adminSetServerDiskQuotaAction } from "@/app/actions";

export function AdminDiskQuotaForm({ serverId, overrideMb }: { serverId: string; overrideMb?: number }) {
  const [gb, setGb] = useState(overrideMb && overrideMb > 0 ? String(Math.round((overrideMb / 1024) * 10) / 10) : "");
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();
  function submit(e: React.FormEvent) {
    e.preventDefault();
    setMsg("");
    start(async () => {
      const r = await adminSetServerDiskQuotaAction(serverId, gb);
      setMsg(r.error ?? (r.quotaMb ? `OK, override ${Math.round((r.quotaMb / 1024) * 10) / 10} GB` : "OK, reset to default"));
    });
  }
  return (
    <form onSubmit={submit} className="mono" style={{ display: "flex", gap: 8, alignItems: "center" }}>
      <input className="field" style={{ width: 110 }} value={gb} onChange={(e) => setGb(e.target.value)} placeholder="GB (blank=def)" disabled={pending} aria-label="Disk quota override, GB" />
      <button className="btn" type="submit" disabled={pending}>Set</button>
      {msg && <span className="fs-xs">{msg}</span>}
    </form>
  );
}
