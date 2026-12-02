"use client";

import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { Toggle, Field, FieldLabel, RunBanner } from "@/components/ui";
import { setSpendCapAction } from "@/app/actions";
import { spendCapLine } from "@/lib/walletUtils";

// Reference values only for the picker UI — the server is the source of
// truth: 0 disables the cap, otherwise it must fall within $1..$1000
// (web/app/actions.ts / internal/api/spendcap_rpc.go).
const PRESET_CAPS_USD = [5, 10, 20, 50, 100];

type Props = { capMicros: number; monthSpendMicros: number };

// Spend-cap spec (Task 6): a ceiling on METERED spend for the current UTC
// calendar month, not on the wallet balance — raising the cap never tops up
// the wallet, it only allows more metered spend before the account's
// metered servers sleep for the rest of the month. Flat-plan servers are
// unaffected: they bill per UTC day they run (internal/billing/flat.go; a
// mid-day RAM increase adds its own prorated flat charge, internal/api/
// resize.go), the cap check lives only in the meter, and MonthSpend counts
// only metered accrual rows — so flat charges neither count toward the cap
// nor get stopped by it.
export default function SpendCapCard({ capMicros, monthSpendMicros }: Props) {
  const router = useRouter();
  const initialEnabled = capMicros > 0;
  const initialAmount = initialEnabled ? capMicros / 1_000_000 : 20;
  const [enabled, setEnabled] = useState(initialEnabled);
  const [amountUsd, setAmountUsd] = useState(initialAmount);
  const [custom, setCustom] = useState(initialEnabled && !PRESET_CAPS_USD.includes(initialAmount));
  const [pending, start] = useTransition();
  const [err, setErr] = useState<string | null>(null);

  const capReached = capMicros > 0 && monthSpendMicros >= capMicros;

  function save(nextEnabled: boolean, nextAmount: number) {
    if (nextEnabled && (!Number.isFinite(nextAmount) || nextAmount < 1 || nextAmount > 1000)) {
      setErr("Spend cap must be between $1 and $1000");
      return;
    }
    setErr(null);
    start(async () => {
      const r = await setSpendCapAction({ enabled: nextEnabled, capUsd: nextAmount });
      if (r.error) {
        setErr(r.error);
      } else {
        router.refresh();
      }
    });
  }

  return (
    <div style={{ maxWidth: 540 }}>
      <div className="divlabel">Monthly spend cap</div>
      <Toggle
        on={enabled}
        onChange={(v) => {
          setEnabled(v);
          save(v, amountUsd);
        }}
        label="Cap my monthly metered spend"
        sub="Applies to metered servers. Flat servers bill per UTC day they run and aren't limited by this cap."
      />
      {enabled && (
        <div style={{ display: "flex", gap: 12, flexWrap: "wrap", marginTop: 12, alignItems: "flex-end" }}>
          <div style={{ minWidth: 180 }}>
            <FieldLabel>
              <span>Cap at</span>
              <Field
                as="select"
                block
                value={custom ? "custom" : String(amountUsd)}
                onChange={(e) => {
                  const v = (e.target as HTMLSelectElement).value;
                  if (v === "custom") {
                    setCustom(true);
                    return;
                  }
                  setCustom(false);
                  const n = Number(v);
                  setAmountUsd(n);
                  save(enabled, n);
                }}
              >
                {PRESET_CAPS_USD.map((v) => (
                  <option key={v} value={v}>${v}</option>
                ))}
                <option value="custom">Custom</option>
              </Field>
            </FieldLabel>
          </div>
          {custom && (
            <div style={{ minWidth: 140 }}>
              <FieldLabel>
                <span>Custom amount ($)</span>
                <Field
                  type="number"
                  min={1}
                  max={1000}
                  block
                  value={amountUsd}
                  onChange={(e) => setAmountUsd(Number((e.target as HTMLInputElement).value))}
                  onBlur={() => save(enabled, amountUsd)}
                />
              </FieldLabel>
            </div>
          )}
        </div>
      )}
      {enabled && (
        <p className="mono fs-xs" style={{ color: "var(--text-dim)", marginTop: 10 }}>
          {spendCapLine(monthSpendMicros, capMicros || Math.round(amountUsd * 1_000_000))}
        </p>
      )}
      {capReached && (
        <RunBanner tone="warn">
          Cap reached. Metered servers sleep until the 1st (raise the cap to wake them on the next join).
        </RunBanner>
      )}
      {err && <p className="field-hint bad" style={{ marginTop: 10 }}>{err}</p>}
      {pending && <p className="mono" style={{ color: "var(--text-mute)", marginTop: 8 }}>Saving…</p>}
    </div>
  );
}
