"use client";
import { useActionState, useEffect, useRef } from "react";
import { submitContributionAction } from "@/app/actions";
import { Field, FieldLabel, FieldHint, Button, CopyChip } from "@/components/ui";
import { DISCLOSURE_TEXT, type EarnKind } from "@/lib/earnUtils";

// DISCLOSURE_TEXT (the exact sentence a submitter must already have in their
// post/video — confirming the checkbox below is a statement about content
// that already exists, not a promise to add it later) now lives in
// lib/earnUtils.ts so the public, pre-signup /earn rules page can quote the
// identical string instead of a hand-copied duplicate that could drift.

export type EarnKindOption = { kind: EarnKind; micros: number; label: string };

export function SubmitForm({ kinds, closedReason }: { kinds: EarnKindOption[]; closedReason: string | null }) {
  const [msg, action, pending] = useActionState(submitContributionAction, "");
  // submitContributionAction's one success string, per web/app/actions.ts —
  // every other returned string is a refusal reason.
  const ok = msg === "Submitted for review";
  const formRef = useRef<HTMLFormElement>(null);
  useEffect(() => {
    if (ok) formRef.current?.reset();
  }, [ok]);

  const closed = closedReason !== null || kinds.length === 0;
  const disabled = pending || closed;

  return (
    <form ref={formRef} action={action} style={{ display: "grid", gap: 14 }}>
      <FieldLabel>
        Type
        <Field as="select" name="kind" defaultValue={kinds[0]?.kind ?? ""} disabled={disabled} block>
          {kinds.length === 0 && <option value="">No types open right now</option>}
          {kinds.map((k) => <option key={k.kind} value={k.kind}>{k.label}</option>)}
        </Field>
      </FieldLabel>

      <FieldLabel>
        Link
        <Field as="input" name="url" type="url" placeholder="https://…" disabled={disabled} required block />
      </FieldLabel>

      <FieldLabel>
        Note (optional)
        <Field as="textarea" name="note" rows={3} maxLength={500} placeholder="Anything the reviewer should know" disabled={disabled} block />
      </FieldLabel>

      <div>
        <div className="field-label">Disclosure text to include in your content</div>
        <div style={{ marginTop: 6 }}>
          <CopyChip text={DISCLOSURE_TEXT} />
        </div>
        <label className="mono fs-sm" style={{ display: "flex", gap: 8, alignItems: "flex-start", marginTop: 10 }}>
          <input type="checkbox" name="disclosure" disabled={disabled} style={{ marginTop: 3 }} />
          <span>I&rsquo;ve already put that disclosure in the post/video/description.</span>
        </label>
      </div>

      <div>
        <Button type="submit" variant="primary" disabled={disabled} busy={pending} busyLabel="Submitting…">
          Submit for review
        </Button>
        {closedReason && (
          <FieldHint tone="bad" className="mono">{closedReason}</FieldHint>
        )}
        {msg && (
          <p role={ok ? "status" : "alert"} className="mono" style={{ color: ok ? "var(--good)" : "var(--bad)", fontSize: 13, marginTop: 8 }}>
            {msg}
          </p>
        )}
      </div>
    </form>
  );
}
