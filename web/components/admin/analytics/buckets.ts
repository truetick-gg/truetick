// UTC bucket axis for the admin analytics charts. The control plane returns
// only non-empty buckets; the chart must draw every bucket in the range so an
// empty day reads as a zero, not as a gap that silently joins its neighbours.
const DAY_MS = 86_400_000;

function parseDay(d: string): number {
  return Date.parse(`${d}T00:00:00Z`);
}
function fmt(ms: number): string {
  return new Date(ms).toISOString().slice(0, 10);
}

// Monday of the ISO week (UTC) — same as Postgres date_trunc('week', …).
export function weekStart(day: string): string {
  const ms = parseDay(day);
  const dow = new Date(ms).getUTCDay(); // 0 = Sunday
  return fmt(ms - ((dow + 6) % 7) * DAY_MS);
}

export function bucketAxis(from: string, to: string, bucket: "day" | "week"): string[] {
  const out: string[] = [];
  const end = parseDay(to);
  if (Number.isNaN(end) || Number.isNaN(parseDay(from))) return out;
  const step = bucket === "week" ? 7 * DAY_MS : DAY_MS;
  for (let t = parseDay(bucket === "week" ? weekStart(from) : from); t <= end; t += step) out.push(fmt(t));
  return out;
}

export function addDays(day: string, n: number): string {
  return fmt(parseDay(day) + n * DAY_MS);
}

export function isDay(s: unknown): s is string {
  return typeof s === "string" && /^\d{4}-\d{2}-\d{2}$/.test(s) && !Number.isNaN(parseDay(s));
}
