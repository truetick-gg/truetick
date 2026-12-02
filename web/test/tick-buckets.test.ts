import { describe, it, expect } from "vitest";
import {
  bucketize, summarizeWindow, readoutText, worstStretchText, windowChips,
} from "@/lib/tick-buckets";
import type { TickMinute } from "@/lib/api";

function minute(over: Partial<TickMinute> & { minute: string }): TickMinute {
  return { tps: 20, msptMean: 10, msptP95: 12, players: 2, lagging: false, samples: 12, ...over };
}
const T0 = Date.parse("2026-08-01T00:00:00Z");
const MIN = 60_000;
function at(i: number): string { return new Date(T0 + i * MIN).toISOString(); }

describe("bucketize", () => {
  it("keeps raw minutes when the window fits the target bucket count", () => {
    const minutes = [minute({ minute: at(0) }), minute({ minute: at(1) })];
    const { buckets, bucketMinutes } = bucketize(minutes, { domainStartMs: T0, domainEndMs: T0 + 60 * MIN });
    expect(bucketMinutes).toBe(1);
    expect(buckets.length).toBe(2);
  });

  it("aggregates a wide window and reports how many minutes each bucket actually measured", () => {
    // 7 days at 720 target buckets -> 14-minute buckets. Only 3 of the first
    // bucket's 14 minutes carry a row; the bucket must SAY so, not imply 14.
    const minutes = [minute({ minute: at(0) }), minute({ minute: at(1) }), minute({ minute: at(2), tps: 12.4 })];
    const { buckets, bucketMinutes } = bucketize(minutes, { domainStartMs: T0, domainEndMs: T0 + 7 * 24 * 60 * MIN });
    expect(bucketMinutes).toBe(14);
    expect(buckets.length).toBe(1);
    expect(buckets[0].minutesExpected).toBe(14);
    expect(buckets[0].minutesMeasured).toBe(3);
    expect(buckets[0].tpsMin).toBeCloseTo(12.4, 5);
    expect(buckets[0].tpsMax).toBeCloseTo(20, 5);
  });

  it("emits no bucket at all where no minute was measured", () => {
    const minutes = [minute({ minute: at(0) }), minute({ minute: at(40) })];
    const { buckets } = bucketize(minutes, { domainStartMs: T0, domainEndMs: T0 + 7 * 24 * 60 * MIN });
    expect(buckets.length).toBe(2);
    expect(buckets[1].startMs - buckets[0].startMs).toBe(2 * 14 * MIN);
  });

  it("weights the mean by how many polls each minute carried", () => {
    const minutes = [
      minute({ minute: at(0), tps: 10, samples: 2 }),
      minute({ minute: at(1), tps: 20, samples: 10 }),
    ];
    const { buckets } = bucketize(minutes, { domainStartMs: T0, domainEndMs: T0 + 7 * 24 * 60 * MIN });
    expect(buckets[0].tpsMean).toBeCloseTo((10 * 2 + 20 * 10) / 12, 5);
  });

  it("leaves p95 absent when no minute in the bucket reported a tail", () => {
    const minutes = [minute({ minute: at(0), msptP95: undefined }), minute({ minute: at(1), msptP95: undefined })];
    const { buckets } = bucketize(minutes, { domainStartMs: T0, domainEndMs: T0 + 7 * 24 * 60 * MIN });
    expect(buckets[0].p95Max).toBeUndefined();
  });

  it("flags a bucket as lagging when ANY of its minutes lagged", () => {
    const minutes = [minute({ minute: at(0) }), minute({ minute: at(1), lagging: true })];
    const { buckets } = bucketize(minutes, { domainStartMs: T0, domainEndMs: T0 + 7 * 24 * 60 * MIN });
    expect(buckets[0].lagging).toBe(true);
  });

  it("rejects data outside the domain when computing measured minutes in trailing buckets (N9: renamed, body pinned a trailing/domain-end case, not a leading one)", () => {
    // 1-minute window with 2 target buckets → 1-minute buckets (ceil(1/2)=1).
    // Bucket 0 [0, 1), Bucket 1 [1, 2), Bucket 2 [2, 3).
    // Data at minutes 0 and 2 fall into buckets 0 and 2 (different buckets).
    // This test pins a different, adjacent behaviour: the upper-bound filter
    // prevents data after the domain from creating phantom buckets entirely past
    // domainEndMs. The test fails without the filter because bucket 2 (entirely
    // past domainEndMs=1) is created when it shouldn't be.
    const minutes = [
      minute({ minute: at(0) }),  // minute 0: inside domain [0, 1)
      minute({ minute: at(2) }),  // minute 2: outside domain entirely
    ];
    const { buckets } = bucketize(minutes, {
      domainStartMs: T0,
      domainEndMs: T0 + 1 * MIN,
      targetBuckets: 2,
    });
    expect(buckets.length).toBe(1);
    // Only bucket 0 should exist; bucket 2 is rejected by the upper-bound filter.
    expect(buckets[0].minutesMeasured).toBe(1);
  });

  it("filters trailing data past domainEndMs — bucket with measured > expected contradiction", () => {
    // 5-minute window with 2 target buckets → 3-minute buckets (ceil(5/2)=3).
    // Bucket 0: minutes [0, 3), Bucket 1: minutes [3, 6).
    // Domain: [0, 5), so bucket 1 has minutes 3-5 raw, but only 3-4 in-domain.
    // minutesExpected for bucket 1 = min(3, round((min(6, 5) - 3) / 1)) = min(3, 2) = 2.
    // Data: at(3), at(4), at(5) — all three fall into bucket 1's raw span.
    // Without the upper-bound filter: all 3 counted → minutesMeasured = 3 > minutesExpected = 2
    // (self-contradicting "3 of 2 minutes measured").
    // With the filter (p.t >= ceilToMinute(domainEndMs)): at(5) is excluded → minutesMeasured = 2.
    const minutes = [
      minute({ minute: at(3) }),  // inside domain [0, 5)
      minute({ minute: at(4) }),  // inside domain
      minute({ minute: at(5) }),  // at domain boundary, excluded by filter
    ];
    const { buckets } = bucketize(minutes, {
      domainStartMs: T0,
      domainEndMs: T0 + 5 * MIN,
      targetBuckets: 2,
    });
    expect(buckets.length).toBe(1);
    expect(buckets[0].minutesExpected).toBe(2);
    expect(buckets[0].minutesMeasured).toBe(2);
    // Invariant: no bucket ever reports measured > expected (the honesty contract).
    for (const b of buckets) {
      expect(b.minutesMeasured).toBeLessThanOrEqual(b.minutesExpected);
    }
  });
});

