// Self-hosted standalone Next derives req.url's origin from the internal bind
// address (localhost:3000), not the public Host header — any absolute redirect
// built from req.url leaks localhost to the user (seen live: the email-verify
// success redirect). Rebuild the public origin from the proxy headers,
// restricted to the DNS zone we own (ADR-0019) so a forged Host header
// can't turn our redirects into an open redirect.
export const CANONICAL_HOST = "truetick.gg";

// Trust is decided by DNS zone, not by a list of hostnames. The list version
// shipped without dev.truetick.gg in it, so every environment that was not
// production collapsed to production: https://dev.truetick.gg/dashboard
// answered 307 -> https://truetick.gg/login, and a DEV visitor arrived on the
// live panel holding real customer servers (2026-08-31).
//
// A zone rule cannot drift that way — a new environment (eu., staging.) is
// covered the day its DNS exists, with nothing to remember. It is deliberately
// NOT read from an env var: this module is imported by middleware, which runs
// on the edge runtime where Next inlines process.env at build time, and the
// image is built by CI with only NEXT_PUBLIC_* passed as build args — a
// DOMAIN-based fix would be undefined in exactly the code path that broke.
//
// ADR-0019's property is preserved: a forged Host header can still only ever
// send a visitor to a name inside the zone we control, never off-site.
const LOCAL_HOSTS = new Set(["localhost:3000", "127.0.0.1:3000"]);

// Hostname grammar, no port and no userinfo: a public host that arrives with
// either is not one of ours. Anchored, so "truetick.gg.evil.com" and
// "eviltruetick.gg" fail the zone test below rather than sneaking past a bare
// endsWith("truetick.gg").
const HOSTNAME = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$/;

function isOwnZone(raw: string): boolean {
  return HOSTNAME.test(raw) && (raw === CANONICAL_HOST || raw.endsWith(`.${CANONICAL_HOST}`));
}

// fallbackHost/fallbackProto come from the request URL — only used when the
// proxy headers are absent (direct dev access), and still allowlisted.
export function publicOrigin(headers: Headers, fallbackHost: string, fallbackProto: string): string {
  const raw = (headers.get("x-forwarded-host") ?? headers.get("host") ?? fallbackHost).toLowerCase();
  const host = isOwnZone(raw) || LOCAL_HOSTS.has(raw) ? raw : CANONICAL_HOST;
  const local = host.startsWith("localhost") || host.startsWith("127.");
  // A public host is always https (Caddy terminates TLS); the request-URL proto
  // only matters for direct dev access where there is no proxy at all.
  const proto = host !== raw ? "https" : headers.get("x-forwarded-proto") ?? (local ? fallbackProto : "https");
  return `${proto}://${host}`;
}
