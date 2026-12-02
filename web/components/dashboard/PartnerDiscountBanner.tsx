import { Card } from "@/components/ui";
import { discountPercentLabel, isComp } from "@/lib/pricing";
import { formatDate } from "@/lib/formatDate";

// Owner-facing notice that a partner discount (ADR-0076) is active. Renders
// nothing without an effective discount — no "0 %" placeholder (hard rule 5).
// The bps/until come from GetAccountLimits, which already reports the
// EFFECTIVE discount, so this component never reasons about time.
export function PartnerDiscountBanner({ discountBps, discountUntil }: { discountBps: number; discountUntil?: string }) {
  if (!discountBps || discountBps <= 0) return null;
  // 100 % = a comp (store.CompBps): nothing is charged and a $0 wallet does not
  // stop the servers, so "100% off every charge" would undersell what it does.
  if (isComp(discountBps)) {
    return (
      <Card style={{ padding: 16 }}>
        <div className="mono fs-2xs" style={{ letterSpacing: ".1em", textTransform: "uppercase", color: "var(--text-mute)" }}>
          Free servers
        </div>
        <div className="mono fs-md" style={{ color: "var(--text)", marginTop: 2 }}>
          Your servers run free{discountUntil ? ` until ${formatDate(discountUntil)}` : ""}. Nothing is charged, and they keep running at a $0 balance.
        </div>
      </Card>
    );
  }
  return (
    <Card style={{ padding: 16 }}>
      <div className="mono fs-2xs" style={{ letterSpacing: ".1em", textTransform: "uppercase", color: "var(--text-mute)" }}>
        Partner discount
      </div>
      <div className="mono fs-md" style={{ color: "var(--text)", marginTop: 2 }}>
        {discountPercentLabel(discountBps)}% off every charge{discountUntil ? ` · until ${formatDate(discountUntil)}` : ""}. Prices in the panel already include it.
      </div>
    </Card>
  );
}