describe("summarizeWindow — counted on RAW minutes, never on buckets", () => {
  it("counts a one-minute gap that a wide bucket would have swallowed", () => {
    // at(0), at(2): one missing minute in between. At 7d the whole thing is
    // ONE 14-minute bucket — the gap must still be counted.
    const minutes = [minute({ minute: at(0) }), minute({ minute: at(2) })];
    const s = summarizeWindow(minutes, { domainStartMs: T0, domainEndMs: T0 + 3 * MIN });
    expect(s.gaps).toBe(1);
    expect(s.measuredMinutes).toBe(2);
  });

  it("counts lagging and thin minutes", () => {
    const minutes = [
      minute({ minute: at(0), lagging: true }),
      minute({ minute: at(1), samples: 2 }),
      minute({ minute: at(2) }),
    ];
    const s = summarizeWindow(minutes, { domainStartMs: T0, domainEndMs: T0 + 3 * MIN });
    expect(s.laggingMinutes).toBe(1);
    expect(s.thinMinutes).toBe(1);
  });

  it("picks the worst stretch by its lowest measured TPS and reports the players seen there", () => {
    const minutes = [
      minute({ minute: at(0) }),
      minute({ minute: at(1), tps: 17.0, players: 5 }),
      minute({ minute: at(2), tps: 12.4, players: 14, lagging: true }),
      minute({ minute: at(3) }),
      minute({ minute: at(4), tps: 18.5, players: 3 }),
    ];
    const s = summarizeWindow(minutes, { domainStartMs: T0, domainEndMs: T0 + 5 * MIN });
    expect(s.worst).toBeDefined();
    expect(s.worst!.tpsMin).toBeCloseTo(12.4, 5);
    expect(s.worst!.playersMax).toBe(14);
    expect(s.worst!.minutes).toBe(2);
  });

  it("reports no worst stretch when nothing dipped and nothing lagged", () => {
    const minutes = [minute({ minute: at(0) }), minute({ minute: at(1), tps: 19.9 })];
    const s = summarizeWindow(minutes, { domainStartMs: T0, domainEndMs: T0 + 2 * MIN });
    expect(s.worst).toBeUndefined();
  });
});

