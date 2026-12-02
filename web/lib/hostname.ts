// The wake-proxy matches the MC handshake's ServerAddress against the stored
// hostname case-insensitively (byHost keys are lower-cased on both sides), and
// the first label must survive DNS (lowercase a-z, 0-9, dashes). parseLabel
// lower-cases here too so an id stays canonical and cannot collide with
// another account's id on the shared join hostname.
export function parseLabel(raw: string): string {
  return raw
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 63)
    .replace(/-+$/g, "");
}

export function serverHostname(label: string, domain?: string): string {
  return domain ? `${label}.${domain}` : label;
}

// Reserved first-labels a server may not claim on the apex — they collide with
// system subdomains or per-node wildcards. Mirror of internal/api/hostnames.go
// reservedLabels (excluding "*", which is sweep-defense only: parseLabel
// strips it, so it can never reach here as user input).
export const RESERVED_LABELS = new Set<string>([
  "www", "app", "api", "docs", "mc", "cdn", "mail", "ns1", "ns2", "blog",
  "status", "support", "admin", "dev", "staging", "static", "assets", "img",
  "cf-proxy", "na", "na1", "na2", "eu",
]);

export function isReservedLabel(label: string): boolean {
  return RESERVED_LABELS.has(label.toLowerCase());
}
