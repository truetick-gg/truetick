// Time and duration formatting shared by the TickWait pages. Everything is UTC:
// a report is read by people in many time zones and the hour-of-day profile is
// bucketed in UTC by the plugin, so local time would silently shift the bars.

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

const pad = (n: number) => String(n).padStart(2, "0");

/** "2026-10-11 19:32 UTC" */
export function utcMinute(unixSeconds: number): string {
  const d = new Date(unixSeconds * 1000);
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())} ${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())} UTC`;
}

/** "Oct 11, 2026" */
export function utcDay(unixSeconds: number): string {
  const d = new Date(unixSeconds * 1000);
  return `${MONTHS[d.getUTCMonth()]} ${d.getUTCDate()}, ${d.getUTCFullYear()}`;
}

/** Epoch hour → "Oct 11 19:00" */
export function utcHourLabel(epochHour: number): string {
  const d = new Date(epochHour * 3_600_000);
  return `${MONTHS[d.getUTCMonth()]} ${d.getUTCDate()} ${pad(d.getUTCHours())}:00`;
}

/** Hour of day → "19:00 UTC" */
export function hourOfDayLabel(h: number): string {
  return `${pad(h)}:00 UTC`;
}

/** Measured minutes → "45 min", "14 h 32 min", "3 d 7 h" */
export function measuredDuration(minutes: number): string {
  if (!Number.isFinite(minutes) || minutes < 0) return "—";
  if (minutes < 60) return `${minutes} min`;
  const h = Math.floor(minutes / 60);
  if (h < 48) return `${h} h ${minutes % 60} min`;
  return `${Math.floor(h / 24)} d ${h % 24} h`;
}

/** Report ids are 10 characters from the API's alphabet (no 0/o/1/l). */
export const TICKWAIT_ID_RE = /^[a-km-np-z2-9]{10}$/;

export const REGION_NAMES: Record<string, string> = { na: "North America", eu: "Europe" };