// B4 (final review): these four fixtures pinned gapsOf's edge-tolerance
// rules through the now-deleted TickHistoryChart component (git show
// <sha>:web/test/tick-history-chart.test.tsx, deleted in the branch's last
// commit). gapsOf itself (and its long comment explaining why) moved to
// this file unchanged in Task 1 — only the DOM-level test that exercised it
// through a component was lost. Restored here as pure summarizeWindow
// tests, so they are shorter: no render(), no windowHours/asOfMs props, just
// domainStartMs/domainEndMs straight through. Values recovered from the
// deleted file's own fixtures, not reinvented.
describe("summarizeWindow — gap edge tolerance (restored, B4)", () => {
  it("flags a real one-minute leading gap that only the minute-boundary-aware rule can see", () => {
    // domainStartMs sits exactly on a minute boundary, and the first real
    // row is exactly one minute later — the case where ceilToMinute's rule
    // and a naive flat-tolerance comparison of raw timestamps disagree. The
    // backend's own `minute >= since` filter means a minute exactly AT
    // domainStartMs would have qualified, so a missing first minute here is
    // a real one-minute gap.
    const domainStartMs = Date.parse("2026-07-31T18:00:00Z");
    const domainEndMs = Date.parse("2026-07-31T18:04:00Z"); // 1m after the last row — no trailing gap
    const minutes = [
      minute({ minute: "2026-07-31T18:01:00Z" }), // minute 18:00 is missing
      minute({ minute: "2026-07-31T18:02:00Z" }),
      minute({ minute: "2026-07-31T18:03:00Z" }),
    ];
    const s = summarizeWindow(minutes, { domainStartMs, domainEndMs });
    expect(s.gaps).toBe(1);
  });

  it("still detects a real three-minute trailing gap, right at the tight edge of the widened tolerance", () => {
    // asOfMs (domainEndMs) is exactly minute-aligned — zero floor bonus, the
    // hardest case for the trailing rule to still catch.
    const domainStartMs = Date.parse("2026-07-31T17:59:40Z");
    const domainEndMs = Date.parse("2026-07-31T18:05:00Z"); // exactly 3m after the last row
    const minutes = [
      minute({ minute: "2026-07-31T18:00:00Z" }),
      minute({ minute: "2026-07-31T18:01:00Z" }),
      minute({ minute: "2026-07-31T18:02:00Z" }),
    ];
    const s = summarizeWindow(minutes, { domainStartMs, domainEndMs });
    expect(s.gaps).toBe(1);
  });

  it("still detects a real ten-minute trailing sleep, not just aggregator lag", () => {
    const domainStartMs = Date.parse("2026-07-31T17:59:40Z");
    const domainEndMs = Date.parse("2026-07-31T18:12:15Z"); // ~10m15s after the last row
    const minutes = [
      minute({ minute: "2026-07-31T18:00:00Z" }),
      minute({ minute: "2026-07-31T18:01:00Z" }),
      minute({ minute: "2026-07-31T18:02:00Z" }),
    ];
    const s = summarizeWindow(minutes, { domainStartMs, domainEndMs });
    expect(s.gaps).toBe(1);
  });

  it("does not fabricate a gap for a healthy server at the worst producible (179s) trailing lag", () => {
    // The aggregator writes a closed minute, so a healthy server's newest
    // row is structurally at least a minute behind "now". 179s is the worst
    // lag this rule still reads as healthy: domainEndMs sits at :59 seconds
    // past its minute (the maximal floor bonus), the one combination that
    // makes 179s pass and 181s the true edge.
    const domainStartMs = Date.parse("2026-07-31T17:59:40Z");
    const domainEndMs = Date.parse("2026-07-31T18:04:59Z"); // 179s (2m59s) behind the last row
    const minutes = [
      minute({ minute: "2026-07-31T18:00:00Z" }),
      minute({ minute: "2026-07-31T18:01:00Z" }),
      minute({ minute: "2026-07-31T18:02:00Z" }),
    ];
    const s = summarizeWindow(minutes, { domainStartMs, domainEndMs });
    expect(s.gaps).toBe(0);
  });
});

