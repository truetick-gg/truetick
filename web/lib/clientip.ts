import { headers } from "next/headers";

// Number of trusted reverse-proxy hops that APPEND to X-Forwarded-For. Each such
// proxy adds the real TCP-peer IP it saw, so the trustworthy client IP is the
// entry `trustedHops` from the RIGHT — everything further left is
// attacker-controlled and must not be used for rate-limit keys. Default 1 =
// exactly one trusted proxy (Caddy, per compose.prod.yml). Raise to 2 if a CDN
// is ever placed in front of Caddy, etc. Invalid/missing/non-positive → 1.
function trustedHops(): number {
  const raw = process.env.XFF_TRUSTED_HOPS;
  if (!raw) return 1;
  const n = Number.parseInt(raw, 10);
  return Number.isFinite(n) && n > 0 ? n : 1;
}

// Real client IP behind `trustedHops` trusted reverse proxies. Falls back to
// x-real-ip then a constant bucket if absent (dev), so the limiter still
// functions.
export async function clientIp(): Promise<string> {
  const h = await headers();
  const xff = h.get("x-forwarded-for");
  if (xff) {
    const parts = xff.split(",");
    const idx = parts.length - trustedHops();
    // Only trust the chosen hop if the list is long enough; otherwise the header
    // was forged shorter than our proxy chain — fall through to the safe defaults.
    if (idx >= 0) return parts[idx].trim();
  }
  return h.get("x-real-ip")?.trim() || "local";
}
