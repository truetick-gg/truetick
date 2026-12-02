"use client";
import { useState, useTransition } from "react";
import { adminDisablePromoAction, adminDeletePromoAction } from "@/app/actions";

// Row actions for the admin promo table. Disable is offered while the code is
// live; Delete only for codes with zero redemptions (used codes are kept for
// audit and the API refuses to delete them). Delete uses a two-click inline
// confirm rather than a native dialog.
export function PromoRowActions({ code, used, disabled }: { code: string; used: number; disabled: boolean }) {
  const [msg, setMsg] = useState("");
  const [confirmDel, setConfirmDel] = useState(false);
  const [pending, start] = useTransition();

  function disable() {
    setMsg("");
    start(async () => {
      const r = await adminDisablePromoAction(code);
      if (r.error) setMsg(r.error);
    });
  }

  function del() {
    if (!confirmDel) {
      setConfirmDel(true);
      return;
    }
    setMsg("");
    start(async () => {
      const r = await adminDeletePromoAction(code);
      if (r.error) {
        setMsg(r.error);
        setConfirmDel(false);
      }
    });
  }

  return (
    <span style={{ display: "inline-flex", gap: 8, alignItems: "center" }}>
      {!disabled && (
        <button className="btn btn-ghost fs-xs"
          type="button"
          onClick={disable}
          disabled={pending}
          style={{ padding: "2px 8px" }}>
          Disable
        </button>
      )}
      {used === 0 && (
        <button
          className={confirmDel ? "btn btn-danger" : "btn btn-ghost"}
          type="button"
          onClick={del}
          onBlur={() => setConfirmDel(false)}
          disabled={pending}
          style={{ fontSize: 12, padding: "2px 8px" }}
        >
          {confirmDel ? "Confirm delete?" : "Delete"}
        </button>
      )}
      {msg && <span className="fs-xs" style={{ color: "var(--bad)" }}>{msg}</span>}
    </span>
  );
}
