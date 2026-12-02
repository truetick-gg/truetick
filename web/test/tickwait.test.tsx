import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";
import fs from "fs";
import path from "path";
import { TICKWAIT_FIELDS, parseTickWaitPayload, parseTickWaitTotals, derive, worstHour, type Bucket } from "@/lib/tickwait";
import { tickwaitCalibration, tickwaitRelease } from "@/lib/tickwait-content";
import { TICKWAIT_ID_RE } from "@/lib/tickwait-format";

// ADR-0105. The plugin, the API and the page each hold the column list and the
// formulas; these tests pin them to one another and to the data on the page.

const api = vi.hoisted(() => ({
  getTickWaitReport: vi.fn(),
  listTickWaitFleetReports: vi.fn(),
}));
vi.mock("@/lib/api", () => ({
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
  getTickWaitReport: api.getTickWaitReport,
  listTickWaitFleetReports: api.listTickWaitFleetReports,
}));
vi.mock("next/navigation", () => ({
  notFound: () => { throw new Error("NEXT_NOT_FOUND"); },
}));

const ROOT = path.join(process.cwd(), "..");

function listFrom(src: string, re: RegExp): string[] {
  const m = src.match(re);
  if (!m) throw new Error("list not found");
  return [...m[1].matchAll(/"([A-Za-z]+)"/g)].map(x => x[1]);
}

/** A bucket built from per-second rates, like the plugin's BucketTest scenario. */
function bucket(key: number, seconds: number, over: Partial<Record<(typeof TICKWAIT_FIELDS)[number], number>> = {}): Bucket {
  const b = { key } as Bucket;
  for (const f of TICKWAIT_FIELDS) b[f] = 0;
  Object.assign(b, {
    seconds, wallUs: seconds * 1e6, schedSeconds: seconds, schedWallUs: seconds * 1e6, schedTicks: 20 * seconds,
    busyUs: 600_000 * seconds, waitUs: 124_000 * seconds, selfUs: 31_000 * seconds, outsideUs: 93_000 * seconds,
    maxWaitUs: 124_000, throttledSeconds: seconds, otherSeconds: seconds, otherUs: 100_000 * seconds, foreignSeconds: seconds, foreignUs: 300_000 * seconds,
    stealJ: 10 * seconds, totalJ: 4000 * seconds, ticks: 20 * seconds, paperTicks: 20 * seconds, tickUs: 800_000 * seconds,
    tickSchedTicks: 20 * seconds, tickWorkUs: 600_000 * seconds, tickWaitUs: 120_000 * seconds,
    playersSum: 3 * seconds, playersMax: 3,
  }, over);
  return b;
}
const row = (b: Bucket, withKey: boolean) => [...(withKey ? [b.key] : []), ...TICKWAIT_FIELDS.map(f => b[f])];

function payload(env: Record<string, unknown> = {}): string {
  const h1 = 483_335, h2 = 483_336;
  const hours = [bucket(h1, 3600), bucket(h2, 3600, { waitUs: 248_000 * 3600, outsideUs: 217_000 * 3600 })];
  const totals = bucket(0, 7200, {});
  for (const f of TICKWAIT_FIELDS) totals[f] = f === "maxWaitUs" || f === "playersMax" ? Math.max(hours[0][f], hours[1][f]) : hours[0][f] + hours[1][f];
  return JSON.stringify({
    schema: 1,
    tool: { name: "TickWait", version: "0.1.0" },
    labels: { host: "Some Host", plan: null },
    env: { os: "Linux amd64", kernel: "6.8.0-134-generic", java: "21", serverSoftware: "Paper", serverVersion: "git-Paper (MC: 1.21.11)",
      mcVersion: "1.21.11-R0.1-SNAPSHOT", cpuModel: "Intel Core Processor (Haswell, no TSX)", cgroup: "v2", allowedCpus: 1, limitCores: null,
      schedstat: true, steal: true, paperTicks: true, procStatVirtual: false, ...env },
    window: { firstMinute: h1 * 60, lastMinute: h2 * 60 + 59, minutes: 120 },
    fields: TICKWAIT_FIELDS,
    totals: row(totals, false),
    withPlayers: row(hours[1], false),
    hourOfDay: hours.map(b => row({ ...b, key: b.key % 24 }, true)),
    timeline: hours.map(b => row(b, true)),
  });
}

