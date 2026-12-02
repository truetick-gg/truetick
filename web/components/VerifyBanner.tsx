"use client";
import { ResendVerifyControl } from "@/components/ResendVerifyControl";

// Mono notice bar shown (build-flag-gated) until the user verifies their email.
// The Resend button hits a rate-limited server action; we surface the result
// inline without navigating away. The button+message pair itself lives in
// ResendVerifyControl so /dashboard/earn's own, differently-styled warning
// (that page gates on verification UNCONDITIONALLY — see that component's
// comment) can offer the identical path to confirm instead of a second,
// hand-rolled resend flow.
export function VerifyBanner({ email }: { email: string }) {
  return (
    <div className="mono fs-sm"
      style={{
        background: "color-mix(in srgb, var(--warn) 10%, transparent)",
        borderBottom: "2px solid var(--warn)",
        color: "var(--text)",
        padding: "10px 0",
      }}>
      <div className="wrap" style={{ display: "flex", alignItems: "center", gap: 12, flexWrap: "wrap" }}>
        <span>
          Verify your email to start servers. We sent a link to <strong>{email}</strong>.
        </span>
        <ResendVerifyControl />
      </div>
    </div>
  );
}
