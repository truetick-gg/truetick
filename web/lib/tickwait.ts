// TickWait (ADR-0105): parse an uploaded report and compute what the pages show.
//
// The formulas mirror the plugin's report/Derived.java one for one, so the
// numbers on a report page match what the server owner saw in chat. Every value
// is NaN when the inputs it needs weren't measured on that host — the page
// renders NaN as "—", never as 0 (a host that hides a counter must not read as
// a host that scored zero on it).

// Column order of every summed bucket in a schema-1 report. The same list lives
// in the plugin (Bucket.FIELDS) and the API (tickWaitFieldsV1); a test reads all
// three so they can't drift.
export const TICKWAIT_FIELDS = [
  "seconds", "wallUs",
  "schedSeconds", "schedWallUs", "schedTicks", "busyUs", "waitUs",
  "capUs", "selfUs", "outsideUs", "unattrUs", "maxWaitUs",
  "throttledSeconds", "throttledUs",
  "otherSeconds", "otherUs", "foreignSeconds", "foreignUs",
  "stealJ", "totalJ",
  "ticks", "paperTicks", "tickUs", "tickSchedTicks", "tickWorkUs", "tickWaitUs",
  "playersSum", "playersMax",
] as const;
export type TickWaitField = (typeof TICKWAIT_FIELDS)[number];
export type Bucket = { key: number } & Record<TickWaitField, number>;

export type TickWaitEnv = {
  os: string | null; kernel: string | null; java: string | null;
  serverSoftware: string | null; serverVersion: string | null; mcVersion: string | null;
  cpuModel: string | null; cgroup: string | null;
  allowedCpus: number; limitCores: number | null;
  schedstat: boolean; steal: boolean; paperTicks: boolean;
  /** /proc/stat was a per-container view (LXCFS): other work on the server's cores is unmeasured. */
  procStatVirtual: boolean;
};

export type TickWaitReport = {
  toolVersion: string;
  labels: { host: string | null; plan: string | null };
  env: TickWaitEnv;
  window: { firstMinute: number; lastMinute: number; minutes: number };
  totals: Bucket;
  withPlayers: Bucket;
  /** Hour of day (UTC 0–23) → bucket; only hours with data. */
  hourOfDay: Bucket[];
  /** Epoch hour → bucket, oldest first. */
  timeline: Bucket[];
};

const str = (v: unknown): string | null => (typeof v === "string" && v.trim() !== "" ? v : null);
const int = (v: unknown): number => (typeof v === "number" && Number.isFinite(v) ? v : NaN);

function toBucket(values: unknown, withKey: boolean): Bucket | null {
  if (!Array.isArray(values) || values.length !== TICKWAIT_FIELDS.length + (withKey ? 1 : 0)) return null;
  const nums = values.map(int);
  if (nums.some(n => Number.isNaN(n) || n < 0)) return null;
  const b = { key: withKey ? nums[0] : 0 } as Bucket;
  TICKWAIT_FIELDS.forEach((f, i) => { b[f] = nums[i + (withKey ? 1 : 0)]; });
  return b;
}

/** Parses the API-validated payload; null for anything that isn't a schema-1 report. */
export function parseTickWaitPayload(json: string): TickWaitReport | null {
  let raw: any;
  try { raw = JSON.parse(json); } catch { return null; }
  if (!raw || raw.schema !== 1 || !Array.isArray(raw.fields)) return null;
  if (raw.fields.join(",") !== TICKWAIT_FIELDS.join(",")) return null;
  const totals = toBucket(raw.totals, false);
  const withPlayers = toBucket(raw.withPlayers, false);
  if (!totals || !withPlayers) return null;
  const hourOfDay: Bucket[] = [];
  for (const row of Array.isArray(raw.hourOfDay) ? raw.hourOfDay : []) {
    const b = toBucket(row, true);
    if (!b) return null;
    hourOfDay.push(b);
  }
  const timeline: Bucket[] = [];
  for (const row of Array.isArray(raw.timeline) ? raw.timeline : []) {
    const b = toBucket(row, true);
    if (!b) return null;
    timeline.push(b);
  }
  const e = raw.env ?? {};
  const limit = typeof e.limitCores === "number" && e.limitCores > 0 ? e.limitCores : null;
  return {
    toolVersion: String(raw.tool?.version ?? ""),
    labels: { host: str(raw.labels?.host), plan: str(raw.labels?.plan) },
    env: {
      os: str(e.os), kernel: str(e.kernel), java: str(e.java),
      serverSoftware: str(e.serverSoftware), serverVersion: str(e.serverVersion), mcVersion: str(e.mcVersion),
      cpuModel: str(e.cpuModel), cgroup: str(e.cgroup),
      allowedCpus: typeof e.allowedCpus === "number" && e.allowedCpus > 0 ? e.allowedCpus : 0,
      limitCores: limit,
      schedstat: e.schedstat === true, steal: e.steal === true, paperTicks: e.paperTicks === true,
      procStatVirtual: e.procStatVirtual === true,
    },
    window: { firstMinute: int(raw.window?.firstMinute), lastMinute: int(raw.window?.lastMinute), minutes: int(raw.window?.minutes) },
    totals, withPlayers,
    hourOfDay: hourOfDay.sort((a, b) => a.key - b.key),
    timeline: timeline.sort((a, b) => a.key - b.key),
  };
}

