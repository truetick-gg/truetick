import { describe, it, expect, vi, afterEach } from "vitest";
import { readFileSync } from "node:fs";
import { join } from "node:path";
vi.mock("server-only", () => ({}));

import { adminAnalyticsActivity, adminAnalyticsCohorts, adminAnalyticsOverview } from "@/lib/api";
import { ALL_TYPES, DEFAULT_TYPES, TYPE_LABELS } from "@/components/admin/analytics/labels";
import { bucketAxis, weekStart } from "@/components/admin/analytics/buckets";
import {
  amount, analyticsHref, parseAnalyticsParams, pct, rangePresets, seriesValues, toggleType, typesForApi, typesParam,
} from "@/components/admin/analytics/model";
import { deltaText } from "@/components/admin/analytics/Kpi";

function mockFetch(body: unknown) {
  return vi.fn().mockResolvedValue({ ok: true, status: 200, json: async () => body, text: async () => JSON.stringify(body) });
}
afterEach(() => vi.restoreAllMocks());

describe("analytics feed types", () => {
  it("covers exactly the types the control plane can emit", () => {
    const go = readFileSync(join(__dirname, "../../internal/api/admin_analytics_v2.go"), "utf8");
    const block = go.slice(go.indexOf("var ActivityTypes = []string{"));
    const list = block.slice(0, block.indexOf("}")).match(/"([a-z_]+)"/g)!.map((s) => s.slice(1, -1));
    expect([...ALL_TYPES].sort()).toEqual([...list].sort());
    for (const t of ALL_TYPES) expect(TYPE_LABELS[t]).toBeTruthy();
  });
});

describe("buckets", () => {
  it("draws every day of the range, including empty ones", () => {
    expect(bucketAxis("2026-10-30", "2026-11-02", "day")).toEqual(["2026-10-30", "2026-10-31", "2026-11-01", "2026-11-02"]);
  });
  it("aligns weeks to Monday like Postgres date_trunc('week')", () => {
    expect(weekStart("2026-11-08")).toBe("2026-11-02"); // Sunday
    expect(weekStart("2026-11-02")).toBe("2026-11-02"); // Monday
    expect(bucketAxis("2026-10-01", "2026-10-20", "week")).toEqual(["2026-09-28", "2026-10-05", "2026-10-12", "2026-10-19"]);
  });
});

describe("url state", () => {
  it("falls back to defaults on garbage", () => {
    const s = parseAnalyticsParams({ tab: "x", from: "2026-13-45", to: "nope", bucket: "month", page: "-3" });
    expect(s).toMatchObject({ tab: "overview", from: undefined, to: undefined, bucket: undefined, page: 1 });
    expect(s.types).toEqual(DEFAULT_TYPES);
  });

  it("round-trips the activity filter", () => {
    const s = parseAnalyticsParams({ tab: "activity", from: "2026-11-01", to: "2026-11-07", types: "payment,signup,bogus", q: " a@b ", page: "2" });
    expect(s.types).toEqual(["payment", "signup"]);
    expect(s.q).toBe("a@b");
    const href = analyticsHref(s);
    expect(parseAnalyticsParams(Object.fromEntries(new URLSearchParams(href.slice(1))))).toEqual(s);
  });

  it("keeps default/all/none selections distinct", () => {
    expect(typesParam(DEFAULT_TYPES)).toBeUndefined();
    expect(typesParam(ALL_TYPES)).toBe("all");
    expect(typesParam([])).toBe("none");
    expect(parseAnalyticsParams({ types: "none" }).types).toEqual([]);
    expect(parseAnalyticsParams({ types: "all" }).types).toEqual(ALL_TYPES);
    // "all" goes to the API as no filter; an explicit subset goes as-is.
    expect(typesForApi(ALL_TYPES)).toEqual([]);
    expect(typesForApi(["refund"])).toEqual(["refund"]);
  });

  it("drops activity-only params on other tabs and resets page on toggle", () => {
    const s = parseAnalyticsParams({ tab: "activity", q: "x", page: "3" });
    expect(analyticsHref(s, { tab: "funnel" })).toBe("?tab=funnel");
    expect(toggleType(["payment", "signup"], "payment")).toEqual(["signup"]);
    expect(toggleType(["signup"], "payment")).toEqual(["payment", "signup"]); // canonical order
  });

  it("anchors presets to the UTC day", () => {
    const p = rangePresets(new Date("2026-11-07T23:30:00Z"));
    expect(p.find((x) => x.label === "7d")).toEqual({ label: "7d", from: "2026-11-01", to: "2026-11-07" });
    expect(p.find((x) => x.label === "Last month")).toEqual({ label: "Last month", from: "2026-10-01", to: "2026-10-31" });
    expect(p.find((x) => x.label === "This month")).toEqual({ label: "This month", from: "2026-11-01", to: "2026-11-07" });
  });
});

