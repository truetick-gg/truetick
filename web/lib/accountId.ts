/** Truncate a UUID-like account id for display: keep first 8 chars, ellipsis, last 4. */
export function truncateAccountId(id: string): string {
  if (id.length <= 14) return id;
  return `${id.slice(0, 8)}…${id.slice(-4)}`;
}
