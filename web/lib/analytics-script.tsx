import Script from "next/script";

function websiteId(): string {
  return process.env.NEXT_PUBLIC_UMAMI_WEBSITE_ID ?? "";
}

/**
 * First-party Umami tag. Renders nothing when no website id is baked in (dev, pre-rollout).
 * Invariant: the dashboard is NOT tracked. Pages mounting this must not be reachable from
 * /dashboard via client-side <Link> navigation — a loaded umami script survives SPA transitions
 * and would start tracking panel routes. All current exits from tracked pages are full navigations.
 */
export function UmamiScript() {
  const id = websiteId();
  if (!id) return null;
  return <Script src="/t.js" data-website-id={id} strategy="afterInteractive" />;
}
