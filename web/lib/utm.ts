// First-touch campaign tags (utm_source/medium/campaign) for signup attribution.
// Held in the tab's sessionStorage — not a cookie — from the landing URL until
// signup posts them; the API stores them on the new account (privacy page §1).
// gclid/fbclid are deliberately NOT read: they are advertising identifiers.

export type Utm = { source: string; medium: string; campaign: string };

const KEY = "tt_utm";
const EMPTY: Utm = { source: "", medium: "", campaign: "" };

function fromSearch(search: string): Utm | null {
  const p = new URLSearchParams(search);
  const utm = { source: p.get("utm_source") ?? "", medium: p.get("utm_medium") ?? "", campaign: p.get("utm_campaign") ?? "" };
  return utm.source || utm.medium || utm.campaign ? utm : null;
}

function stored(): Utm | null {
  try {
    const raw = sessionStorage.getItem(KEY);
    if (!raw) return null;
    const v = JSON.parse(raw);
    return { source: String(v.source ?? ""), medium: String(v.medium ?? ""), campaign: String(v.campaign ?? "") };
  } catch {
    return null; // storage disabled or a corrupt value: no attribution, never an error
  }
}

// captureUtm remembers the URL's tags unless this tab already has some
// (first touch wins), and returns whatever the tab now carries.
export function captureUtm(search: string): Utm {
  const have = stored();
  if (have) return have;
  const fresh = fromSearch(search);
  if (!fresh) return EMPTY;
  try {
    sessionStorage.setItem(KEY, JSON.stringify(fresh));
  } catch {
    // storage disabled: still attribute a direct landing on /signup
  }
  return fresh;
}
