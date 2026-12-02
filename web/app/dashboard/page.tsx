import { requireSession, forceLogout } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { listServers, getWallet, ApiError, type Server } from "@/lib/api";
import { myAccounts } from "@/lib/myAccounts";
import { microsToUsd } from "@/lib/money";
import { ServersEmptyOrList } from "@/components/dashboard/ServersEmptyOrList";

export const metadata = { title: "Servers" };

export default async function ServersPage() {
  // Plain requireSession() — NOT { revalidate: true }. This page renders
  // under LivePoller (every 8s, every open tab, forever): revalidate would
  // call getUserSecurity on EVERY tick, and a tick whose probe can't be read
  // (a timeout/deploy blip) would throw SessionCheckUnavailable and fail the
  // render for someone merely idling here.
  // Instead we handle the ONE error that actually means "your membership is
  // gone": listServers' own requireMemberOf returns NotFound when the
  // caller's role is "" (removed from the account) — see
  // servers/[id]/page.tsx for the same call-specific-error precedent.
  const s = await requireSession();
  let servers: Server[];
  try {
    servers = await listServers(callerOf(s));
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return forceLogout();
    throw e; // timeout/500/anything else: surface it, never log anyone out for it
  }

  // CreateServer is member-gated (requireMemberOf(..., "member")) — a
  // "limited" caller is refused every time, so the button/link that would
  // trigger it must not appear for them (ownerScopedFetch's sibling rule in
  // web/lib/limitedMemberView.ts: never offer an action this role's API call
  // is certain to reject).
  const canCreate = s.memberRole !== "limited";
  // The empty state names the real balance (GetWallet is owner-only). Read
  // only for an owner with no servers yet — the one screen that shows it — and
  // a failed read just leaves the line out: this page must not error for it.
  const balance = s.memberRole === "owner" && servers.length === 0
    ? await getWallet(callerOf(s)).then((w) => microsToUsd(w.balanceMicros)).catch(() => undefined)
    : undefined;
  // Other accounts this user belongs to, named on the empty state: a member
  // who lands in their own empty account (another device, or before the
  // remembered-account cookie existed) otherwise reads it as "I got kicked".
  // Best-effort like the balance — a failed read just leaves the hint out.
  // myAccounts: the layout already made this call for the account menu in
  // the same render, so this is a cache hit, not a second request.
  const otherAccounts = servers.length === 0
    ? await myAccounts(s.accountId, s.userId)
        .then((as) => as.filter((a) => a.accountId !== s.accountId).map((a) => ({ accountId: a.accountId, name: a.name })))
        .catch(() => [])
    : [];
  return <ServersEmptyOrList servers={servers} canCreate={canCreate} balance={balance} otherAccounts={otherAccounts} />;
}
