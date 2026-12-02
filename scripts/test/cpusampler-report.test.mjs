import test from "node:test";
import assert from "node:assert/strict";
import { parseCsv, dedupe, throttleDeltas, percentile, tierOf, primeTime, aggregate } from "../cpusampler-report.mjs";

const csv = `ts,name,cpu_pct,mem_raw,mem_pct,nr_periods,nr_throttled,throttled_usec,cpu_max
2026-08-10T18:00:00Z,mc_a,50.0,1GiB,10,100,0,0,200000 100000
2026-08-10T18:00:00Z,mc_a,50.0,1GiB,10,100,0,0,200000 100000
2026-08-10T18:00:32Z,mc_a,150.0,1GiB,10,200,10,500000,200000 100000
2026-08-10T18:00:00Z,mc_b,10.0,1GiB,10,100,0,0,100000 100000
2026-08-10T18:00:32Z,mc_b,20.0,1GiB,10,200,0,0,100000 100000
2026-08-10T03:00:00Z,mc_b,90.0,1GiB,10,300,0,0,100000 100000
`;

test("parseCsv + dedupe drop exact duplicate (ts,name) rows", () => {
  const rows = dedupe(parseCsv(csv));
  assert.equal(rows.length, 5);
  assert.equal(rows[0].name, "mc_a");
  assert.equal(rows[0].cpuPct, 50);
});

test("throttleDeltas: Δthrottled/Δperiods between consecutive rows of one container", () => {
  const rows = dedupe(parseCsv(csv));
  const d = throttleDeltas(rows);
  // mc_a: (10-0)/(200-100) = 0.10 ; mc_b: 0 and 0
  assert.deepEqual(d.map(x => [x.name, +x.throttleFrac.toFixed(2)]), [["mc_a", 0.10], ["mc_b", 0], ["mc_b", 0]]);
  // Δperiods is carried out so callers can weight the ratio by the CFS
  // periods it covers instead of averaging per-pair ratios.
  assert.deepEqual(d.map(x => x.dp), [100, 100, 100]);
});

test("aggregate: the throttle column is weighted by Δperiods, not a mean of per-pair ratios", () => {
  // One container, two pairs of very different length: a short pair fully
  // throttled (Δperiods 10, Δthrottled 10 -> ratio 1.0) and a long clean one
  // (Δperiods 990, Δthrottled 0 -> ratio 0). Mean-of-ratios would say 50 %;
  // the honest reading of "% of CFS periods throttled" is 10/1000 = 1 %.
  const rows = [
    { ts: new Date("2026-08-10T18:00:00Z"), name: "mc_w", cpuPct: 10, periods: 0, throttled: 0 },
    { ts: new Date("2026-08-10T18:00:32Z"), name: "mc_w", cpuPct: 10, periods: 10, throttled: 10 },
    { ts: new Date("2026-08-10T18:01:04Z"), name: "mc_w", cpuPct: 10, periods: 1000, throttled: 10 },
  ];
  const servers = new Map([["w", { ramMb: 8192, plan: "flat", region: "eu", node: "eu-1" }]]);
  const agg = aggregate(rows, servers, { node: "eu-1", region: "eu" });
  assert.equal(+agg.tiers.get(8192).throttlePct.toFixed(4), 1.0);
});

test("aggregate: `node` is the per-tick Σ stats object, not the alias (no duplicate key)", () => {
  const rows = dedupe(parseCsv(csv));
  const servers = new Map([["a", { ramMb: 16384, plan: "flat", region: "eu", node: "eu-1" }]]);
  const agg = aggregate(rows, servers, { node: "eu-1", region: "eu" });
  assert.equal(agg.node.name, "eu-1");
  assert.equal(typeof agg.node.samples, "number");
});

test("percentile is nearest-rank on a sorted copy", () => {
  assert.equal(percentile([1, 2, 3, 4, 5], 50), 3);
  assert.equal(percentile([1, 2, 3, 4, 5], 95), 5);
  assert.equal(percentile([], 95), null);
});

test("tierOf rounds RAM up to the first tier >= ramMb", () => {
  assert.equal(tierOf(6144), 8192);
  assert.equal(tierOf(16384), 16384);
  assert.equal(tierOf(2048), 2048);
});

test("primeTime: eu 17-23 UTC, na 23-05 UTC", () => {
  assert.equal(primeTime("eu", new Date("2026-08-10T18:00:00Z")), true);
  assert.equal(primeTime("eu", new Date("2026-08-10T03:00:00Z")), false);
  assert.equal(primeTime("na", new Date("2026-08-10T03:00:00Z")), true);
  assert.equal(primeTime("na", new Date("2026-08-10T18:00:00Z")), false);
});

