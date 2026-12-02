#!/usr/bin/env node
// scripts/cpusampler-report.mjs — cpusampler CSVs → markdown for the model-B
// calibration (spec 2026-09-09 §3.2). Pure functions are exported for tests;
// `main` only runs when invoked directly.
//
// Usage:
//   node scripts/cpusampler-report.mjs --servers <servers.psv> --out <report.md> \
//        --csv na-1=<path> --csv eu-1=<path> ... [--since 2026-08-01T00:00:00Z]
import { readFileSync, writeFileSync } from "node:fs";

export const TIERS = [2048, 4096, 8192, 16384, 24576, 32768];
export const PRIME = { eu: [17, 23], na: [23, 5] }; // UTC hours [start, end)

// Current deployed baseline (cores) per RAM tier — burst = 2×baseline. Shared
// by the «у потолка» filter and the per-server distribution's «у капа» count
// so both use the same number.
const BASELINE_MAP = { 2048: 0.5, 4096: 1, 8192: 1, 16384: 2, 24576: 3, 32768: 4 };

const fmt = v => (v == null ? "—" : v.toFixed(2));

export function parseCsv(text) {
  const lines = text.split(/\r?\n/).filter(Boolean);
  const out = [];
  for (const line of lines.slice(1)) {
    const c = line.split(",");
    if (c.length < 9) continue;
    const tsRaw = c[0];
    const ts = /^\d+$/.test(tsRaw) ? new Date(Number(tsRaw) * 1000) : new Date(tsRaw);
    if (Number.isNaN(ts.getTime())) continue;
    out.push({
      ts, name: c[1], cpuPct: Number(c[2]),
      periods: Number(c[5]), throttled: Number(c[6]), throttledUsec: Number(c[7]), cpuMax: c[8],
    });
  }
  return out;
}

export function dedupe(rows) {
  const seen = new Set();
  const out = [];
  for (const r of rows) {
    const k = r.ts.getTime() + "|" + r.name;
    if (seen.has(k)) continue;
    seen.add(k);
    out.push(r);
  }
  return out;
}

// One entry per consecutive pair of rows of the same container, in input
// order; counter resets (container recreate) are skipped, not negative.
// `dp` (Δnr_periods of the pair) is carried out so callers can weight the
// ratio by the CFS periods it actually covers instead of averaging ratios.
export function throttleDeltas(rows) {
  const last = new Map();
  const out = [];
  for (const r of rows) {
    const p = last.get(r.name);
    if (p && r.periods >= p.periods && r.throttled >= p.throttled) {
      const dp = r.periods - p.periods;
      out.push({ name: r.name, ts: r.ts, dp, throttleFrac: dp > 0 ? (r.throttled - p.throttled) / dp : 0 });
    }
    last.set(r.name, r);
  }
  return out;
}

export function percentile(values, p) {
  if (!values.length) return null;
  const s = [...values].sort((a, b) => a - b);
  const rank = Math.ceil((p / 100) * s.length);
  return s[Math.min(s.length, Math.max(1, rank)) - 1];
}

export function tierOf(ramMb) {
  for (const t of TIERS) if (ramMb <= t) return t;
  return TIERS[TIERS.length - 1];
}

export function primeTime(region, date) {
  const [a, b] = PRIME[region] ?? PRIME.eu;
  const h = date.getUTCHours();
  return a < b ? h >= a && h < b : h >= a || h < b;
}

function stats(cores) {
  // Not Math.max(...cores): cores can have hundreds of thousands of entries
  // for a whole tier/node (real harvest CSVs are ~1.2M rows total), and
  // spreading into a function call blows V8's argument-count limit.
  let max = null;
  for (const c of cores) if (max === null || c > max) max = c;
  return {
    samples: cores.length,
    p50Cores: percentile(cores, 50), p95Cores: percentile(cores, 95), p99Cores: percentile(cores, 99),
    maxCores: max,
  };
}