export type Derived = {
  tps: number;
  /** Main thread per second of wall time (ms): on a CPU, waiting for one, neither. */
  busyPerSecondMs: number; waitPerSecondMs: number; idlePerSecondMs: number;
  /** Share of the time the main thread wanted a CPU that it spent waiting for one, 0–1. */
  waitShare: number;
  waitPerTickMs: number;
  /** Average tick between Paper's tick events, and its split (ms). */
  tickMs: number; tickWorkMs: number; tickWaitMs: number; tickOtherMs: number;
  betweenTickWaitPerSecondMs: number;
  /** Where the waiting came from, 0–1 each. */
  capShare: number; selfShare: number; outsideShare: number; unattrShare: number;
  mainThreadCores: number; otherThreadsCores: number; foreignCores: number;
  stealPct: number; avgPlayers: number; maxWaitInSecondMs: number;
};

/** Same formulas as the plugin's Derived.java. */
export function derive(b: Bucket): Derived {
  const secs = b.wallUs / 1e6;
  const tps = secs > 0 ? b.ticks / secs : NaN;
  const sched = b.schedSeconds > 0 && b.schedWallUs > 0;
  const schedWallMs = b.schedWallUs / 1000;
  const busyPerSecondMs = sched ? b.busyUs / schedWallMs : NaN;
  const waitPerSecondMs = sched ? b.waitUs / schedWallMs : NaN;
  const idlePerSecondMs = sched ? Math.max(0, 1000 - busyPerSecondMs - waitPerSecondMs) : NaN;
  const wanted = b.busyUs + b.waitUs;
  const waitShare = sched && wanted > 0 ? b.waitUs / wanted : NaN;
  const waitPerTickMs = sched && b.schedTicks > 0 ? b.waitUs / 1000 / b.schedTicks : NaN;
  const tickMs = b.paperTicks > 0 ? b.tickUs / 1000 / b.paperTicks : NaN;
  const split = b.tickSchedTicks > 0;
  const tickWorkMs = split ? b.tickWorkUs / 1000 / b.tickSchedTicks : NaN;
  const tickWaitMs = split ? b.tickWaitUs / 1000 / b.tickSchedTicks : NaN;
  const tickOtherMs = split && !Number.isNaN(tickMs) ? Math.max(0, tickMs - tickWorkMs - tickWaitMs) : NaN;
  const betweenTickWaitPerSecondMs = sched && split && b.tickSchedTicks === b.paperTicks
    ? Math.max(0, b.waitUs - b.tickWaitUs) / schedWallMs : NaN;
  const shareOf = (part: number) => (sched ? (b.waitUs > 0 ? part / b.waitUs : 0) : NaN);
  // Own threads vs other work needs throttling (the split starts from what the plan's share
  // leaves), the server's CPU and the cores' busy time; without any of them those waits are
  // "unattributed" and these two shares unknown, not 0. Same rule as Derived.java.
  const splitKnown = b.throttledSeconds > 0 && b.otherSeconds > 0 && b.foreignSeconds > 0;
  return {
    tps, busyPerSecondMs, waitPerSecondMs, idlePerSecondMs, waitShare, waitPerTickMs,
    tickMs, tickWorkMs, tickWaitMs, tickOtherMs, betweenTickWaitPerSecondMs,
    // throttling never readable → the plan's share is unknown, not 0 (those waits are "unattributed")
    capShare: b.throttledSeconds > 0 ? shareOf(b.capUs) : NaN,
    selfShare: splitKnown ? shareOf(b.selfUs) : NaN,
    outsideShare: splitKnown ? shareOf(b.outsideUs) : NaN,
    unattrShare: shareOf(b.unattrUs),
    mainThreadCores: sched ? b.busyUs / b.schedWallUs : NaN,
    otherThreadsCores: b.otherSeconds > 0 ? b.otherUs / (b.otherSeconds * 1e6) : NaN,
    foreignCores: b.foreignSeconds > 0 ? b.foreignUs / (b.foreignSeconds * 1e6) : NaN,
    stealPct: b.totalJ > 0 ? (100 * b.stealJ) / b.totalJ : NaN,
    avgPlayers: b.seconds > 0 ? b.playersSum / b.seconds : NaN,
    maxWaitInSecondMs: sched ? b.maxWaitUs / 1000 : NaN,
  };
}

/**
 * The totals of a listed report: ListTickWaitFleetReports cuts payloads down to
 * schema/tool/env/window/fields/totals. Null for anything else.
 */
export function parseTickWaitTotals(json: string): Bucket | null {
  let raw: any;
  try { raw = JSON.parse(json); } catch { return null; }
  if (!raw || raw.schema !== 1 || !Array.isArray(raw.fields) || raw.fields.join(",") !== TICKWAIT_FIELDS.join(",")) return null;
  return toBucket(raw.totals, false);
}

/** The hour of day (UTC) with the most waiting per second, among hours with at least minMinutes measured. */
export function worstHour(r: TickWaitReport, minMinutes = 30): Bucket | null {
  let worst: Bucket | null = null;
  let worstWait = -1;
  for (const b of r.hourOfDay) {
    if (b.schedSeconds < minMinutes * 60) continue;
    const w = derive(b).waitPerSecondMs;
    if (!Number.isNaN(w) && w > worstWait) { worstWait = w; worst = b; }
  }
  return worst;
}

// "—" is the not-measured mark everywhere on the TickWait pages.
export const NOT_MEASURED = "—";
export function fmtMs(v: number): string {
  if (Number.isNaN(v)) return NOT_MEASURED;
  return v >= 100 ? `${Math.round(v)} ms` : `${v.toFixed(1)} ms`;
}
export function fmtPct(share: number): string {
  if (Number.isNaN(share)) return NOT_MEASURED;
  const p = share * 100;
  return p > 0 && p < 1 ? "<1%" : `${Math.round(p)}%`;
}
export function fmtNum(v: number, digits: number): string {
  return Number.isNaN(v) ? NOT_MEASURED : v.toFixed(digits);
}
