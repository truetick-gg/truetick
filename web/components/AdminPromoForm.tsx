"use client";
import { useState, useTransition } from "react";
import { adminCreatePromoAction } from "@/app/actions";

export function AdminPromoForm() {
  const [code, setCode] = useState("");
  const [amount, setAmount] = useState("");
  const [source, setSource] = useState("");
  const [maxUses, setMaxUses] = useState("1");
  const [expiry, setExpiry] = useState("");
  const [msg, setMsg] = useState("");
  const [pending, start] = useTransition();

  function submit(e: React.FormEvent) {
    e.preventDefault();
    setMsg("");
    const expiresAtUnix = expiry ? Math.floor(new Date(expiry).getTime() / 1000) : 0;
    start(async () => {
      const r = await adminCreatePromoAction(code, amount, source, Number(maxUses), expiresAtUnix);
      if (r.error) {
        setMsg(r.error);
      } else {
        setMsg("OK — promo created");
        setCode(""); setAmount(""); setSource(""); setMaxUses("1"); setExpiry("");
      }
    });
  }

  return (
    <form onSubmit={submit} className="mono" style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
      <input
        className="field"
        value={code}
        onChange={(e) => setCode(e.target.value.toUpperCase())}
        placeholder="CODE"
        disabled={pending}
        aria-label="Promo code"
        style={{ width: 140 }}
      />
      <input
        className="field"
        value={amount}
        onChange={(e) => setAmount(e.target.value)}
        placeholder="Amount USD (e.g. 5.00)"
        disabled={pending}
        aria-label="Amount in USD"
        style={{ width: 180 }}
      />
      <input
        className="field"
        value={source}
        onChange={(e) => setSource(e.target.value)}
        placeholder="Source (e.g. reddit)"
        disabled={pending}
        aria-label="Source"
        style={{ width: 160 }}
      />
      <input
        className="field"
        type="number"
        min={1}
        value={maxUses}
        onChange={(e) => setMaxUses(e.target.value)}
        placeholder="Max uses"
        disabled={pending}
        aria-label="Max uses"
        style={{ width: 100 }}
      />
      <input
        className="field"
        type="date"
        value={expiry}
        onChange={(e) => setExpiry(e.target.value)}
        disabled={pending}
        aria-label="Expiry date (optional)"
        style={{ width: 150 }}
      />
      <button className="btn btn-primary" type="submit" disabled={pending}>Create</button>
      {msg && <span className="fs-sm">{msg}</span>}
    </form>
  );
}
