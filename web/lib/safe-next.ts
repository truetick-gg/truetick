// safeNext validates a post-login/-signup return path. Only same-origin panel
// paths (/dashboard…) and the invite page (/invite?token=…) are allowed —
// anything else is an open redirect waiting to happen.
//
// Fix round 1 (review of ADR-0084 Task 6): a plain substring check on "/.."
// missed PERCENT-ENCODED dot-segments — "/dashboard/%2e%2e/login",
// "/dashboard/%2E%2E/%2e%2e/api/logout", "/dashboard/.%2e/x" all start with
// "/dashboard" and contain no literal "..", yet resolve OUTSIDE /dashboard
// once decoded. The WHATWG URL parser normalizes single-/double-dot path
// segments (including their case-insensitive %2e-encoded forms) as part of
// spec-required path parsing (RFC 3986 §5.2.4), so parsing against a fixed,
// unresolvable base and re-checking the NORMALIZED pathname closes this for
// any encoding, not just the three cases found in review.
//
// The URL parser also strips ASCII tab/newline from the input entirely
// (so "/dashboard\n" would otherwise silently normalize to the valid
// "/dashboard") and treats a leading "//" or "/\" as the start of a new
// authority (protocol-relative), which the origin check below only catches
// when it changes the origin — "/dashboard//evil.com" stays same-origin and
// under the /dashboard prefix. So the original raw-input rejections for
// control characters, "//" and "\" run FIRST, unchanged, before any URL
// parsing sees the string.
export function safeNext(v: string | null | undefined): string | null {
  if (!v) return null;
  if (v.includes("//") || v.includes("\\")) return null;
  if (/[\u0000-\u001f\u007f]/.test(v)) return null;
  let u: URL;
  try {
    u = new URL(v, "https://x.invalid");
  } catch {
    return null;
  }
  // Catches absolute URLs (https://evil.com), protocol-relative (//evil.com,
  // already blocked above too) and opaque-origin schemes (javascript:) alike.
  if (u.origin !== "https://x.invalid") return null;
  // /invite is the one page outside the panel a visitor must return to after
  // logging in or signing up (the token is in its query) — UI/UX wave 1.
  const inPanel = u.pathname === "/dashboard" || u.pathname.startsWith("/dashboard/");
  if (!inPanel && u.pathname !== "/invite") return null;
  return `${u.pathname}${u.search}${u.hash}`;
}
