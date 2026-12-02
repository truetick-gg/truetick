"use client";

// Root error boundary (errors thrown in the root layout). Reports to Sentry —
// a no-op when Sentry isn't initialised (no DSN). Regular page errors are still
// handled by the closer app/error.tsx boundary.
import * as Sentry from "@sentry/nextjs";
import { useEffect } from "react";

export default function GlobalError({
  error,
}: {
  error: Error & { digest?: string };
}) {
  useEffect(() => {
    Sentry.captureException(error);
  }, [error]);

  return (
    <html lang="en">
      <body
        style={{
          fontFamily: "system-ui, sans-serif",
          display: "grid",
          placeItems: "center",
          minHeight: "100vh",
          margin: 0,
        }}
      >
        <div style={{ textAlign: "center" }}>
          <h2>Something went wrong.</h2>
          <p>The error has been logged. Please try again.</p>
        </div>
      </body>
    </html>
  );
}
