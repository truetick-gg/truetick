// deriveMoveOffer decides whether the server detail page offers the owner a
// rescue move (ADR-0073, task 6/6-fix-round-1). Extracted out of page.tsx —
// which is an async Server Component and cannot be rendered directly in
// vitest — the same way buildNetworkRegions (web/lib/networkRegions.ts) was
// pulled out of the same file so its decision logic gets a real test instead
// of "no test at all" (that file's own history).
//
// canMoveToNodeWithRoom (internal/api/ownermove.go, ownerMoveTarget) is the
// API's LIVE answer to "does this server's OWN node refuse it while another
// node in the region would accept it" — it checks not-already-moving,
// hibernated, own-node-lacks-room, cooldown elapsed, a Mover being
// configured, no hard blockers, and a target existing. It does NOT look at
// quotaExceeded or the wallet balance, because those are not the node's
// concern.
//
// That means canMoveToNodeWithRoom can be true on a server whose Start is
// ACTUALLY refused for quota or balance, not capacity — and unconditionally
// showing the move offer in that case buries the real reason (quota/balance)
// behind an offer that does not fix it: the customer pays a real downtime
// cost (a full data copy) for a move, and Start is still refused afterward
// for a reason they were never told about (task 6 fix round 1 review).
//
// The fix is a GATE, not a reordering of which hint renders: the offer must
// not exist at all unless capacity is the OPERATIVE reason, using the same
// two conditions startHint already checks to decide it is on the capacity
// branch (quota first, then balance). Once the customer clears whichever of
// those is blocking them, the offer appears on its own on the next render —
// no extra state anywhere. canMoveToNodeWithRoom itself is never
// re-derived here; it stays exactly the API's own answer.
export function deriveMoveOffer(params: {
  canMoveToNodeWithRoom: boolean;
  moveSizeMb: number | undefined;
  quotaExceeded: boolean;
  funded: boolean;
}): { sizeMb: number } | undefined {
  if (!params.canMoveToNodeWithRoom) return undefined;
  if (params.quotaExceeded || !params.funded) return undefined;
  return { sizeMb: params.moveSizeMb ?? 0 };
}
