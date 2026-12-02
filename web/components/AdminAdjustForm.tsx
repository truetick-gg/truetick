"use client";
import { useState, useTransition } from "react";
import { adminAdjustWalletAction } from "@/app/actions";

export function AdminAdjustForm({ accountId }: { accountId: string }) {
  const [usd, setUsd] = useState("");
  const [reason, setReason] = useState("");
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();
  function submit(e: React.FormEvent) {
    e.preventDefault();
    setMsg("");
    start(async () => {
      const r = await adminAdjustWalletAction(accountId, usd, reason);
      setMsg(r.error ?? `OK, new balance ${r.balance}`);
      if (!r.error) { setUsd(""); setReason(""); }
    });
  }
  return (
    <form onSubmit={submit} className="mono" style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
      <input className="field" value={usd} onChange={(e) => setUsd(e.target.value)} placeholder="+5.00 / -2.50 USD" disabled={pending} aria-label="Amount, USD" />
      <input className="field" style={{ flex: 1, minWidth: 220 }} value={reason} onChange={(e) => setReason(e.target.value)} placeholder="reason (goes to ledger)" disabled={pending} aria-label="Reason" />
      <button className="btn btn-primary" type="submit" disabled={pending}>Adjust</button>
      {msg && <span className="fs-sm">{msg}</span>}
    </form>
  );
}