describe("TickWait column list", () => {
  it("is the same in the plugin, the API and the page", () => {
    const java = listFrom(fs.readFileSync(path.join(ROOT, "tickwait/src/main/java/gg/truetick/tickwait/sums/Bucket.java"), "utf8"), /FIELDS = \{([\s\S]*?)\};/);
    const go = listFrom(fs.readFileSync(path.join(ROOT, "internal/api/tickwait.go"), "utf8"), /tickWaitFieldsV1 = \[\]string\{([\s\S]*?)\n\}/);
    expect(java).toEqual([...TICKWAIT_FIELDS]);
    expect(go).toEqual([...TICKWAIT_FIELDS]);
  });
});

describe("derive", () => {
  it("matches the plugin's BucketTest scenario: both views add up", () => {
    const d = derive(bucket(0, 60));
    expect(d.tps).toBeCloseTo(20, 6);
    expect(d.busyPerSecondMs + d.waitPerSecondMs + d.idlePerSecondMs).toBeCloseTo(1000, 6);
    expect(d.waitPerSecondMs).toBeCloseTo(124, 6);
    expect(d.tickMs).toBeCloseTo(40, 6);
    expect(d.tickWorkMs + d.tickWaitMs + d.tickOtherMs).toBeCloseTo(40, 6);
    expect(d.betweenTickWaitPerSecondMs).toBeCloseTo(4, 6);
    expect(d.capShare).toBe(0);
    expect(d.selfShare).toBeCloseTo(0.25, 6);
    expect(d.outsideShare).toBeCloseTo(0.75, 6);
    expect(d.foreignCores).toBeCloseTo(0.3, 6);
    expect(d.stealPct).toBeCloseTo(0.25, 6);
  });

  it("leaves what wasn't measured as NaN, never 0", () => {
    const d = derive(bucket(0, 60, { schedSeconds: 0, schedWallUs: 0, busyUs: 0, waitUs: 0, tickSchedTicks: 0, paperTicks: 0, totalJ: 0, foreignSeconds: 0 }));
    for (const k of ["waitPerSecondMs", "waitShare", "capShare", "tickMs", "tickWaitMs", "stealPct", "foreignCores"] as const) {
      expect(Number.isNaN(d[k]), k).toBe(true);
    }
    expect(d.tps).toBeCloseTo(20, 6);
  });

  it("the plan's share is unknown, not 0, where throttling was never readable", () => {
    // Attribution.java then files all the waiting as unattributed; a 0% here would read as "the limit was never hit".
    const d = derive(bucket(0, 60, { throttledSeconds: 0, selfUs: 0, outsideUs: 0, unattrUs: 124_000 * 60 }));
    expect(Number.isNaN(d.capShare)).toBe(true);
    expect(Number.isNaN(d.selfShare)).toBe(true);
    expect(Number.isNaN(d.outsideShare)).toBe(true);
    expect(d.unattrShare).toBeCloseTo(1, 6);
  });

  it("own threads vs other work is unknown, not 0%, where other work on the cores wasn't measured", () => {
    // LXCFS: the plan's share is measured, the rest is unattributed (second review, IMP-2).
    const d = derive(bucket(0, 60, { foreignSeconds: 0, foreignUs: 0, selfUs: 0, outsideUs: 0, unattrUs: 124_000 * 60 }));
    expect(d.capShare).toBe(0);
    expect(Number.isNaN(d.selfShare)).toBe(true);
    expect(Number.isNaN(d.outsideShare)).toBe(true);
    expect(d.unattrShare).toBeCloseTo(1, 6);
  });
});

describe("parseTickWaitPayload", () => {
  it("reads a report and finds its busiest hour", () => {
    const r = parseTickWaitPayload(payload());
    expect(r).not.toBeNull();
    expect(r!.labels.host).toBe("Some Host");
    expect(r!.hourOfDay).toHaveLength(2);
    expect(worstHour(r!)!.key).toBe(483_336 % 24);
  });

  it("refuses anything that isn't a schema-1 report with our columns", () => {
    const good = JSON.parse(payload());
    for (const bad of [
      "not json",
      JSON.stringify({ ...good, schema: 2 }),
      JSON.stringify({ ...good, fields: [...good.fields].reverse() }),
      JSON.stringify({ ...good, totals: good.totals.slice(1) }),
      JSON.stringify({ ...good, totals: good.totals.map((v: number, i: number) => (i === 0 ? -1 : v)) }),
    ]) {
      expect(parseTickWaitPayload(bad)).toBeNull();
    }
  });
});

