"use client";
import { useState, useTransition } from "react";
import { switchAccountAction } from "@/app/actions";

// One-click switch into another account the user belongs to — the same action
// the account menu's switcher calls. On success switchAccountAction
// revalidates /dashboard, so the page re-renders in the new account.
export function SwitchAccountButton({ accountId }: { accountId: string }) {
  const [pending, start] = useTransition();
  const [error, setError] = useState<string | null>(null);
  return (
    <>
      <button
        type="button"
        className="btn btn-sm"
        disabled={pending}
        onClick={() =>
          start(async () => {
            setError(null);
            const r = await switchAccountAction(accountId);
            if (r.error) setError(r.error);
          })
        }
      >
        {pending ? "Switching…" : "Switch"}
      </button>
      {error && <span className="mono fs-sm" role="alert" style={{ color: "var(--bad)" }}>{error}</span>}
    </>
  );
}
