// Mirrors internal/api/hostnames.go ValidLabel — the API is the gate; this
// only spares a round trip for a name that can never pass.
const LABEL = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

export function isValidServerName(name: string): boolean {
  return LABEL.test(name);
}

// The part of the server's hostname after its name. Read from the server's
// own hostname so dev ("x.dev.truetick.gg") and prod agree without a constant.
export function nameSuffix(hostname: string): string {
  const dot = hostname.indexOf(".");
  return dot < 0 ? "" : hostname.slice(dot);
}

// Dates arrive from the API as RFC3339; the panel never computes one.
export function formatDay(rfc3339: string): string {
  if (!rfc3339) return "";
  const d = new Date(rfc3339);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleDateString("en-US", { month: "short", day: "numeric", year: "numeric", timeZone: "UTC" });
}
