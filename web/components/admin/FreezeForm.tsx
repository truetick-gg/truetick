"use client";
import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { adminSetFrozenAction } from "@/app/actions";
import { Button, useConfirm } from "@/components/ui";
import { IconAlert } from "@/components/icons";

// Account freeze/unfreeze (admin-ops, slice 3, Task 8). Freezing stops every
// running server on the account and blocks new starts/creates (enforced
// server-side, adminSetFrozenAction → internal/api admin ops) — the reason is
// mandatory (client-validated here, the backend re-validates too) so a freeze
// always carries an audit trail, surfaced back via AdminAccount.frozenReason
// and the owner-facing suspended banner (Task 7/8).
export function FreezeForm({
  accountId,
  frozen,
  frozenReason,
}: {
  accountId: string;
  frozen: boolean;
  frozenReason: string;
}) {
  const [reason, setReason] = useState("");
  const [pending, start] = useTransition();
  const [msg, setMsg] = useState("");
  const [stopped, setStopped] = useState<number | null>(null);
  const router = useRouter();
  const confirm = useConfirm();

  async function handleFreeze() {
    const trimmed = reason.trim();
    if (!trimmed) return;
    const ok = await confirm({
      tone: "danger",
      icon: <IconAlert size={16} />,
      title: "Freeze account?",
      body: "This stops every running server on the account and blocks new starts or server creates until unfrozen.",
      confirmLabel: "Freeze account",
      busyLabel: "Freezing…",
    });
    if (!ok) return;
    start(async () => {
      const r = await adminSetFrozenAction(accountId, true, trimmed);
      setMsg(r.error ?? "");
      if (!r.error) {
        setStopped(r.serversStopped ?? 0);
        router.refresh();
      }
    });
  }

  async function handleUnfreeze() {
    const ok = await confirm({
      tone: "default",
      icon: <IconAlert size={16} />,
      title: "Unfreeze account?",
      body: "The account regains the ability to start servers and create new ones.",
      confirmLabel: "Unfreeze",
      busyLabel: "Unfreezing…",
    });
    if (!ok) return;
    start(async () => {
      const r = await adminSetFrozenAction(accountId, false, "");
      setMsg(r.error ?? "");
      if (!r.error) {
        setStopped(null);
        router.refresh();
      }
    });
  }

  if (frozen) {
    // No standalone "FROZEN — reason" line here (Finding 5, final whole-branch
    // review): the account page already renders that badge above the fold
    // near the header, right next to this control — repeating it here was
    // pure duplication.
    return (
      <div className="mono" style={{ marginTop: 12 }}>
        <Button variant="danger" disabled={pending} busy={pending} busyLabel="Unfreezing…" onClick={handleUnfreeze}>
          Unfreeze
        </Button>
        {msg && (
          <p className="fs-sm" role="alert" style={{ color: "var(--bad)", margin: "8px 0 0"}}>
            {msg}
          </p>
        )}
        {/* Finding 4 (final whole-branch review): this used to render only in
            the unfrozen branch below, but a successful freeze immediately
            calls router.refresh(), which re-fetches the account server-side
            and flips `frozen` to true — flipping straight into THIS branch
            before the operator ever saw the count. Component state survives
            router.refresh() (client component), so rendering it here too
            makes the confirmation actually visible. */}
        {stopped !== null && (
          <p className="fs-sm" style={{ color: "var(--text-mute)", margin: "8px 0 0"}}>
            {stopped} server{stopped === 1 ? "" : "s"} stopped
          </p>
        )}
      </div>
    );
  }

  return (
    <div className="mono" style={{ display: "flex", gap: 8, alignItems: "center", marginTop: 12, flexWrap: "wrap" }}>
      <input
        className="field"
        style={{ width: 260 }}
        value={reason}
        onChange={(e) => setReason(e.target.value)}
        placeholder="Reason (required)"
        disabled={pending}
        aria-label="Freeze reason"
      />
      <Button variant="danger" disabled={pending || !reason.trim()} busy={pending} busyLabel="Freezing…" onClick={handleFreeze}>
        Freeze account
      </Button>
      {msg && (
        <p className="fs-sm" role="alert" style={{ color: "var(--bad)", margin: 0}}>
          {msg}
        </p>
      )}
      {stopped !== null && (
        <p className="fs-sm" style={{ color: "var(--text-mute)", margin: 0}}>
          {stopped} server{stopped === 1 ? "" : "s"} stopped
        </p>
      )}
    </div>
  );
}
