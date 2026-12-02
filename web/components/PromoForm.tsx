"use client";
import { useActionState } from "react";
import { redeemPromoAction } from "@/app/actions";

export function PromoForm() {
  const [msg, action] = useActionState(redeemPromoAction, "");
  // A credit code says "+$X credited"; a discount code (EMERALD) says "Discount applied: ...".
  const ok = msg.startsWith("+") || msg.startsWith("Discount applied");
  return (
    <form action={action} style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
      {/* .field like every other input on the page — this one used to carry
          its own inline well/border and sat visibly off from its neighbours. */}
      <input
        name="code"
        className="field"
        placeholder="Promo code"
        maxLength={64}
        aria-label="Promo code"
      />
      <button className="btn" type="submit">Apply</button>
      {msg && (
        <span className="mono" style={{ fontSize: 13, color: ok ? "var(--grass-bright)" : "var(--bad)" }}>
          {msg}
        </span>
      )}
    </form>
  );
}