// rows: one node's rows. servers: Map id → {ramMb, plan, region, node}.
// opts.minSamples: minimum prime-time samples a server needs to count toward
// serverDist (default 100 — production; tests use a lower threshold).
export function aggregate(rows, servers, { node, region }, { minSamples = 100 } = {}) {
  const byTier = new Map();
  const perTick = new Map();
  const perServer = new Map();
  for (const r of rows) {
    const id = r.name.replace(/^mc_/, "");
    const s = servers.get(id);
    if (!s) continue;
    const tier = tierOf(s.ramMb);
    const cores = r.cpuPct / 100;
    const isPrime = primeTime(region, r.ts);
    const t = byTier.get(tier) ?? { all: [], prime: [] };
    t.all.push(cores);
    if (isPrime) t.prime.push(cores);
    byTier.set(tier, t);
    const k = r.ts.getTime();
    perTick.set(k, (perTick.get(k) ?? 0) + cores);
    const ps = perServer.get(id) ?? { tier, all: [], prime: [] };
    ps.all.push(cores);
    if (isPrime) ps.prime.push(cores);
    perServer.set(id, ps);
  }
  // Weighted by Δperiods, not a mean of per-pair ratios: the column reads
  // "% of CFS periods throttled" over the whole window, so a pair covering
  // 8 periods must not count as much as one covering 800.
  const thr = new Map();
  for (const d of throttleDeltas(rows)) {
    const id = d.name.replace(/^mc_/, "");
    const s = servers.get(id);
    if (!s) continue;
    const tier = tierOf(s.ramMb);
    const t = thr.get(tier) ?? { periods: 0, throttled: 0 };
    t.periods += d.dp;
    t.throttled += d.throttleFrac * d.dp;
    thr.set(tier, t);
  }
  const tiers = new Map();
  for (const [tier, t] of byTier) {
    const th = thr.get(tier);
    tiers.set(tier, { all: stats(t.all), prime: stats(t.prime), throttlePct: th && th.periods ? (100 * th.throttled) / th.periods : 0 });
  }
  const tickSums = [...perTick.values()];
  const servStats = new Map();
  for (const [id, ps] of perServer) servStats.set(id, { tier: ps.tier, ...stats(ps.all) });

  // Per-tier, per-server prime-time p95 spread: the pooled per-tier p95
  // (byTier above) is dominated by whichever servers happen to sample the
  // most while pinned at their cap. This tells the calibration input the
  // spread of SERVERS instead — how many servers, and where the median one
  // sits, vs. how many sit at cap.
  const distByTier = new Map();
  for (const [, ps] of perServer) {
    if (ps.prime.length < minSamples) continue;
    const p95 = percentile(ps.prime, 95);
    const d = distByTier.get(ps.tier) ?? { p95List: [] };
    d.p95List.push(p95);
    distByTier.set(ps.tier, d);
  }
  const serverDist = new Map();
  for (const [tier, d] of distByTier) {
    const cap = 2 * BASELINE_MAP[tier];
    serverDist.set(tier, {
      servers: d.p95List.length,
      medianP95: percentile(d.p95List, 50),
      p90P95: percentile(d.p95List, 90),
      atCap: d.p95List.filter(v => v >= 0.95 * cap).length,
      p95List: d.p95List,
    });
  }

  return { tiers, node: { ...stats(tickSums), name: node }, servers: servStats, serverDist };
}

