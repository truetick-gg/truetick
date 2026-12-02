"use client";
import { useEffect, useRef, useState } from "react";
import { initializePaddle, type Paddle } from "@paddle/paddle-js";
import { paddleConfig } from "@/lib/paddle";
import { PAY_METHODS_LONG } from "@/lib/payment-methods";
import { createCheckoutAction } from "@/app/actions";
import { useRouter } from "next/navigation";

// Client-side mirror of payments.MinTopUpUSD/MaxTopUpUSD (UX-only; the control
// plane is the validation authority).
const MIN_USD = 5;
const MAX_USD = 100;
const PRESETS = [5, 10, 20, 50] as const;

function parseAmount(raw: string): number | undefined {
  if (!/^\d+$/.test(raw)) return undefined;
  const n = Number(raw);
  return n >= MIN_USD && n <= MAX_USD ? n : undefined;
}

export function PaddleCheckout({ email, prefillUsd }: { email: string; prefillUsd?: number }) {
  const [paddle, setPaddle] = useState<Paddle | undefined>();
  const [failed, setFailed] = useState(false);
  const [amount, setAmount] = useState(
    prefillUsd != null && Number.isInteger(prefillUsd) && prefillUsd >= MIN_USD && prefillUsd <= MAX_USD ? String(prefillUsd) : "10",
  );
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const cfg = paddleConfig();
  const router = useRouter();
  const prefillOpened = useRef(false);
  const usd = parseAmount(amount);

  async function openCheckout(p: Paddle, amountUsd: number) {
    setBusy(true);
    setError("");
    try {
      const r = await createCheckoutAction(amountUsd);
      if (!r.transactionId) {
        setError(r.error ?? "Could not start checkout. Try again or contact support.");
        return;
      }
      p.Checkout.open({ transactionId: r.transactionId, customer: { email } });
    } catch {
      // Never leave the button stuck on "Starting…" if the action itself throws
      // (network blip, unexpected exception) — same generic copy as a falsy
      // transactionId above.
      setError("Could not start checkout. Try again or contact support.");
    } finally {
      // Only clears AFTER open() (or the catch) runs, closing the double-click
      // window between the action resolving and the overlay actually appearing.
      setBusy(false);
    }
  }

  useEffect(() => {
    if (!cfg.token) return;
    setFailed(false);
    initializePaddle({
      token: cfg.token,
      environment: cfg.environment,
      eventCallback: (e) => {
        // refresh balance+ledger as soon as the overlay reports success
        if (e.name === "checkout.completed") router.refresh();
      },
    })
      .then((p) => {
        setPaddle(p);
        // Deep-link prefill (?topup=N from auto-topup emails): open the checkout
        // overlay once for a valid whole-dollar amount. Out-of-bounds/garbage is
        // ignored — the raw query param never reaches a checkout call unvalidated.
        const valid = prefillUsd != null && Number.isInteger(prefillUsd) && prefillUsd >= MIN_USD && prefillUsd <= MAX_USD;
        if (valid && p && !prefillOpened.current) {
          prefillOpened.current = true;
          void openCheckout(p, prefillUsd);
        }
      })
      // ad-blockers commonly block the Paddle script — say so instead of leaving
      // the button disabled forever with no explanation
      .catch(() => setFailed(true));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cfg.token, cfg.environment, prefillUsd, email, router]);

  return (
    <div style={{ marginTop: 18 }}>
      <div style={{ display: "flex", gap: 10, flexWrap: "wrap" }}>
        {PRESETS.map((p) => (
          <button key={p} type="button" className="btn" onClick={() => { setAmount(String(p)); setError(""); }}>
            ${p}
          </button>
        ))}
      </div>
      <div style={{ display: "flex", gap: 10, alignItems: "center", marginTop: 10, flexWrap: "wrap" }}>
        <label className="mono fs-sm" htmlFor="topup-amount">Amount $</label>
        <input
          id="topup-amount"
          className="field"
          style={{ width: 90 }}
          inputMode="numeric"
          value={amount}
          onChange={(e) => { setAmount(e.target.value); setError(""); }}
        />
        <button
          className="btn btn-primary"
          disabled={!paddle || usd == null || busy}
          onClick={() => { if (paddle && usd != null) void openCheckout(paddle, usd); }}
        >
          {busy ? "Starting…" : usd != null ? `Add $${usd}` : "Add funds"}
        </button>
      </div>
      {error ? (
        <p role="alert" className="mono fs-sm" style={{ color: "var(--bad)", marginTop: 8 }}>{error}</p>
      ) : null}
      {failed ? (
        <p role="alert" className="mono fs-sm" style={{ color: "var(--bad)", marginTop: 8 }}>
          Payments unavailable. An ad-blocker may be blocking Paddle. Disable it for this site and reload.
        </p>
      ) : (
        <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 8 }}>
          ${MIN_USD}–${MAX_USD}, whole dollars. {PAY_METHODS_LONG} Balance updates after the payment clears.
        </p>
      )}
    </div>
  );
}
