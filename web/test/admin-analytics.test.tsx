import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen } from "@testing-library/react";

// ── BarChart (pure server component, no data fetching) ─────────────────────
import { BarChart } from "@/components/admin/BarChart";
import { microsToUsd } from "@/lib/money";

describe("BarChart", () => {
  beforeEach(() => {
    // Pin "today" (UTC) so the trailing-window expansion is deterministic.
    vi.setSystemTime(new Date("2026-07-11T15:30:00Z"));
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("expands a 7-day trailing UTC window: 2 data points -> 7 bars, 5 rendered as zero-ticks", () => {
    const points = [
      { day: "2026-07-11", value: 100 }, // today
      { day: "2026-07-09", value: 50 },  // 2 days ago
    ];
    const { container } = render(
      <BarChart points={points} days={7} format={(v) => `$${v}`} label="Test series" />
    );
    const bars = container.querySelectorAll("[data-bar]");
    expect(bars).toHaveLength(7);
    const zeroBars = container.querySelectorAll('[data-bar][data-zero="true"]');
    expect(zeroBars).toHaveLength(5);
    const nonZeroBars = container.querySelectorAll('[data-bar][data-zero="false"]');
    expect(nonZeroBars).toHaveLength(2);
  });

  it("wraps every bar (including zero-ticks) in a <title> tooltip of 'day · formatted value'", () => {
    const points = [{ day: "2026-07-11", value: 100 }];
    const { container } = render(
      <BarChart points={points} days={3} format={(v) => `$${v}`} label="Tooltip series" />
    );
    const today = container.querySelector('[data-day="2026-07-11"] title');
    expect(today?.textContent).toBe("2026-07-11 · $100");
    // A zero day (2026-07-10) still carries an honest tooltip, not an omitted one.
    const zeroDay = container.querySelector('[data-day="2026-07-10"] title');
    expect(zeroDay?.textContent).toBe("2026-07-10 · $0");
  });

  it("shows the max value as a top-left axis hint via the format function", () => {
    const points = [{ day: "2026-07-11", value: 250 }];
    render(<BarChart points={points} days={3} format={(v) => `$${v}`} label="Hint series" />);
    expect(screen.getByText("$250")).toBeTruthy();
  });

  it("renders the honest 'no data in window' message (not an empty axis) when every point is zero", () => {
    render(<BarChart points={[]} days={7} format={(v) => `$${v}`} label="Empty series" />);
    expect(screen.getByText("Empty series")).toBeTruthy();
    expect(screen.getByText(/no data in window/)).toBeTruthy();
  });

  it("renders 'no data in window' when points are all explicitly zero", () => {
    const points = [{ day: "2026-07-11", value: 0 }, { day: "2026-07-10", value: 0 }];
    render(<BarChart points={points} days={7} format={(v) => `$${v}`} label="All-zero series" />);
    expect(screen.getByText(/no data in window/)).toBeTruthy();
  });

  it("renders the chart (not 'no data') when every day in the window nets negative", () => {
    // Real scenario for the revenue chart: refunds exceeding that day's
    // top-ups. This is real data, not an empty window — burying it as "no
    // data" would hide the adverse signal an admin most needs to see.
    const points = [
      { day: "2026-07-11", value: -2_000_000 },
      { day: "2026-07-10", value: -2_000_000 },
    ];
    const { container } = render(
      <BarChart points={points} days={2} format={microsToUsd} label="Revenue (net)" />
    );
    expect(screen.queryByText(/no data in window/)).toBeNull();
    const bars = container.querySelectorAll("[data-bar]");
    expect(bars).toHaveLength(2);
    // Per-bar tooltip stays truthful about the negative value.
    const title = container.querySelector('[data-day="2026-07-11"] title');
    expect(title?.textContent).toBe("2026-07-11 · -$2.00");
    // The summary hint discloses the true min so the all-negative window
    // doesn't quietly read as "max $0".
    expect(screen.getByText(/min -\$2\.00/)).toBeTruthy();
  });
});

// ── StackedBarChart ────────────────────────────────────────────────────────
import { StackedBarChart } from "@/components/admin/analytics/StackedBarChart";

describe("StackedBarChart", () => {
  const seriesOf = (vals: number[]) => vals.map((v, i) => ({ key: `s${i}`, label: `S${i}`, color: "red", values: { "2026-11-01": v } }));
  const stackTop = (c: HTMLElement) => Math.min(...Array.from(c.querySelectorAll("rect[fill='red']")).map((r) => Number(r.getAttribute("y"))));

  it("a stack is exactly as tall as a single bar of the same total — gaps are cut out, not added", () => {
    const buckets = ["2026-11-01", "2026-11-02"];
    const one = render(<StackedBarChart title="a" buckets={buckets} format={String} series={[
      ...seriesOf([100]), { key: "o", label: "O", color: "blue", values: { "2026-11-02": 100 } },
    ]} />).container;
    const five = render(<StackedBarChart title="b" buckets={buckets} format={String} series={[
      ...seriesOf([20, 20, 20, 20, 20]), { key: "o", label: "O", color: "blue", values: { "2026-11-02": 100 } },
    ]} />).container;
    expect(stackTop(five)).toBeCloseTo(stackTop(one), 5);
    expect(stackTop(five)).toBeGreaterThanOrEqual(0);
  });

  it("says 'no data in range' instead of drawing an empty axis", () => {
    render(<StackedBarChart title="empty" buckets={["2026-11-01"]} format={String} series={seriesOf([0])} />);
    expect(screen.getByText("no data in range")).toBeTruthy();
  });
});

// ── Analytics page v2 (server component; mocked session + api) ─────────────

const fx = vi.hoisted(() => {
  const totals = (over: Record<string, unknown> = {}) => ({
    ledger: [], counts: [], payers: 0, firstPayers: 0, billedAccounts: 0, billedServers: 0, ...over,
  });
  return {
    overview: {
      from: "2026-11-01", to: "2026-11-07", bucket: "day", prevFrom: "2026-10-25", prevTo: "2026-10-31",
      current: totals({
        ledger: [
          { category: "payment", micros: 20_000_000, count: 2 },
          { category: "credit_signup", micros: 3_000_000, count: 3 },
          { category: "charge_flat", micros: -4_000_000, count: 8 },
        ],
        counts: [{ metric: "signup", count: 12 }, { metric: "server_create", count: 5 }],
        payers: 2, firstPayers: 1,
      }),
      previous: totals({ ledger: [{ category: "payment", micros: 10_000_000, count: 1 }], counts: [{ metric: "signup", count: 0 }] }),
      ledgerSeries: [{ bucket: "2026-11-02", metric: "payment", value: 20_000_000, count: 2 }],
      countSeries: [{ bucket: "2026-11-03", metric: "signup", value: 12, count: 12 }],
      topPaid: [{ accountId: "acc-pay-1", email: "payer@x.com", createdAt: "2026-10-01T00:00:00Z", paidMicros: 20_000_000, creditMicros: 0, spendMicros: 1_000_000, firstPaidAt: "2026-11-02T10:00:00Z" }],
      topSpend: [],
      coverage: { ledgerSince: "2026-06-11T00:00:00Z", serverEventsSince: "2026-11-03T00:00:00Z" },
    },
    activity: {
      from: "2026-11-01", to: "2026-11-07",
      events: [
        { ts: "2026-11-06T21:01:36.862Z", type: "payment", accountId: "acc-pay-1", email: "payer@x.com", serverId: "", hostname: "", amountMicros: 10_000_000, detail: "paddle:evt_1", ref: "l1" },
        { ts: "2026-11-06T15:54:00Z", type: "server_delete", accountId: "acc-2", email: "", serverId: "oldsrv", hostname: "", amountMicros: 0, detail: "", ref: "s1" },
      ],
      typeCounts: [{ metric: "payment", count: 1 }, { metric: "server_delete", count: 1 }, { metric: "wake", count: 900 }],
      hasMore: true, limit: 100, offset: 0,
    },
    cohorts: {
      from: "2026-11-01", to: "2026-11-07",
      byWeek: [{ key: "2026-10-27", signups: 10, createdServer: 4, billedUsage: 3, paid: 1, paidMicros: 5_000_000, medianDaysToPay: 2.5 }],
      bySource: [{ key: "discord", signups: 10, createdServer: 4, billedUsage: 3, paid: 1, paidMicros: 5_000_000 }],
      byUtm: [],
    },
  };
});

const api = vi.hoisted(() => {
  class ApiError extends Error {
    status: number;
    constructor(status: number, msg: string) { super(msg); this.status = status; }
  }
  return {
    ApiError,
    adminAnalyticsOverview: vi.fn(),
    adminAnalyticsActivity: vi.fn(),
    adminAnalyticsCohorts: vi.fn(),
  };
});

vi.mock("@/lib/session", () => ({ requireStaff: async () => ({ accountId: "admin1", userId: "u-admin1", role: "admin" }) }));
vi.mock("@/lib/api", () => api);

import AdminAnalyticsPage from "@/app/dashboard/admin/analytics/page";
import { DEFAULT_TYPES } from "@/components/admin/analytics/labels";

function sp(params: Record<string, string> = {}) {
  return Promise.resolve(params);
}

describe("Admin Analytics page", () => {
  beforeEach(() => {
    api.adminAnalyticsOverview.mockReset().mockResolvedValue(fx.overview);
    api.adminAnalyticsActivity.mockReset().mockResolvedValue(fx.activity);
    api.adminAnalyticsCohorts.mockReset().mockResolvedValue(fx.cohorts);
  });

  it("overview: KPIs with period comparison, charts, roster and coverage note", async () => {
    render(await AdminAnalyticsPage({ searchParams: sp({ from: "2026-11-01", to: "2026-11-07" }) }));
    expect(api.adminAnalyticsOverview).toHaveBeenCalledWith(
      { account: "admin1", userId: "u-admin1" },
      { from: "2026-11-01", to: "2026-11-07", bucket: undefined },
    );

    // Money KPI: $20 now vs $10 before → +100%, previous value shown.
    const received = screen.getByText("Received, net of refunds").closest(".kpi")!;
    expect(received.textContent).toContain("$20.00");
    expect(received.textContent).toContain("▲ 100%");
    expect(received.textContent).toContain("prev $10.00");
    // Charges are reported positive.
    expect(screen.getByText("All charges").closest(".kpi")!.textContent).toContain("$4.00");
    // A zero previous period never produces an invented percentage.
    expect(screen.getByText("Signups", { selector: ".k" }).closest(".kpi")!.textContent).toContain("▲ from 0");

    expect(screen.getByText("Balance added: money and credits")).toBeTruthy();

    const payer = screen.getByText("payer@x.com").closest("a");
    expect(payer?.getAttribute("href")).toBe("/dashboard/admin/accounts/acc-pay-1");
    expect(screen.getByText(/first in range/)).toBeTruthy();
    expect(screen.getByText("Nothing in range.")).toBeTruthy(); // empty top-spend roster

    // Runtime events only exist from 11-03 in this fixture: the current range
    // (from 11-01) is marked partial and the comparison is withheld instead of
    // showing a jump from a fake zero.
    expect(screen.getByText(/the oldest one now is from 2026-11-03/)).toBeTruthy();
    const wakes = screen.getByText("Wakes on join", { selector: ".k" }).closest(".kpi")!.textContent!;
    expect(wakes).toContain("prev: no data before 2026-11-03");
    expect(wakes).toContain("partial: no data before 2026-11-03");
    expect(wakes).not.toContain("▲");
    // No server_create coverage in the fixture → audit KPIs compare normally.
    expect(screen.getByText("Servers created", { selector: ".k" }).closest(".kpi")!.textContent).toContain("▲ from 0");
  });

  it("overview: reaper removals count as removed servers", async () => {
    api.adminAnalyticsOverview.mockResolvedValue({
      ...fx.overview,
      current: { ...fx.overview.current, counts: [{ metric: "server_create", count: 5 }, { metric: "server_delete", count: 2 }, { metric: "server_reap", count: 3 }] },
    });
    render(await AdminAnalyticsPage({ searchParams: sp() }));
    const removed = screen.getByText("Servers removed", { selector: ".k" }).closest(".kpi")!.textContent!;
    expect(removed).toContain("5");
    expect(removed).toContain("2 deleted by owners/admins · 3 by the reaper");
    expect(screen.getByText("Created minus removed", { selector: ".k" }).closest(".kpi")!.textContent).toMatch(/^Created minus removed0/);
  });

  it("activity: default filter, rows, deleted server, paging", async () => {
    const { container } = render(await AdminAnalyticsPage({ searchParams: sp({ tab: "activity" }) }));
    const call = api.adminAnalyticsActivity.mock.calls[0][1];
    expect(call.types).toEqual(DEFAULT_TYPES);
    expect(call.limit).toBe(100);
    expect(call.offset).toBe(0);

    expect(screen.getByText("2026-11-06 21:01:36")).toBeTruthy();
    expect(screen.getByText("$10.00")).toBeTruthy();
    expect(screen.getByText("oldsrv (gone)")).toBeTruthy();
    // Runtime chips are off by default but still show their counts.
    const wake = Array.from(container.querySelectorAll(".an-chip")).find((a) => a.textContent?.startsWith("Wake on join"))!;
    expect(wake.getAttribute("aria-pressed")).toBe("false");
    expect(wake.textContent).toContain("900");
    expect(screen.getByText("older →").closest("a")?.getAttribute("href")).toContain("page=2");
  });

  it("activity: page and query reach the API; an empty selection shows no rows", async () => {
    render(await AdminAnalyticsPage({ searchParams: sp({ tab: "activity", page: "3", q: "payer@x.com", types: "payment" }) }));
    expect(api.adminAnalyticsActivity.mock.calls[0][1]).toMatchObject({ types: ["payment"], query: "payer@x.com", offset: 200 });

    api.adminAnalyticsActivity.mockClear();
    render(await AdminAnalyticsPage({ searchParams: sp({ tab: "activity", types: "none" }) }));
    expect(api.adminAnalyticsActivity.mock.calls[0][1].limit).toBe(1);
    expect(screen.getByText("No event types selected.")).toBeTruthy();
  });

  it("funnel: steps and cohort rows", async () => {
    render(await AdminAnalyticsPage({ searchParams: sp({ tab: "funnel" }) }));
    expect(api.adminAnalyticsCohorts).toHaveBeenCalled();
    expect(screen.getByText("2026-10-27")).toBeTruthy();
    expect(screen.getByText("discord")).toBeTruthy();
    expect(screen.getByText("2.5")).toBeTruthy();
    expect(screen.getByText("No signups in range.")).toBeTruthy(); // empty UTM table
  });

  it("shows the API's message for a rejected range instead of a raw 400", async () => {
    api.adminAnalyticsOverview.mockRejectedValue(new api.ApiError(400, JSON.stringify({ code: 3, message: "range is limited to 731 days" })));
    render(await AdminAnalyticsPage({ searchParams: sp({ from: "2020-01-01" }) }));
    expect(screen.getByText("range is limited to 731 days")).toBeTruthy();
  });
});
