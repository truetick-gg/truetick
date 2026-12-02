"use client";
import { useActionState } from "react";
import { devTopUpAction } from "@/app/actions";

export function TopUpForm() {
  const [msg, action, pending] = useActionState(devTopUpAction, "");
  return (
    <form action={action} style={{ display: "flex", gap: 12, marginTop: 18, alignItems: "center", flexWrap: "wrap" }}>
      <span className="chip">Dev top-up:</span>
      <input name="usd" type="number" min="5" defaultValue="10"
        className="field" style={{ width: 100 }} />
      <button className="btn btn-primary" type="submit" disabled={pending}>{pending ? "Adding…" : "Add (dev)"}</button>
      {msg ? <span style={{ color: "var(--bad)" }}>{msg}</span> : null}
    </form>
  );
}
