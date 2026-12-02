// Why Start is disabled — the three reasons the server page computes (disk
// quota, then capacity, else the wallet; app/dashboard/servers/[id]/page.tsx).
// Only the wallet reason is something the owner can fix from the panel right
// now, so only it maps to a link: it used to be plain text, and a new account
// whose welcome credit ran out hit "Top up to start" with nothing to click
// (UI/UX audit 2026-09-23).
//
// The mapping is by the hint's text, not a prop the page passes, so the page
// (depicted by the help/landing screenshots, test/help-shots.test.ts) needn't
// change; test/start-hint.test.ts pins that the page still prints exactly
// these strings, so a reworded hint fails the test instead of losing its link.
//
// The page only produces the wallet reason when the balance was actually read
// as empty: members can't read the wallet (GetWallet is owner-only) and an
// unread balance counts as funded, so a member never sees the link. A
// platform admin viewing a customer's server can read that wallet and does
// see it — it opens the admin's own wallet, harmless but not the customer's.
export const HINT_QUOTA = "Over disk quota — free space first.";
export const HINT_CAPACITY = "At capacity — we don't oversell. Try again shortly.";
export const HINT_WALLET = "Top up to start — your wallet is empty.";

export function startHintAction(hint: string): { href: string; label: string } | undefined {
  return hint === HINT_WALLET ? { href: "/dashboard/wallet", label: "Top up" } : undefined;
}