test("aggregate groups per tier and per node Σ per tick", () => {
  const rows = dedupe(parseCsv(csv));
  const servers = new Map([["a", { ramMb: 16384, plan: "flat", region: "eu", node: "eu-1" }], ["b", { ramMb: 4096, plan: "flat", region: "eu", node: "eu-1" }]]);
  const agg = aggregate(rows, servers, { node: "eu-1", region: "eu" });
  assert.equal(agg.tiers.get(16384).all.samples, 2);
  assert.equal(agg.tiers.get(16384).all.p95Cores, 1.5);
  assert.equal(agg.tiers.get(4096).prime.samples, 2); // 18:00 rows only
  // node Σ per tick: 18:00:00 → 0.5+0.1 = 0.6 cores ; 18:00:32 → 1.5+0.2 = 1.7 ; 03:00 → 0.9
  assert.equal(agg.node.maxCores, 1.7);
});

// Real harvest CSVs write `ts` as `date +%s` epoch seconds (verified: `head -2`
// of harvest/dedic/stats.csv → `1784917837,mc_...`), not the ISO strings above.
// parseCsv already special-cases a plain-digit ts as epoch seconds; this test
// pins that behaviour against the actual on-disk format.
const epochCsv = `ts,name,cpu_pct,mem_raw,mem_pct,nr_periods,nr_throttled,throttled_usec,cpu_max
1784917837,mc_elmtest-truetick-gg,7.20,2.979GiB/8GiB,37.24,3132,423,57228233,200000/100000
1784917869,mc_elmtest-truetick-gg,8.10,2.979GiB/8GiB,37.30,3140,423,57228233,200000/100000
`;

test("parseCsv accepts epoch-seconds ts (real harvest format)", () => {
  const rows = dedupe(parseCsv(epochCsv));
  assert.equal(rows.length, 2);
  assert.equal(rows[0].name, "mc_elmtest-truetick-gg");
  assert.equal(rows[0].cpuPct, 7.2);
  assert.equal(rows[0].ts.getTime(), 1784917837 * 1000);
});

test("aggregate doesn't stack-overflow on a tier with hundreds of thousands of samples", () => {
  // Real harvest CSVs are ~1.2M rows across six nodes; a single tier's `cores`
  // array is large enough that Math.max(...cores) blows V8's call-stack /
  // argument-count limit. Pin the loop-based max against a synthetic array
  // well past that threshold (V8's limit is ~65536 args).
  const n = 200_000;
  const rows = [];
  for (let i = 0; i < n; i++) {
    rows.push({ ts: new Date(Date.UTC(2026, 7, 10, 10, 0, i % 60)), name: "mc_big", cpuPct: (i % 300) / 10, periods: i, throttled: 0 });
  }
  const servers = new Map([["big", { ramMb: 16384, plan: "flat", region: "eu", node: "eu-1" }]]);
  const agg = aggregate(rows, servers, { node: "eu-1", region: "eu" });
  const t = agg.tiers.get(16384);
  assert.equal(t.all.samples, n);
  assert.equal(t.all.maxCores, 0.299); // max cpu_pct 29.9 / 100
});

test("aggregate: serverDist gives the per-SERVER prime p95 spread per tier, not the sample-pooled one", () => {
  // The pooled per-tier p95 (agg.tiers) is dominated by whichever servers
  // happen to sample the most while pinned at their cap. serverDist answers
  // "how many servers, where's the median one, how many sit at cap" instead.
  // 3 servers, one tier (8 GB, baseline 1.0 -> cap 2.0): two idle at 0.05
  // cores, one pinned at 1.99 (>= 0.95 * cap = 1.9 -> counts as "at cap").
  const primeTs = "2026-08-10T18:00:00Z"; // 18:00 UTC is eu prime time
  const rows = [
    { ts: new Date(primeTs), name: "mc_x", cpuPct: 5.0, periods: 100, throttled: 0 },
    { ts: new Date(primeTs), name: "mc_y", cpuPct: 5.0, periods: 100, throttled: 0 },
    { ts: new Date(primeTs), name: "mc_z", cpuPct: 199.0, periods: 100, throttled: 0 },
  ];
  const servers = new Map([
    ["x", { ramMb: 8192, plan: "flat", region: "eu", node: "eu-1" }],
    ["y", { ramMb: 8192, plan: "flat", region: "eu", node: "eu-1" }],
    ["z", { ramMb: 8192, plan: "flat", region: "eu", node: "eu-1" }],
  ]);
  const agg = aggregate(rows, servers, { node: "eu-1", region: "eu" }, { minSamples: 1 });
  const d = agg.serverDist.get(8192);
  assert.equal(d.servers, 3);
  assert.equal(d.medianP95, 0.05);
  assert.equal(d.atCap, 1);
});
