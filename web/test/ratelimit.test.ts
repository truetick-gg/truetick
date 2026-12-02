import { describe, it, expect, beforeEach } from "vitest";
import { rateLimit, peekRateLimit, _resetRateLimits, _bucketCount as bucketCount, SWEEP_INTERVAL_MS } from "../lib/ratelimit";

describe("rateLimit", () => {
  beforeEach(() => {
    _resetRateLimits();
  });

  it("allows up to limit calls within window", () => {
    const key = "test:ip";
    const limit = 3;
    const windowMs = 1000;
    const now = 100000;

    for (let i = 0; i < limit; i++) {
      const result = rateLimit(key, limit, windowMs, now);
      expect(result.ok).toBe(true);
      expect(result.retryAfterMs).toBe(0);
    }

    // Next call should be rejected
    const result = rateLimit(key, limit, windowMs, now);
    expect(result.ok).toBe(false);
    expect(result.retryAfterMs).toBeGreaterThan(0);
  });

  it("resets after window expires", () => {
    const key = "test:ip";
    const limit = 2;
    const windowMs = 1000;
    const now1 = 100000;

    // Use up all limit calls
    rateLimit(key, limit, windowMs, now1);
    rateLimit(key, limit, windowMs, now1);

    // Next call within window is rejected
    let result = rateLimit(key, limit, windowMs, now1);
    expect(result.ok).toBe(false);

    // After window expires, should be allowed again
    const now2 = now1 + windowMs + 1;
    result = rateLimit(key, limit, windowMs, now2);
    expect(result.ok).toBe(true);
  });

  it("treats different keys independently", () => {
    const limit = 1;
    const windowMs = 1000;
    const now = 100000;

    const result1 = rateLimit("key1", limit, windowMs, now);
    expect(result1.ok).toBe(true);

    const result2 = rateLimit("key2", limit, windowMs, now);
    expect(result2.ok).toBe(true);

    // key1 should be rejected
    const result3 = rateLimit("key1", limit, windowMs, now);
    expect(result3.ok).toBe(false);

    // key2 should also be rejected
    const result4 = rateLimit("key2", limit, windowMs, now);
    expect(result4.ok).toBe(false);
  });

  it("calculates correct retryAfterMs", () => {
    const key = "test:ip";
    const limit = 1;
    const windowMs = 5000;
    const now = 100000;

    rateLimit(key, limit, windowMs, now);

    const result = rateLimit(key, limit, windowMs, now);
    expect(result.ok).toBe(false);
    expect(result.retryAfterMs).toBe(windowMs); // exact remaining window at time `now`
  });

  it("sweeps expired buckets to keep the map bounded", () => {
    const windowMs = 1000;
    const now = 100000;
    const MAX = 50_000;

    // Insert MAX expired entries (each its own key, all in the same already-passed
    // window relative to a later `now`).
    for (let i = 0; i < MAX; i++) {
      rateLimit(`k:${i}`, 1, windowMs, now);
    }

    // One more insertion at a time AFTER every prior bucket has expired should
    // trigger the sweep (size >= MAX_BUCKETS) and drop the expired entries.
    const later = now + windowMs + 1;
    const result = rateLimit("k:new", 1, windowMs, later);
    expect(result.ok).toBe(true);

    // The map dropped the 50k expired buckets; only the fresh one remains. We can
    // verify indirectly: a previously-inserted (now-swept) key is treated as new.
    const reuse = rateLimit("k:0", 1, windowMs, later);
    expect(reuse.ok).toBe(true); // would be false if its old expired bucket lingered with count>=limit
  });

  it("reclaims expired buckets via the time-bounded periodic sweep (no 50k needed)", () => {
    const windowMs = 1000;
    const now = 100000;

    // A handful of buckets, all expiring at now+windowMs.
    for (let i = 0; i < 100; i++) rateLimit(`stale:${i}`, 1, windowMs, now);
    expect(bucketCount()).toBe(100);

    // Advance past expiry but NOT past the sweep interval — no full sweep yet.
    const justExpired = now + windowMs + 1;
    rateLimit("trigger:a", 1, windowMs, justExpired);
    // Touched key inserted; stale ones may or may not be gone yet depending on
    // interval, but they MUST still be present right after expiry within the
    // sweep window. (101 = 100 stale + the new trigger.)
    expect(bucketCount()).toBe(101);

    // Now advance past the sweep interval and trigger one more operation.
    const afterSweep = now + SWEEP_INTERVAL_MS + windowMs + 1;
    rateLimit("trigger:b", 1, windowMs, afterSweep);

    // All 100 stale buckets AND the (now-expired) trigger:a are reclaimed; only
    // trigger:b remains live.
    expect(bucketCount()).toBe(1);
  });

  it("periodic sweep does not drop still-live buckets", () => {
    const windowMs = SWEEP_INTERVAL_MS * 4; // outlives the sweep interval
    const now = 100000;

    rateLimit("live:1", 5, windowMs, now);
    rateLimit("live:2", 5, windowMs, now);

    // Trigger a sweep well past the interval but still inside the live window.
    const afterSweep = now + SWEEP_INTERVAL_MS + 1;
    rateLimit("trigger", 1, windowMs, afterSweep);

    // live:1 and live:2 are not expired yet, so they survive the sweep.
    expect(bucketCount()).toBe(3);
  });
});

describe("peekRateLimit", () => {
  beforeEach(() => {
    _resetRateLimits();
  });

  it("does not consume the budget", () => {
    const key = "peek:email";
    const limit = 3;
    const windowMs = 1000;
    const now = 100000;

    // Peek many more times than the limit — still ok, because peek never increments.
    for (let i = 0; i < limit + 5; i++) {
      expect(peekRateLimit(key, limit, windowMs, now).ok).toBe(true);
    }

    // A real rateLimit call increments; after `limit` of them the bucket is full
    // and both rateLimit and peek report not-ok.
    for (let i = 0; i < limit; i++) {
      expect(rateLimit(key, limit, windowMs, now).ok).toBe(true);
    }
    expect(rateLimit(key, limit, windowMs, now).ok).toBe(false);
    expect(peekRateLimit(key, limit, windowMs, now).ok).toBe(false);
  });
});
