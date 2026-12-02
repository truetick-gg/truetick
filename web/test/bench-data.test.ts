import { describe, it, expect } from "vitest";
import { benchRun, arm, oversellRatio, armLabel } from "@/lib/bench";

// The benchmark numbers the public page prints. The harness and its raw
// result were not published with this repository; these checks guard the copy.
describe("bench data copy", () => {
  it("carries the provenance a citation needs", () => {
    const m = benchRun.manifest;
    expect(m.capturedAt).toMatch(/^\d{4}-\d{2}-\d{2}T/);
    expect(m.box.cpuModel).toBeTruthy();
    expect(m.box.kernel).toBeTruthy();
    // образ пиннится по digest, иначе «воспроизводимо» — пустое слово
    expect(m.image).toContain("@sha256:");
    expect(m.mcVersion).toBeTruthy();
    expect(m.seed).toBeTruthy();
  });

  it("proves the load was real and stationary — equal entity counts at all three checkpoints", () => {
    const counts = benchRun.manifest.entityCounts;
    const seeded = benchRun.manifest.load.count;
    for (const [armId, servers] of Object.entries(counts)) {
      for (const [server, c] of Object.entries(servers)) {
        expect(c.afterSeed, `${armId}/${server} afterSeed`).toBe(seeded);
        expect(c.afterWarmup, `${armId}/${server} afterWarmup`).toBe(seeded);
        expect(c.afterSampling, `${armId}/${server} afterSampling`).toBe(seeded);
      }
    }
  });
});

describe("derived numbers", () => {
  it("finds an arm by id and exposes its measured stats", () => {
    const d = arm("dedicated");
    expect(d.servers).toBe(1);
    expect(d.stats.msptAvg).toBeGreaterThan(0);
    expect(d.stats.tpsAvg).toBeGreaterThan(0);
  });

  it("throws on an unknown arm rather than rendering a blank number", () => {
    expect(() => arm("nope")).toThrow(/unknown arm/i);
  });

  // Отношение считается из данных. Захардкоженное «3.30×» пережило бы
  // перезамер и стало бы ложью в тот момент, когда обновят result.json.
  it("computes the oversubscribed:dedicated tick-cost ratio from the data", () => {
    const expected = arm("oversubscribed").stats.msptAvg / arm("dedicated").stats.msptAvg;
    expect(oversellRatio()).toBeCloseTo(expected, 10);
  });

  it("labels an arm by how many servers shared the pinned CPU", () => {
    expect(armLabel(arm("dedicated"))).toBe("1 server on the pinned thread");
    expect(armLabel(arm("oversubscribed"))).toBe("3 servers on the same thread");
  });
});