describe("series and numbers", () => {
  it("sums categories per bucket and flips charge signs", () => {
    const pts = [
      { bucket: "2026-11-01", metric: "payment", value: 5_000_000, count: 1 },
      { bucket: "2026-11-01", metric: "refund", value: -1_000_000, count: 1 },
      { bucket: "2026-11-02", metric: "charge_flat", value: -300, count: 2 },
    ];
    expect(seriesValues(pts, ["payment", "refund"])).toEqual({ "2026-11-01": 4_000_000 });
    expect(seriesValues(pts, ["charge_flat"], -1)).toEqual({ "2026-11-02": 300 });
    const t = { ledger: [{ category: "payment", micros: 7, count: 1 }, { category: "refund", micros: -2, count: 1 }], counts: [], payers: 0, firstPayers: 0, billedAccounts: 0, billedServers: 0 };
    expect(amount(t, "payment", "refund")).toBe(5);
  });

  it("never invents a percentage from a zero base", () => {
    expect(deltaText(5, 0).text).toBe("▲ from 0");
    expect(deltaText(0, 0).text).toBe("no change");
    expect(deltaText(50, 100)).toEqual({ text: "▼ 50%", dir: "down" });
    expect(deltaText(-50, -100).dir).toBe("up");
    expect(pct(1, 0)).toBe("—");
    expect(pct(1, 3)).toBe("33%");
    expect(pct(1, 40)).toBe("2.5%");
  });
});

describe("api client", () => {
  const caller = { account: "admin1", userId: "user-1" };

  it("overview passes the range and coerces int64 strings", async () => {
    const f = mockFetch({
      from: "2026-11-01", to: "2026-11-07", bucket: "day", prevFrom: "2026-10-25", prevTo: "2026-10-31",
      current: { ledger: [{ category: "payment", micros: "5000000", count: "1" }], counts: [{ metric: "signup", count: "3" }], payers: "1" },
      previous: {},
      ledgerSeries: [{ bucket: "2026-11-01", metric: "payment", value: "5000000", count: "1" }],
      topPaid: [{ accountId: "a", paidMicros: "5000000" }],
    });
    vi.stubGlobal("fetch", f);
    const o = await adminAnalyticsOverview(caller, { from: "2026-11-01", to: "2026-11-07", bucket: "week" });
    expect(f.mock.calls[0][0]).toContain("/v1/admin/analytics/overview?from=2026-11-01&to=2026-11-07&bucket=week");
    expect((f.mock.calls[0][1] as RequestInit).headers).toMatchObject({ "x-account-id": "admin1" });
    expect(o.current.ledger[0].micros).toBe(5_000_000);
    expect(o.current.counts[0].count).toBe(3);
    expect(o.previous.ledger).toEqual([]);
    expect(o.ledgerSeries[0].value).toBe(5_000_000);
    expect(o.topPaid[0].paidMicros).toBe(5_000_000);
    expect(o.countSeries).toEqual([]);
  });

  it("activity repeats types and sends paging", async () => {
    const f = mockFetch({ from: "a", to: "b", events: [{ ts: "t", type: "payment", amountMicros: "-5" }], hasMore: true, limit: 100, offset: "200" });
    vi.stubGlobal("fetch", f);
    const a = await adminAnalyticsActivity(caller, { types: ["payment", "refund"], query: "x@y", limit: 100, offset: 200 });
    const url = String(f.mock.calls[0][0]);
    expect(url).toContain("types=payment&types=refund");
    expect(url).toContain("query=x%40y");
    expect(url).toContain("offset=200");
    expect(a.events[0].amountMicros).toBe(-5);
    expect(a.hasMore).toBe(true);
    expect(a.offset).toBe(200);
  });

  it("cohorts keep an absent median absent", async () => {
    const f = mockFetch({ from: "a", to: "b", byWeek: [{ key: "2026-11-02", signups: "2" }, { key: "2026-11-09", signups: "1", medianDaysToPay: 2.5 }] });
    vi.stubGlobal("fetch", f);
    const c = await adminAnalyticsCohorts(caller, {});
    expect(String(f.mock.calls[0][0])).toMatch(/\/v1\/admin\/analytics\/cohorts\?$/);
    expect(c.byWeek[0].medianDaysToPay).toBeUndefined();
    expect(c.byWeek[1].medianDaysToPay).toBe(2.5);
    expect(c.bySource).toEqual([]);
  });
});
