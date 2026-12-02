"use client";

import { Button } from "@/components/ui";
import { isSessionCheckUnavailable } from "@/lib/session-check";
import { useAutoRetry, useErrorSeries, useRefreshRetry } from "@/lib/useErrorRetry";

// Dashboard error boundary (pnl-03). It sits INSIDE app/dashboard/layout.tsx,
// so the navbar and the Support widget stay on screen; before it existed the
// root app/error.tsx caught every dashboard failure and replaced the whole
// panel. The usual trigger is a LivePoller refresh landing while the
// control-plane restarts on a deploy — and LivePoller lives inside the page
// this boundary replaced — so the boundary retries on its own (useAutoRetry)
// as well as on the button, and each retry fetches a fresh payload
// (useRefreshRetry) instead of replaying the one that failed.
//
// Copy states only what this component knows: an error reached this page —
// while it loaded or refreshed, or from an action run inside a transition
// (Console's command), where the page HAD loaded — and, for
// SessionCheckUnavailable, recognised by digest because Next redacts the
// message in production, that the sign-in check got no answer and the cookie
// was kept. It cannot know whether a server or its data was touched, so it
// says nothing about that. The automatic retry only reloads the page — it
// never repeats a failed action — so its line says "reloading this page",
// not "trying again".
export default function DashboardError({ error, reset }: { error: Error & { digest?: string }; reset: () => void }) {
  const { retry, pending } = useRefreshRetry(reset);
  const auto = useAutoRetry(retry);
  const sessionCheck = isSessionCheckUnavailable(error);
  // Sentry gets a client-side error once per series; a server one has been
  // reported through onRequestError already.
  useErrorSeries(error);

  return (
    <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60 }}>
      <div className="block" role="alert" style={{ maxWidth: 620, padding: 24 }}>
        <h1 className="section-title" style={{ margin: "0 0 12px" }}>
          {sessionCheck ? "We couldn't verify your session" : "Something went wrong"}
        </h1>
        <p style={{ color: "var(--text-dim)", margin: "0 0 12px" }}>
          {sessionCheck
            ? "Our servers didn't confirm your sign-in just now, so we stopped here instead of guessing. You haven't been signed out."
            : `This page hit an error while loading or updating. If it keeps happening, message Support${error.digest ? " and include the error id below" : ""}.`}
        </p>
        {auto !== "done" && (
          <p aria-live="polite" className="mono fs-xs" style={{ color: "var(--text-mute)", margin: "0 0 12px" }}>
            {auto === "offline" ? "You're offline. We'll reload this page when your connection is back." : "Reloading this page automatically…"}
          </p>
        )}
        {!sessionCheck && error.digest && (
          <p className="mono fs-xs" style={{ color: "var(--text-mute)", margin: "0 0 16px" }}>
            error id: {error.digest}
          </p>
        )}
        <Button variant="primary" busy={pending} busyLabel="Reloading…" onClick={retry}>
          Try again
        </Button>
      </div>
    </main>
  );
}
