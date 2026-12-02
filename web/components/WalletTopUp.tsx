"use client";
/**
 * WalletTopUp — top-up button row for the Wallet page.
 *
 * Two modes depending on whether Paddle is configured:
 *
 * PADDLE MODE (production):
 *   Opens the Paddle.js checkout overlay directly — no confirm dialog.
 *   Paddle manages the async payment flow; completion fires `checkout.completed`
 *   which refreshes the page balance. Wrapping in `useConfirm({ run })` is
 *   honest impossible here: `paddle.Checkout.open()` is fire-and-forget —
 *   it returns void and can't resolve a promise on payment completion.
 *   The existing PaddleCheckout component is kept as-is.
 *
 * DEV MODE (Paddle not configured):
 *   Uses useConfirm({ run: devTopUpDirectAction }) — the confirm button stays
 *   busy ("Adding funds…") until the server action resolves, then closes.
 *   On error the modal stays open and shows the error message.
 */
import { useConfirm } from "@/components/ui";
import { IconCoin } from "@/components/icons/pixel";
import { devTopUpDirectAction } from "@/app/actions";

const DEV_AMOUNTS = [10, 20, 50] as const;

export function DevTopUpButtons() {
  const confirm = useConfirm();

  async function handleTopUp(usd: number) {
    await confirm({
      tone: "default",
      icon: <IconCoin size={16} />,
      title: `Add $${usd} (dev)`,
      body: `Credit $${usd}.00 to your wallet balance. This only works in development — Paddle is not configured.`,
      confirmLabel: `Add $${usd}`,
      busyLabel: "Adding funds…",
      run: () => devTopUpDirectAction(usd),
    });
  }

  return (
    <div style={{ display: "flex", gap: 10, flexWrap: "wrap" }}>
      {DEV_AMOUNTS.map((amt, i) => (
        <button
          key={amt}
          className={i === 0 ? "btn btn-primary" : "btn"}
          onClick={() => handleTopUp(amt)}
        >
          {i === 0 ? (
            <>
              <IconCoin size={16} style={{ verticalAlign: "middle", marginRight: 6 }} />
              Add ${amt}
            </>
          ) : (
            `$${amt}`
          )}
        </button>
      ))}
    </div>
  );
}
