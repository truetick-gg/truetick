// Sentry server-side init (ADR-0030). Inert without NEXT_PUBLIC_SENTRY_DSN — the
// DSN is a public ingest key, not a secret, so one var serves client + server.
import * as Sentry from "@sentry/nextjs";

const dsn = process.env.NEXT_PUBLIC_SENTRY_DSN;
if (dsn) {
  Sentry.init({
    dsn,
    environment: process.env.NEXT_PUBLIC_SENTRY_ENVIRONMENT ?? "production",
    tracesSampleRate: 0, // errors only — free-tier friendly
  });
}
