// web/app/error.tsx
"use client";

import { AuthShell } from "@/components/AuthShell";
import { useErrorSeries, useRefreshRetry } from "@/lib/useErrorRetry";

// Root error boundary: an honest, on-brand failure screen instead of Next's
// default. Dashboard pages have their own boundary inside the dashboard layout
// (app/dashboard/error.tsx); this one catches the rest. "Try again" refreshes
// the route before resetting — reset() alone re-renders the very payload that
// just failed. The copy claims nothing about servers or data, nor that the page
// failed to LOAD: this boundary also catches a form action that threw on a page
// that had loaded, and it cannot know what either touched (it used to promise
// "Your server and your data are not affected", pnl-03).
export default function RootError({ error, reset }: { error: Error & { digest?: string }; reset: () => void }) {
  const { retry, pending } = useRefreshRetry(reset);
  // Server errors carry a digest and instrumentation.ts (onRequestError)
  // reported them already; a client-side one goes to Sentry once per series.
  useErrorSeries(error);

  return (
    <AuthShell>
      <h1 className="section-title">Something broke</h1>
      <p style={{ color: "var(--text-dim)", margin: "16px 0 12px" }}>
        This page hit an error while loading or updating. Try again in a moment.
      </p>
      {error.digest && (
        <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginBottom: 24 }}>
          error id: {error.digest} (mention it if you ping us)
        </p>
      )}
      <div style={{ display: "flex", gap: 12, flexWrap: "wrap" }}>
        <button className="btn btn-primary" onClick={retry} disabled={pending}>{pending ? "Trying…" : "Try again"}</button>
        <a href="/dashboard" className="btn">Back to dashboard</a>
      </div>
    </AuthShell>
  );
}
