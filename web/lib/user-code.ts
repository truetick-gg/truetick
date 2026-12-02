// normalizeUserCode canonicalizes a device-flow user code (RFC 8628 §3.3,
// ADR-0084) before it's used for display, comparison, or ANY API call: trim,
// uppercase, strip whitespace/hyphens down to the raw alnum run, then
// re-insert the canonical hyphen for the standard 8-character shape.
// Anything that doesn't come out matching XXXX-XXXX is rejected outright —
// never partially normalized and forwarded, which would either 404
// confusingly against the control plane or (worse) collide with a different
// grant's code.
export function normalizeUserCode(v: string | null | undefined): string | null {
  if (!v) return null;
  let s = v.trim().toUpperCase().replace(/[\s-]/g, "");
  if (s.length === 8) s = `${s.slice(0, 4)}-${s.slice(4)}`;
  return /^[A-Z0-9]{4}-[A-Z0-9]{4}$/.test(s) ? s : null;
}