describe("copy", () => {
  it("a single-minute readout says nothing about averages", () => {
    const { buckets } = bucketize(
      [minute({ minute: at(0), tps: 12.4, msptP95: 41, players: 14, samples: 11, lagging: true })],
      { domainStartMs: T0, domainEndMs: T0 + 60 * MIN },
    );
    const text = readoutText(buckets[0], 1, 20);
    expect(text).toContain("00:00 UTC");
    expect(text).toContain("TPS 12.4 of 20");
    expect(text).toContain("p95 41.0ms");
    expect(text).toContain("14 players");
    expect(text).toContain("11 polls");
    expect(text).toContain("core said it couldn't keep up");
    expect(text).not.toContain("avg");
  });

  it("an aggregated readout quantifies every number and states the coverage", () => {
    const minutes = [
      minute({ minute: at(0), tps: 20, samples: 10 }),
      minute({ minute: at(1), tps: 12.4, msptP95: 41, players: 14, samples: 10 }),
    ];
    const { buckets, bucketMinutes } = bucketize(minutes, { domainStartMs: T0, domainEndMs: T0 + 7 * 24 * 60 * MIN });
    const text = readoutText(buckets[0], bucketMinutes, 20);
    expect(text).toContain("avg");
    expect(text).toContain("12.4 min");
    expect(text).toContain("p95 41.0ms max");
    expect(text).toContain("2 of 14 minutes measured");
  });

  it("worst-stretch copy states players as a fact, never as a cause", () => {
    const w = { startMs: T0, endMs: T0 + 2 * MIN, minutes: 2, tpsMin: 12.4, playersMax: 14 };
    const text = worstStretchText(w, 20);
    expect(text).toContain("12.4 of 20 TPS at its lowest");
    expect(text).toContain("14 players online");
    expect(text).not.toMatch(/because|caused|due to/i);
  });

  // N4: worstStretchText printed bare HH:MM with no date, same defect
  // TickChart already solves for its own axis edges (the `datedBoth` rule).
  // A stretch crossing UTC midnight, or an all-window stretch on a wide
  // window, reads ambiguous or backwards without the date on both ends.
  it("dates both ends of a worst stretch that crosses a UTC calendar day (N4)", () => {
    const w = {
      startMs: Date.parse("2026-07-31T23:50:00Z"),
      endMs: Date.parse("2026-08-01T00:11:00Z"),
      minutes: 21, tpsMin: 14.2, playersMax: 3,
    };
    const text = worstStretchText(w, 20);
    expect(text).toContain("2026-07-31 23:50");
    expect(text).toContain("2026-08-01 00:11");
  });

  it("does not date a same-day stretch — bare HH:MM stays unambiguous", () => {
    const w = { startMs: T0, endMs: T0 + 2 * MIN, minutes: 2, tpsMin: 12.4, playersMax: 14 };
    const text = worstStretchText(w, 20);
    expect(text).toContain("00:00–00:02 UTC");
    expect(text).not.toMatch(/2026-08-01/);
  });

  it("a healthy window produces no chips at all", () => {
    expect(windowChips({ gaps: 0, gapMidpointsMs: [], laggingMinutes: 0, thinMinutes: 0, measuredMinutes: 60 })).toEqual([]);
  });

  it("chips name only states that occurred", () => {
    const chips = windowChips({ gaps: 2, gapMidpointsMs: [1, 2], laggingMinutes: 9, thinMinutes: 3, measuredMinutes: 60 });
    expect(chips.map((c) => c.label)).toEqual(["lagging 9 min", "2 gaps", "3 thin minutes"]);
    expect(chips[0].tone).toBe("warn");
  });
});
