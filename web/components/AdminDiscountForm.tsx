"use client";
import { useState, useTransition } from "react";
import { adminSetAccountDiscountAction } from "@/app/actions";
import { discountPercentLabel } from "@/lib/pricing";
import { formatDate } from "@/lib/formatDate";

export function AdminDiscountForm({ accountId, current }: { accountId: string; current: { discountBps: number; discountUntil?: string; discountNote?: string } }) {
  const [percent, setPercent] = useState(current.discountBps > 0 ? discountPercentLabel(current.discountBps) : "");
  const [until, setUntil] = useState(current.discountUntil ? current.discountUntil.slice(0, 10) : "");
  const [note, setNote] = useState("");
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();
  function submit(e: React.FormEvent) {
    e.preventDefault();
    setMsg("");
    start(async () => {
      const r = await adminSetAccountDiscountAction(accountId, percent || "0", until, note);
      setMsg(r.error ?? (r.discountBps ? `OK, ${discountPercentLabel(r.discountBps)}% until ${r.discountUntil ? formatDate(r.discountUntil) : "—"}` : "OK, discount cleared"));
    });
  }
  function clear() {
    setMsg("");
    start(async () => {
      const r = await adminSetAccountDiscountAction(accountId, "0", "", "");
      setMsg(r.error ?? "OK, discount cleared");
      if (!r.error) { setPercent(""); setUntil(""); setNote(""); }
    });
  }
  return (
    <form onSubmit={submit} className="mono" style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap", marginTop: 12 }}>
      <span className="field-label" style={{ marginBottom: 0 }}>Partner discount</span>
      <input className="field" style={{ width: 70 }} value={percent} onChange={(e) => setPercent(e.target.value)} placeholder="%" disabled={pending} aria-label="Discount percent" />
      <input className="field" type="date" style={{ width: 160 }} value={until} onChange={(e) => setUntil(e.target.value)} disabled={pending} aria-label="Discount end date" />
      <input className="field" style={{ width: 280 }} value={note} onChange={(e) => setNote(e.target.value)} placeholder="note — visible to the customer via API" disabled={pending} aria-label="Discount note (customer-visible)" />
      <button className="btn" type="submit" disabled={pending}>Set</button>
      <button className="btn" type="button" onClick={clear} disabled={pending || current.discountBps === 0}>Clear</button>
      {current.discountBps > 0 && (
        <span className="fs-xs" style={{ color: "var(--text-mute)", flexBasis: "100%" }}>
          current: {discountPercentLabel(current.discountBps)}%{current.discountUntil ? ` until ${formatDate(current.discountUntil)}` : ""}{current.discountNote ? ` · ${current.discountNote}` : ""}
        </span>
      )}
      <span className="fs-xs" style={{ color: "var(--text-mute)", flexBasis: "100%" }}>
        Partner ceiling 50% (config maxDiscountBps). 100% = free: no charges, no stop at $0, until the end date. It replaces any current discount (an EMERALD 30% does not come back after it ends).
      </span>
      {msg && <span className="fs-xs">{msg}</span>}
    </form>
  );
}
