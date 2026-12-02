import { describe, it, expect } from "vitest";
import { startSlotFree, type Capacity } from "@/lib/capacity";

// Whole-branch review, CRITICAL 1b. `fits()` is the COARSE combined-core
// check (coresUsed + cost <= coresUsable). The node's real admission — and
// migrateCapacityGate, which the move offer is derived from — uses the
// paid/free core SPLIT that landed on 2026-07-24, and capacityToPB does not
// ship PaidCoresUsed/FreePoolCores at all. So on any node with a non-empty
// free pool (na-2 and eu-1 in production) the panel CANNOT compute the same
// answer: a paid server could read as fitting while admission refuses.
//
// The fix is not to reimplement the split in TypeScript — the numbers are not
// on the wire. It is to let the authoritative answer win where we have one:
// canMoveToNodeWithRoom === true IS the control plane saying this wake will
// be refused (ownerMoveTarget measures exactly that against the server's own
// node), so Start disables and the offer replaces the hint. Coherent instead
// of a full-machine paragraph beside an enabled button.
const cap = (over: Partial<Capacity> = {}): Capacity => ({
  coresUsable: 8,
  coresUsed: 0,
  ramUsableMb: 16384,
  ramUsedMb: 0,
  activeServers: 0,
  cpusPerServer: 1,
  maxServersPerAccount: 5,
  diskFreeMb: 0,
  diskTotalMb: 0,
  cpuTiers: [],
  ...over,
});

describe("startSlotFree", () => {
  it("is false when the control plane says this server's own node cannot admit it, even though the coarse check fits", () => {
    // The exact production shape: plenty of combined cores free, so fits()
    // says yes, while the node's paid budget is exhausted by the free pool.
    expect(startSlotFree({ cap: cap(), ramMb: 2048, canMoveToNodeWithRoom: true })).toBe(false);
  });

  it("falls back to the coarse check when there is no rescue offer", () => {
    expect(startSlotFree({ cap: cap(), ramMb: 2048, canMoveToNodeWithRoom: false })).toBe(true);
    expect(startSlotFree({ cap: cap({ ramUsedMb: 16000 }), ramMb: 2048, canMoveToNodeWithRoom: false })).toBe(false);
  });

  // Unknown capacity is not a claim of a full node — the pre-existing
  // fail-soft-to-permissive convention on this page, and the one that made
  // CRITICAL 1a's false "This machine is full" possible beside an enabled
  // Start. It stays, because pressing Start and getting the node's own answer
  // is more honest than a client-side refusal we cannot back.
  it("stays permissive when the capacity could not be read at all", () => {
    expect(startSlotFree({ cap: null, ramMb: 2048, canMoveToNodeWithRoom: false })).toBe(true);
  });

  // ...but a live offer outranks even that: the control plane measured the
  // refusal itself, so this is not an unknown.
  it("is false on a live offer even when the capacity read failed", () => {
    expect(startSlotFree({ cap: null, ramMb: 2048, canMoveToNodeWithRoom: true })).toBe(false);
  });
});
