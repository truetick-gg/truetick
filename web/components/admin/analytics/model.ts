// Pure helpers for the admin analytics page: URL state and series shaping.
// No fetching, no React — unit-tested in test/admin-analytics-v2.test.ts.
import type { AnalyticsSeriesPoint, AnalyticsTotals } from "@/lib/api";
import { ALL_TYPES, DEFAULT_TYPES } from "./labels";
import { addDays, isDay } from "./buckets";

export type Tab = "overview" | "funnel" | "activity";

export type AnalyticsUrlState = {
  tab: Tab;
  from?: string;
  to?: string;
  bucket?: "day" | "week";
  types: string[]; // effective feed filter, in ALL_TYPES order
  q: string;
  page: number; // 1-based
};

type SP = Record<string, string | string[] | undefined>;

function one(v: string | string[] | undefined): string | undefined {
  return typeof v === "string" ? v : undefined;
}

// Parses the page's search params. Anything malformed falls back to the
// default rather than reaching the API (the API validates again).
export function parseAnalyticsParams(sp: SP): AnalyticsUrlState {
  const tabRaw = one(sp.tab);
  const tab: Tab = tabRaw === "funnel" || tabRaw === "activity" ? tabRaw : "overview";
  const from = isDay(one(sp.from)) ? one(sp.from) : undefined;
  const to = isDay(one(sp.to)) ? one(sp.to) : undefined;
  const b = one(sp.bucket);
  const bucket = b === "day" || b === "week" ? b : undefined;
  const typesRaw = one(sp.types);
  let types: string[];
  if (typesRaw === undefined) types = DEFAULT_TYPES;
  else if (typesRaw === "all") types = ALL_TYPES;
  else {
    const want = new Set(typesRaw.split(","));
    types = ALL_TYPES.filter((t) => want.has(t));
  }
  const q = (one(sp.q) ?? "").trim().slice(0, 200);
  const pageRaw = Number(one(sp.page));
  const page = Number.isInteger(pageRaw) && pageRaw >= 1 && pageRaw <= 1000 ? pageRaw : 1;
  return { tab, from, to, bucket, types, q, page };
}

function sameSet(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every((x) => b.includes(x));
}

// The `types` URL value for a selection; undefined = the default selection.
export function typesParam(types: string[]): string | undefined {
  if (sameSet(types, ALL_TYPES)) return "all";
  if (sameSet(types, DEFAULT_TYPES)) return undefined;
  return types.length ? types.join(",") : "none";
}

// Serializes state back to a query string, dropping defaults so URLs stay
// short and shareable.
export function analyticsHref(s: AnalyticsUrlState, over: Partial<AnalyticsUrlState> = {}): string {
  const m = { ...s, ...over };
  const q = new URLSearchParams();
  if (m.tab !== "overview") q.set("tab", m.tab);
  if (m.from) q.set("from", m.from);
  if (m.to) q.set("to", m.to);
  if (m.bucket) q.set("bucket", m.bucket);
  if (m.tab === "activity") {
    const tp = typesParam(m.types);
    if (tp) q.set("types", tp);
    if (m.q) q.set("q", m.q);
    if (m.page > 1) q.set("page", String(m.page));
  }
  const str = q.toString();
  return str ? `?${str}` : "?";
}

export function toggleType(types: string[], t: string): string[] {
  const set = new Set(types);
  if (set.has(t)) set.delete(t);
  else set.add(t);
  return ALL_TYPES.filter((x) => set.has(x));
}

// The API treats an empty list as "every type". An explicitly empty filter
// ("none") must not silently turn into everything: the page handles it before
// calling this (it fetches one row only for the chip counts and drops it).
export function typesForApi(types: string[]): string[] {
  return sameSet(types, ALL_TYPES) ? [] : types;
}

export function amount(t: AnalyticsTotals, ...cats: string[]): number {
  return t.ledger.filter((a) => cats.includes(a.category)).reduce((acc, a) => acc + a.micros, 0);
}
export function rows(t: AnalyticsTotals, ...cats: string[]): number {
  return t.ledger.filter((a) => cats.includes(a.category)).reduce((acc, a) => acc + a.count, 0);
}
export function count(t: AnalyticsTotals, metric: string): number {
  return t.counts.find((c) => c.metric === metric)?.count ?? 0;
}

// bucket → summed value of the given metrics, optionally sign-flipped (for
// charges, stored negative).
export function seriesValues(points: AnalyticsSeriesPoint[], metrics: string[], sign: 1 | -1 = 1): Record<string, number> {
  const out: Record<string, number> = {};
  for (const p of points) {
    if (!metrics.includes(p.metric)) continue;
    out[p.bucket] = (out[p.bucket] ?? 0) + sign * p.value;
  }
  return out;
}

export type Preset = { label: string; from: string; to: string };

// Range shortcuts, anchored to today in UTC (the analytics day boundary).
export function rangePresets(now: Date = new Date()): Preset[] {
  const today = now.toISOString().slice(0, 10);
  const monthStart = `${today.slice(0, 8)}01`;
  const lastMonthEnd = addDays(monthStart, -1);
  const lastMonthStart = `${lastMonthEnd.slice(0, 8)}01`;
  return [
    { label: "Today", from: today, to: today },
    { label: "7d", from: addDays(today, -6), to: today },
    { label: "30d", from: addDays(today, -29), to: today },
    { label: "90d", from: addDays(today, -89), to: today },
    { label: "365d", from: addDays(today, -364), to: today },
    { label: "This month", from: monthStart, to: today },
    { label: "Last month", from: lastMonthStart, to: lastMonthEnd },
  ];
}

export function pct(n: number, d: number): string {
  if (d === 0) return "—";
  const p = (n / d) * 100;
  return `${p >= 10 || p === 0 ? Math.round(p) : p.toFixed(1)}%`;
}
