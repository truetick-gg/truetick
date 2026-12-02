// Sentry browser init (ADR-0030). Inert without NEXT_PUBLIC_SENTRY_DSN. No session
// replay / tracing — errors only, to stay inside the free tier.
import * as Sentry from "@sentry/nextjs";

const dsn = process.env.NEXT_PUBLIC_SENTRY_DSN;
if (dsn) {
  Sentry.init({
    dsn,
    environment: process.env.NEXT_PUBLIC_SENTRY_ENVIRONMENT ?? "production",
    tracesSampleRate: 0,
  });
}
