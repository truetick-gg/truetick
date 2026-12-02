"use client";
import { useActionState, useState } from "react";
import { reviewContributionAction } from "@/app/actions";
import { Field, Button } from "@/components/ui";

// Approve/reject controls for one pending contribution row (Task 9).
// Two independent <form>s (approve, reject) rather than one form with a
// mode toggle — approve and reject need different required fields (an
// amount vs. a reason), and PromoRowActions.tsx already uses this same
// "one action per form" shape for admin row controls.
export function ContributionReviewRow({ id, reservedMicros }: { id: string; reservedMicros: number }) {
  const [approveMsg, approveAction, approvePending] = useActionState(reviewContributionAction, "");
  const [rejectMsg, rejectAction, rejectPending] = useActionState(reviewContributionAction, "");
  const [showReject, setShowReject] = useState(false);

  // The ONLY bound the API enforces is the ROW's own reserved reward — the live
  // tariff is not consulted in either direction (AdminReviewContribution,
  // internal/api/contribution_admin.go), so this figure is payable in full
  // however rates have drifted since. The amount field is prefilled AND capped
  // from that value, in dollars
  // for a human to read/edit. Left untouched, the field's value round-trips
  // back to (at most) reservedMicros micros (Math.round in the action); a
  // reviewer who clears the field sends rewardMicros 0, which the API reads
  // as "use the reserved amount" directly off the row rather than a
  // recomputed number.
  //
  // Rounded DOWN to whole cents (fix-round-1/5, minor): reservedMicros isn't
  // guaranteed to land on a cent boundary (e.g. 2_499_999 micros = $2.499999),
  // and this field's step="0.01" only accepts cent-aligned values — an
  // untouched field carrying an un-rounded default would fail the browser's
  // OWN step constraint and silently block submission. Rounding UP instead
  // would ask for more than was ever reserved; DOWN keeps the field's max
  // (and its untouched default) inside the real bound both ways.
  const maxUsd = (Math.floor(reservedMicros / 10_000) / 100).toFixed(2);

  return (
    <div style={{ display: "grid", gap: 8 }}>
      <form action={approveAction} style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
        <input type="hidden" name="id" value={id} />
        <input type="hidden" name="decision" value="approve" />
        <label className="mono fs-sm" style={{ display: "flex", gap: 4, alignItems: "center"}}>
          $
          <Field
            as="input"
            type="number"
            name="amountUsd"
            step="0.01"
            min="0.01"
            max={maxUsd}
            defaultValue={maxUsd}
            sm
            aria-label="Amount to credit, USD"
            style={{ width: 90 }}
          />
        </label>
        <Button type="submit" variant="primary" busy={approvePending} busyLabel="Approving…">
          Approve
        </Button>
      </form>
      {/* A money-moving action must say what happened, not rely on the row
          quietly vanishing once revalidatePath() re-renders the (now
          non-pending) queue — that disappearance can be too fast to notice,
          or never happen if the row stays visible for any reason. Shown for
          BOTH outcomes now, styled by which one it is (fix-round-1/5, minor). */}
      {approveMsg && (
        <span
          role={approveMsg === "Approved and credited" ? "status" : "alert"}
          className="mono"
          style={{ fontSize: 12, color: approveMsg === "Approved and credited" ? "var(--good)" : "var(--bad)" }}
        >
          {approveMsg}
        </span>
      )}

      {!showReject ? (
        <button
          type="button" className="btn btn-ghost fs-xs"
          style={{ padding: "2px 8px", width: "fit-content" }}
          onClick={() => setShowReject(true)}>
          Reject…
        </button>
      ) : (
        <form action={rejectAction} style={{ display: "grid", gap: 8, maxWidth: 420 }}>
          <input type="hidden" name="id" value={id} />
          <input type="hidden" name="decision" value="reject" />
          <Field
            as="textarea"
            name="reason"
            placeholder="Reason — shown to the submitter"
            aria-label="Reason, shown to the submitter"
            rows={2}
            sm
            block
            required
          />
          <div style={{ display: "flex", gap: 8 }}>
            <Button type="submit" variant="danger" busy={rejectPending} busyLabel="Rejecting…">
              Reject
            </Button>
            <Button type="button" variant="ghost" onClick={() => setShowReject(false)}>
              Cancel
            </Button>
          </div>
        </form>
      )}
      {rejectMsg && (
        <span
          role={rejectMsg === "Rejected" ? "status" : "alert"}
          className="mono"
          style={{ fontSize: 12, color: rejectMsg === "Rejected" ? "var(--good)" : "var(--bad)" }}
        >
          {rejectMsg}
        </span>
      )}
    </div>
  );
}
