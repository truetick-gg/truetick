"use client";
import { useSearchParams } from "next/navigation";

import { verifyNotice } from "@/lib/verify-notice";

// Confirmation bar for the logged-in half of the verify flow: /verify refreshes
// the cookie and sends the user to /dashboard?verified=1. The nag banner
// vanishing is the real signal, but "the thing I was told to do is now done" is
// worth stating outright — the whole bug report was that clicking the link
// appeared to do nothing. Layouts don't receive searchParams, hence a client
// component reading them directly.
export function VerifiedNotice() {
  const sp = useSearchParams();
  const notice = verifyNotice({
    verified: sp.get("verified") ?? undefined,
    verify: sp.get("verify") ?? undefined,
  });
  if (!notice) return null;
  const color = notice.kind === "good" ? "var(--good)" : "var(--bad)";
  return (
    <div
      role="status"
      className="mono"
      style={{
        background: `color-mix(in srgb, ${color} 10%, transparent)`,
        borderBottom: `2px solid ${color}`,
        color: "var(--text)",
        fontSize: 13,
        padding: "10px 0",
      }}
    >
      <div className="wrap">{notice.text}</div>
    </div>
  );
}
