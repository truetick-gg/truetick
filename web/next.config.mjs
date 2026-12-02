// Resolved at BUILD time and frozen into routes-manifest.json (override via build arg if topology changes).
import { withSentryConfig } from "@sentry/nextjs";

const umami = process.env.UMAMI_INTERNAL_URL || "http://127.0.0.1:3001";

const nextConfig = {
  reactStrictMode: true,
  output: "standalone",
  // first-party proxy for Umami: the tracking script and its beacon go through our origin,
  // which ad-blockers don't filter (gamer audience = heavy uBlock usage)
  async rewrites() {
    return [
      { source: "/t.js", destination: `${umami}/script.js` },
      // reserves /api/send — a Next route at app/api/send would be silently shadowed by this rewrite
      { source: "/api/send", destination: `${umami}/api/send` },
    ];
  },
  async redirects() {
    // /features was a duplicate of the landing #features section (no unique
    // content, no editorial inbound links). Send direct hits + old links to
    // the section. Frozen into routes-manifest at build (see rewrites note).
    return [
      { source: "/features", destination: "/#features", permanent: true },
      // Only /minecraft-server-hosting/<core> pages exist; the bare parent 404'd
      // (measured 2026-09-24). A hub listing one core would be a thin page
      // competing with "/" for the head term, so send it home instead.
      { source: "/minecraft-server-hosting", destination: "/", permanent: true },
    ];
  },
  // Security headers (L-6). These are safe to enforce — they restrict framing and
  // MIME-sniffing, not resource loading, so they can't break the app. A full
  // resource CSP (script-src/connect-src/…) is a follow-up (needs an app run to
  // enumerate sources; start it Report-Only); for now CSP carries only the
  // clickjacking control (frame-ancestors), which mirrors X-Frame-Options.
  async headers() {
    return [
      {
        source: "/:path*",
        headers: [
          { key: "X-Frame-Options", value: "DENY" },
          { key: "X-Content-Type-Options", value: "nosniff" },
          { key: "Referrer-Policy", value: "strict-origin-when-cross-origin" },
          // HSTS is ignored by browsers over plain http (dev), applied over https (prod behind Caddy).
          { key: "Strict-Transport-Security", value: "max-age=63072000; includeSubDomains; preload" },
          { key: "Content-Security-Policy", value: "frame-ancestors 'none'" },
        ],
      },
    ];
  },
};

// Sentry (ADR-0030): the runtime SDK self-gates on NEXT_PUBLIC_SENTRY_DSN, so this
// wrapper is safe to apply unconditionally. Source-map upload only runs when
// SENTRY_AUTH_TOKEN is present at build (CI secret); without it the build still
// succeeds, just without uploaded maps.
export default withSentryConfig(nextConfig, {
  org: process.env.SENTRY_ORG,
  project: process.env.SENTRY_PROJECT,
  authToken: process.env.SENTRY_AUTH_TOKEN,
  silent: true,
  sourcemaps: { disable: !process.env.SENTRY_AUTH_TOKEN },
  disableLogger: true,
  widenClientFileUpload: true,
});
