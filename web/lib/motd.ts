// Shared MOTD validation — mirrors the API’s validateMotd (128 chars, single
// line, no control characters). Returns an error message or null.
export function validateMotd(motd: string): string | null {
  if ([...motd].length > 128) return "Max 128 characters";
  // C0 (U+0000-001F), DEL (U+007F), C1 (U+0080-009F), Unicode line/para
  // separators (U+2028, U+2029) — mirrors the Go API validator.
  // eslint-disable-next-line no-control-regex
  if (/[\x00-\x1f\x7f\x80-\x9f\u2028\u2029]/.test(motd)) return "Must be a single line without control characters";
  return null;
}
