// Next.js instrumentation hook (ADR-0030): loads the right Sentry config per
// runtime and forwards nested React Server Component render errors to Sentry.
// All inert without NEXT_PUBLIC_SENTRY_DSN (the config files self-gate).
import * as Sentry from "@sentry/nextjs";

export async function register() {
  if (process.env.NEXT_RUNTIME === "nodejs") {
    await import("./sentry.server.config");
  }
  if (process.env.NEXT_RUNTIME === "edge") {
    await import("./sentry.edge.config");
  }
}

export const onRequestError = Sentry.captureRequestError;
