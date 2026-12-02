// What a "limited" member's own panel (ADR-0077: per-server member access)
// may fetch and show. Extracted out of app/dashboard/servers/[id]/page.tsx
// the same way deriveMoveOffer (web/lib/moveOffer.ts) and buildNetworkRegions
// (web/lib/networkRegions.ts) were pulled out of the same file: that page is
// an async Server Component and cannot be rendered directly in vitest, so
// this decision logic gets a real test instead of none at all.

/**
 * GetWallet (requireMemberOf(..., "owner")) and GetAccountLimits
 * (requireMemberOf(..., "member")) both refuse a "limited" caller every
 * single time — that role ranks below both minimums. `fetch` already
 * degrades a real refusal to `null` via its own .catch (never an invented
 * balance/ceiling), so skipping the call for this role produces the exact
 * same value the API's own refusal would — just without firing a request
 * that is certain to be rejected.
 */
export function ownerScopedFetch<T>(memberRole: string, fetch: () => Promise<T | null>): Promise<T | null> {
  return memberRole === "limited" ? Promise.resolve(null) : fetch();
}

/**
 * ListNetworks is member-gated too (requireMemberOf(..., "member")), so a
 * "limited" caller's `network` lookup on the server-detail page always comes
 * back null — not because the proxy has no network, but because the read
 * itself was refused. NetworkManager's `!networkId` branch reads a null
 * network as "no network yet" and offers to create one, which is a false
 * claim whenever a network already exists — worse than an empty shell, and
 * an action (createNetworkAction) this role's API call would refuse anyway.
 * Simplest honest answer: don't offer the Network tab for this role at all.
 */
export function showsNetworkTab(isProxy: boolean, memberRole: string): boolean {
  return isProxy && memberRole !== "limited";
}

/**
 * GetFreeUsage (requireMemberOf(..., "member"), internal/api/freeusage_rpc.go)
 * refuses a "limited" caller the same as GetWallet/GetAccountLimits/
 * ListNetworks above — but it's only ever worth calling for a free-plan
 * server in the first place, so the two gates (plan, role) are combined here
 * into one named decision instead of a nested ternary at the call site,
 * mirroring showsNetworkTab's shape.
 */
export function shouldFetchFreeUsage(plan: string | undefined, memberRole: string): boolean {
  return plan === "free" && memberRole !== "limited";
}
