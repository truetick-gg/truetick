"use client";

import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { Toggle, Field, FieldLabel } from "@/components/ui";
import { setAutoTopUpAction } from "@/app/actions";

// Reference values only for the picker UI — the server is the source of
// truth: threshold must fall within (0, $10], amount must be one of the
// fixed Paddle packages, cap must be >= amount (web/app/actions.ts).
const THRESHOLDS_USD = [1, 2, 5];
const AMOUNTS_USD = [5, 10, 20];
const CAPS_USD = [10, 20, 50];

type Props = { enabled: boolean; thresholdUsd: number; amountUsd: number; capUsd: number };

// Rail 1 honesty: we never charge automatically — copy must say exactly what
// happens (an email with a prefilled-checkout link, at most 1/day and 3 per
// low-balance episode — see internal/store/query.sql ClaimAutoTopUpTrigger).
export default function AutoTopUpCard(initial: Props) {
  const router = useRouter();
  const [form, setForm] = useState(initial);
  const [pending, start] = useTransition();
  const [err, setErr] = useState<string | null>(null);

  function save(next: Props) {
    // Cap must always be >= amount (server-enforced); if the user picks an
    // amount above the currently selected cap, bump the cap to the smallest
    // valid option instead of sending a request we know will be rejected.
    if (next.capUsd < next.amountUsd) {
      const bumped = CAPS_USD.find((c) => c >= next.amountUsd);
      if (bumped) next = { ...next, capUsd: bumped };
    }
    setErr(null);
    setForm(next);
    start(async () => {
      const r = await setAutoTopUpAction({
        enabled: next.enabled,
        thresholdUsd: next.thresholdUsd,
        amountUsd: next.amountUsd,
        capUsd: next.capUsd,
      });
      if (r.error) {
        setErr(r.error);
        setForm(initial);
      } else {
        router.refresh();
      }
    });
  }

  return (
    <div style={{ maxWidth: 540 }}>
      <div className="divlabel">Auto top-up</div>
      <Toggle
        on={form.enabled}
        onChange={(v) => save({ ...form, enabled: v })}
        label="Email me a top-up link when my balance runs low"
        sub="Nothing is charged automatically. The email opens a prefilled checkout. At most one email a day, three per low-balance episode."
      />
      {form.enabled && (
        <div style={{ display: "flex", gap: 12, flexWrap: "wrap", marginTop: 12 }}>
          <SelectUsd
            label="When balance drops below"
            values={THRESHOLDS_USD}
            value={form.thresholdUsd}
            onChange={(v) => save({ ...form, thresholdUsd: v })}
          />
          <SelectUsd
            label="Suggest topping up"
            values={AMOUNTS_USD}
            value={form.amountUsd}
            onChange={(v) => save({ ...form, amountUsd: v })}
          />
          <SelectUsd
            label="Monthly cap"
            values={CAPS_USD.filter((c) => c >= form.amountUsd)}
            value={form.capUsd}
            onChange={(v) => save({ ...form, capUsd: v })}
          />
        </div>
      )}
      {err && <p className="field-hint bad" style={{ marginTop: 10 }}>{err}</p>}
      {pending && <p className="mono" style={{ color: "var(--text-mute)", marginTop: 8 }}>Saving…</p>}
    </div>
  );
}

function SelectUsd({
  label, values, value, onChange,
}: {
  label: string; values: number[]; value: number; onChange: (v: number) => void;
}) {
  return (
    <div style={{ minWidth: 180 }}>
      <FieldLabel>
        <span>{label}</span>
        <Field
          as="select"
          block
          value={value}
          onChange={(e) => onChange(Number((e.target as HTMLSelectElement).value))}
        >
          {values.map((v) => (
            <option key={v} value={v}>${v}</option>
          ))}
        </Field>
      </FieldLabel>
    </div>
  );
}
