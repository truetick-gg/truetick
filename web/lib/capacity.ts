// Client-safe capacity helpers + type. `lib/api.ts` is `server-only` (it holds the
// API key), so anything a CLIENT component needs (the Capacity shape + the pure
// fits/freeSlots math) lives here. `lib/api.ts` re-exports these so server code can
// keep importing them from one place. getCapacity() (the fetch) stays in lib/api.
export type CpuTier = { ramMb: number; cpus: number };
export type Capacity = { coresUsable: number; coresUsed: number; ramUsableMb: number; ramUsedMb: number; activeServers: number; cpusPerServer: number; maxServersPerAccount: number; diskFreeMb: number; diskTotalMb: number; cpuTiers: CpuTier[] };

// cpusForRam mirrors the server's lifecycle.CPUsForRAM: first tier whose ramMb >=
// the request; over-top → top tier; no tiers → flat cpusPerServer fallback.
export function cpusForRam(cap: Capacity, ramMb: number): number {
  const tiers = [...(cap.cpuTiers ?? [])].sort((a, b) => a.ramMb - b.ramMb);
  for (const t of tiers) if (ramMb <= t.ramMb) return t.cpus;
  if (tiers.length) return Math.max(tiers[tiers.length - 1].cpus, cap.cpusPerServer || 1);
  return cap.cpusPerServer || 1;
}

// A server of `ramMb` fits when BOTH a CPU slot and the RAM are available (1e-9
// tolerance absorbs float rounding on cores).
//
// This is the COARSE combined-core check, and it stopped mirroring the node's
// admission on 2026-07-24, when admit() split cores into two disjoint budgets:
// paid (coresUsable - freePoolCores) and free (freePoolCores alone).
// coresUsable is already net of headroom on the wire — the snapshot sends
// Cores - HeadroomCores (internal/lifecycle/controller.go), so subtracting
// headroom again here would double-count it. The panel cannot compute that
// answer at all — capacityToPB (internal/api/capacity.go) does not put
// paidCoresUsed or freePoolCores on the wire. So on a node with a NON-EMPTY
// free pool (na-2 and eu-1 in production) this can read "fits" while the node
// refuses the wake; where freePoolCores is 0 the two checks are identical, so
// this divergence explains nothing there.
//
// Use startSlotFree below wherever the control plane's own answer is available;
// this stays the honest best-effort estimate for the create/capacity displays
// that have no such answer.
export function fits(cap: Capacity, ramMb: number): boolean {
  return cap.coresUsed + cpusForRam(cap, ramMb) <= cap.coresUsable + 1e-9 && cap.ramUsedMb + ramMb <= cap.ramUsableMb;
}

// startSlotFree decides whether the server detail page's Start button is
// enabled on capacity grounds (whole-branch review, CRITICAL 1b).
//
// The authoritative answer wins where there is one. `canMoveToNodeWithRoom`
// is not a UI hint: api.ownerMoveTarget produces it by running
// migrateCapacityGate — the node's real paid/free admission math — against
// the server's OWN node, so `true` IS the control plane saying this wake will
// be refused. Deriving Start from `fits()` alone left the two disagreeing on
// exactly the nodes that matter: Start enabled, startHint empty, and the
// paragraph beside it saying the machine is full.
//
// `cap === null` (the node could not be read, or the fetch failed) is NOT a
// claim of a full node and stays permissive — pressing Start and getting the
// node's own answer beats a client-side refusal we cannot back. An offer
// outranks it anyway, because an offer is a measurement.
export function startSlotFree(params: { cap: Capacity | null; ramMb: number; canMoveToNodeWithRoom: boolean }): boolean {
  if (params.canMoveToNodeWithRoom) return false;
  return params.cap ? fits(params.cap, params.ramMb) : true;
}
export function freeSlots(cap: Capacity): number {
  return Math.max(0, Math.floor((cap.coresUsable - cap.coresUsed) / (cap.cpusPerServer || 1) + 1e-9));
}

// Free slots for a SPECIFIC RAM tier: min of CPU slots and RAM slots. The old
// cores-only count showed free slots while RAM was exhausted, contradicting
// the disabled Create button.
export function freeSlotsFor(cap: Capacity, ramMb: number): number {
  const cost = cpusForRam(cap, ramMb);
  const coreSlots = cost > 0 ? Math.floor((cap.coresUsable - cap.coresUsed) / cost + 1e-9) : 0;
  const ramSlots = ramMb > 0 ? Math.floor((cap.ramUsableMb - cap.ramUsedMb) / ramMb + 1e-9) : 0;
  return Math.max(0, Math.min(coreSlots, ramSlots));
}