describe("/tickwait content", () => {
  it("calibration rows are measurements that add up, not typed-in copy", () => {
    const k = tickwaitCalibration.kernel;
    expect(k.runs.length).toBeGreaterThanOrEqual(3);
    for (const r of k.runs) {
      // a thread's time on a CPU plus its run-queue wait can't exceed the window
      expect(r.runtimeMs + r.waitMs).toBeLessThanOrEqual(k.windowMs + 10);
      expect(r.throttledMs).toBeLessThanOrEqual(r.waitMs + 2);
    }
    const o = tickwaitCalibration.overhead;
    expect(o.readUs).toBeGreaterThan(0);
    expect(o.samplerMsPerSecond).toBeGreaterThan(0);
    expect(tickwaitCalibration.paper.runs.length).toBeGreaterThanOrEqual(3);
    for (const p of tickwaitCalibration.paper.runs) {
      expect(p.capShare + p.selfShare + p.outsideShare).toBeLessThanOrEqual(1.001);
      expect(p.waitShare).toBeGreaterThanOrEqual(0);
      // work + waiting can't exceed the tick (the rest is GC, disk, locks); 0.1 ms of rounding
      expect(p.tickWorkMs + p.tickWaitMs).toBeLessThanOrEqual(p.tickMs + 0.1);
    }
  });

  it("links are either published https URLs or empty — never a placeholder", () => {
    for (const k of ["downloadUrl", "modrinthUrl", "hangarUrl", "sourceUrl"] as const) {
      const v = tickwaitRelease[k];
      expect(v === "" || /^https:\/\//.test(v), `${k}=${v}`).toBe(true);
    }
  });

  it("report ids accept the API's alphabet only", () => {
    expect(TICKWAIT_ID_RE.test("k3x9p2abcd")).toBe(true);
    for (const bad of ["k3x9p2abc", "K3X9P2ABCD", "k3x9p2abc0", "k3x9p2abcl", "../etc/pwd"]) expect(TICKWAIT_ID_RE.test(bad)).toBe(false);
  });
});

describe("/tickwait/r/<id>", () => {
  beforeEach(() => {
    api.getTickWaitReport.mockReset();
  });

  async function renderReport(meta: Record<string, unknown>) {
    const { default: Page } = await import("@/app/(marketing)/tickwait/r/[id]/page");
    api.getTickWaitReport.mockResolvedValue({
      id: "k3x9p2abcd", createdAtUnix: 1_760_200_000, pluginVersion: "0.1.0", hostLabel: "Some Host", planLabel: "",
      serverSoftware: "Paper", mcVersion: "1.21.11", cpuModel: "Intel", fleetRegion: "", windowStartUnix: 483_335 * 3600,
      windowEndUnix: 483_336 * 3600 + 3599, minutes: 120, payloadJson: payload(), ...meta,
    });
    render(await Page({ params: Promise.resolve({ id: "k3x9p2abcd" }) }));
  }

  it("says the labels are the uploader's, and shows computed numbers", async () => {
    await renderReport({});
    expect(screen.getByText(/As entered by whoever uploaded it, not checked by TrueTick/)).toBeTruthy();
    // labels are isolated, so a right-to-left override in one can't reorder the page around it
    expect(screen.getByText("Some Host").tagName).toBe("BDI");
    expect(screen.getByText(/checks that they add up, not that they.re genuine/)).toBeTruthy();
    expect(screen.queryByText(/TrueTick.s server machines/)).toBeNull();
    // waited 186 ms/s on average across the two hours: (124 + 248) / 2
    expect(screen.getByText("186")).toBeTruthy();
    expect(screen.getByText("none reported")).toBeTruthy();
    // the busiest hour says which hours could qualify, so a taller bar from a short hour doesn't contradict it
    expect(screen.getByText(/Of the hours with at least 30 minutes measured, the most waiting was around/)).toBeTruthy();
    expect(screen.queryByText(/its own version of \/proc\/stat/)).toBeNull();
  });

  it("only the API's fleet field earns the TrueTick line, and it vouches for where, not who", async () => {
    await renderReport({ fleetRegion: "eu" });
    const line = screen.getByText(/Sent from one of TrueTick.s server machines in Europe/);
    expect(line.textContent).toMatch(/not who sent it/);
  });

  it("a host without a cgroup reads as not measured, and an LXCFS host says what it couldn't see", async () => {
    await renderReport({ payloadJson: payload({ cgroup: "none", procStatVirtual: true }) });
    expect(screen.queryByText("none reported")).toBeNull();
    expect(screen.getByText(/its own version of \/proc\/stat/)).toBeTruthy();
  });

  it("is never indexed", async () => {
    const { generateMetadata } = await import("@/app/(marketing)/tickwait/r/[id]/page");
    const m = await generateMetadata({ params: Promise.resolve({ id: "k3x9p2abcd" }) });
    expect(m.robots).toEqual({ index: false, follow: false });
  });

  it("an unknown or malformed id is a 404, not an API call", async () => {
    const { default: Page } = await import("@/app/(marketing)/tickwait/r/[id]/page");
    await expect(Page({ params: Promise.resolve({ id: "../../x" }) })).rejects.toThrow("NEXT_NOT_FOUND");
    expect(api.getTickWaitReport).not.toHaveBeenCalled();
  });
});

describe("/tickwait", () => {
  it("shows the honest empty state until our nodes have reports, and no dead download link", async () => {
    api.listTickWaitFleetReports.mockResolvedValue([]);
    const { default: Page } = await import("@/app/(marketing)/tickwait/page");
    render(await Page());
    expect(screen.getByText(/None listed yet/)).toBeTruthy();
    if (!tickwaitRelease.downloadUrl) expect(screen.getByText(/isn.t published yet/)).toBeTruthy();
    // calibration numbers come from the JSON
    for (const r of tickwaitCalibration.kernel.runs) expect(screen.getAllByText(`${r.waitMs.toLocaleString("en-US")} ms`).length).toBeGreaterThan(0);
    for (const p of tickwaitCalibration.paper.runs) expect(screen.getAllByText(p.label).length).toBeGreaterThan(0);
    expect(screen.getByText(new RegExp(`about\\s+${tickwaitCalibration.overhead.readUs}\\s+µs each`))).toBeTruthy();
    // the same authorship line as the README, the GitHub release and Hangar (founder, 2026-10-12)
    expect(screen.getByText(/TickWait was written with Claude, Anthropic.s AI, and tested on TrueTick.s servers/)).toBeTruthy();
  });

  it("lists featured reports from their totals — the API sends nothing else", async () => {
    // the shape ListTickWaitFleetReports sends: internal/api tickWaitTotalsOnly
    const full = JSON.parse(payload());
    const slim = JSON.stringify({ schema: full.schema, tool: full.tool, env: full.env, window: full.window, fields: full.fields, totals: full.totals });
    expect(parseTickWaitPayload(slim)).toBeNull();
    expect(parseTickWaitTotals(slim)).not.toBeNull();
    api.listTickWaitFleetReports.mockResolvedValue([{
      id: "k3x9p2abcd", createdAtUnix: 1_760_200_000, pluginVersion: "0.1.0", hostLabel: "", planLabel: "", serverSoftware: "Paper",
      mcVersion: "1.21.11", cpuModel: "Intel", fleetRegion: "na", windowStartUnix: 0, windowEndUnix: 0, minutes: 120, payloadJson: slim,
    }]);
    const { default: Page } = await import("@/app/(marketing)/tickwait/page");
    render(await Page());
    expect(screen.getByText("186 ms / s")).toBeTruthy();
  });

  it("is in the sitemap; report pages are not", async () => {
    const { default: sitemap } = await import("@/app/sitemap");
    const urls = sitemap().map(e => e.url);
    expect(urls).toContain("https://truetick.gg/tickwait");
    expect(urls.some(u => u.includes("/tickwait/r/"))).toBe(false);
  });
});
