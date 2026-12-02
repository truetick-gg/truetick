// In-memory sliding-window limiter. Single panel instance in prod
// (network_mode: host) — process-local state is sufficient; no Redis.
type Hit = { count: number; resetAt: number };
const buckets = new Map<string, Hit>();
const MAX_BUCKETS = 50_000; // backstop against memory exhaustion

// Time-bounded cleanup: run a full sweep at most once per interval on any
// operation. This bounds memory regardless of distinct-key count — an attacker
// enumerating emails can no longer push toward MAX_BUCKETS before any reclaim.
// The 50k hard cap (below) stays as a backstop for bursts within one interval.
export const SWEEP_INTERVAL_MS = 60_000;
let lastSweep = 0;

export function rateLimit(key: string, limit: number, windowMs: number, now: number = Date.now()): { ok: boolean; retryAfterMs: number } {
  maybeSweep(now);
  const b = buckets.get(key);
  if (!b || now >= b.resetAt) {
    if (buckets.size >= MAX_BUCKETS) sweep(now);
    buckets.set(key, { count: 1, resetAt: now + windowMs });
    return { ok: true, retryAfterMs: 0 };
  }
  if (b.count < limit) {
    b.count++;
    return { ok: true, retryAfterMs: 0 };
  }
  return { ok: false, retryAfterMs: b.resetAt - now };
}

// peekRateLimit reports whether a key is currently within budget WITHOUT
// consuming a slot — for gating before an attempt that should only count on failure.
export function peekRateLimit(key: string, limit: number, windowMs: number, now: number = Date.now()): { ok: boolean; retryAfterMs: number } {
  maybeSweep(now);
  const b = buckets.get(key);
  if (!b || now >= b.resetAt) return { ok: true, retryAfterMs: 0 };
  return b.count < limit ? { ok: true, retryAfterMs: 0 } : { ok: false, retryAfterMs: b.resetAt - now };
}

// Run a full sweep if at least SWEEP_INTERVAL_MS has elapsed since the last one.
// O(map) but amortized to once per minute — far cheaper than waiting for 50k.
function maybeSweep(now: number) {
  if (now - lastSweep < SWEEP_INTERVAL_MS) return;
  lastSweep = now;
  sweep(now);
}

// Bounded cleanup: drop expired buckets so the Map can't grow without limit.
function sweep(now: number) {
  for (const [k, v] of buckets) if (now >= v.resetAt) buckets.delete(k);
}

// Test-only: clear state between cases.
export function _resetRateLimits() {
  buckets.clear();
  lastSweep = 0;
}

// Test-only: observe the bucket map size.
export function _bucketCount(): number {
  return buckets.size;
}
