"use client";
import { useState, useTransition } from "react";
import { resendVerificationAction } from "@/app/actions";

// The Resend button + inline result message, shared by VerifyBanner (the
// dashboard-wide, build-flag-gated notice) and /dashboard/earn's own
// unconditional warning — same rate-limited server action, same "path to
// confirm" either place shows it.
export function ResendVerifyControl() {
  const [pending, startTransition] = useTransition();
  const [msg, setMsg] = useState<string | null>(null);
  const [sent, setSent] = useState(false);

  function resend() {
    setMsg(null);
    startTransition(async () => {
      const r = await resendVerificationAction();
      if (r.ok) {
        setSent(true);
        setMsg("Sent. Check your inbox.");
      } else {
        setMsg(r.error ?? "Could not send right now.");
      }
    });
  }

  return (
    <>
      <button
        type="button"
        onClick={resend}
        disabled={pending || sent} className="btn btn-ghost fs-sm"
        style={{ padding: "6px 12px"}}>
        {pending ? "Sending…" : "Resend"}
      </button>
      {msg && <span style={{ color: "var(--text-mute)" }}>{msg}</span>}
    </>
  );
}