export function renderMarkdown(perNode, since) {
  const L = [];
  L.push(`# Харвест W3 (burst 2.0) — калибровка модели B`, ``, `Окно: с ${since.toISOString()} до последней строки CSV. Метод: host-side \`sampler.sh\`, шаг ~32 с, дедуп по (ts, контейнер). CPU в ядрах (docker-stats %, 100 % = 1 ядро). Прайм-тайм: eu 17–23 UTC, na 23–05 UTC.`, ``);
  L.push(`## Per-tier (все ноды)`, ``, `| Тир | Сэмплов | p50 | p95 (сутки) | p95 (прайм) | p99 (прайм) | max | Троттлинг, % периодов |`, `|---|---|---|---|---|---|---|---|`);
  const merged = new Map();
  for (const n of perNode) for (const [tier, t] of n.agg.tiers) {
    const m = merged.get(tier) ?? { all: [], prime: [], thr: [] };
    m.all.push(t.all); m.prime.push(t.prime); m.thr.push(t.throttlePct);
    merged.set(tier, m);
  }
  for (const tier of [...merged.keys()].sort((a, b) => a - b)) {
    const m = merged.get(tier);
    const S = m.all.reduce((a, s) => a + s.samples, 0);
    const pick = (arr, k) => Math.max(...arr.map(s => s[k] ?? 0));
    L.push(`| ${tier / 1024} ГБ | ${S} | ${pick(m.all, "p50Cores").toFixed(2)} | ${pick(m.all, "p95Cores").toFixed(2)} | ${pick(m.prime, "p95Cores").toFixed(2)} | ${pick(m.prime, "p99Cores").toFixed(2)} | ${pick(m.all, "maxCores").toFixed(2)} | ${Math.max(...m.thr).toFixed(2)} |`);
  }
  L.push(``, `> p95/p99 в строке тира — максимум по нодам (консервативно: baseline ≥ худшая нода).`, ``);
  L.push(`## Распределение серверов внутри тира (прайм-тайм p95 на сервер)`, ``, `| Тир | Серверов | медиана p95 | p90 p95 | у капа (≥95 % cap) |`, `|---|---|---|---|---|`);
  const distMerged = new Map();
  for (const n of perNode) for (const [tier, d] of n.agg.serverDist) {
    const m = distMerged.get(tier) ?? { p95List: [], atCap: 0 };
    m.p95List.push(...d.p95List);
    m.atCap += d.atCap;
    distMerged.set(tier, m);
  }
  for (const tier of [...distMerged.keys()].sort((a, b) => a - b)) {
    const m = distMerged.get(tier);
    L.push(`| ${tier / 1024} ГБ | ${m.p95List.length} | ${fmt(percentile(m.p95List, 50))} | ${fmt(percentile(m.p95List, 90))} | ${m.atCap} |`);
  }
  L.push(``, `> Спред по СЕРВЕРАМ (медиана/p90 по их прайм-тайм p95), не по сэмплам — пул сэмплов выше перекошен теми, кто сэмплился чаще, пока стоял у капа.`, ``);
  L.push(`## Per-node Σ фактического CPU за тик`, ``, `| Нода | Тиков | p95 | p99 | max |`, `|---|---|---|---|---|`);
  for (const n of perNode) L.push(`| ${n.alias} | ${n.agg.node.samples} | ${fmt(n.agg.node.p95Cores)} | ${fmt(n.agg.node.p99Cores)} | ${fmt(n.agg.node.maxCores)} |`);
  L.push(``, `## Серверы у потолка (p95 ≥ 0.8 × cap 2×baseline)`, ``, `| Сервер | Нода | Тир | p95 | p99 | max |`, `|---|---|---|---|---|---|`);
  for (const n of perNode) for (const [id, s] of n.agg.servers) {
    const cap = 2 * BASELINE_MAP[s.tier];
    if (s.p95Cores >= 0.8 * cap) L.push(`| ${id} | ${n.alias} | ${s.tier / 1024} ГБ | ${s.p95Cores.toFixed(2)} | ${s.p99Cores.toFixed(2)} | ${s.maxCores.toFixed(2)} |`);
  }
  return L.join("\n") + "\n";
}

function parseArgs(argv) {
  const a = { csv: [], since: "2026-08-01T00:00:00Z" };
  for (let i = 0; i < argv.length; i++) {
    const k = argv[i];
    if (k === "--csv") a.csv.push(argv[++i]);
    else if (k === "--servers") a.servers = argv[++i];
    else if (k === "--out") a.out = argv[++i];
    else if (k === "--since") a.since = argv[++i];
  }
  return a;
}

export function loadServers(psv) {
  const m = new Map();
  for (const line of psv.split(/\r?\n/)) {
    if (!line.trim()) continue;
    const c = line.split("|");
    m.set(c[1], { node: c[0], ramMb: Number(c[4]), plan: c[3], region: c[0].split("-")[0] });
  }
  return m;
}

function main() {
  const a = parseArgs(process.argv.slice(2));
  const servers = loadServers(readFileSync(a.servers, "utf8"));
  const since = new Date(a.since);
  const perNode = [];
  for (const spec of a.csv) {
    const [alias, path] = spec.split("=");
    const rows = dedupe(parseCsv(readFileSync(path, "utf8"))).filter(r => r.ts >= since);
    const region = alias.split("-")[0];
    perNode.push({ alias, agg: aggregate(rows, servers, { node: alias, region }) });
  }
  writeFileSync(a.out, renderMarkdown(perNode, since));
  console.log(`wrote ${a.out}`);
}

if (import.meta.url === `file://${process.argv[1].replace(/\\/g, "/")}` || process.argv[1]?.endsWith("cpusampler-report.mjs")) main();
