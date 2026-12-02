import { describe, it, expect } from "vitest";
import { deriveMoveOffer } from "@/lib/moveOffer";

// task 6 fix round 1: canMoveToNodeWithRoom (internal/api/ownermove.go,
// ownerMoveTarget) never looks at quotaExceeded or the wallet — it only
// checks whether the server's OWN node refuses it while another node in the
// region would accept it. So a server that is over quota (or unfunded) AND
// happens to sit on a full node in a region with room elsewhere would show
// "Move to a machine with room" and hide the quota/balance hint entirely —
// the customer pays a real downtime cost (a full data copy) for an offer
// that does not unblock them, and Start is still refused afterward for a
// reason they were never shown. The fix is a GATE (the offer must not exist
// at all), not a render-order change (which would leave it truthy-but-hidden
// — a state that bites the next reader of the component).
describe("deriveMoveOffer — capacity must be the OPERATIVE reason, not just an available one", () => {
  it("offers the move when capacity really is the reason (funded, under quota)", () => {
    expect(deriveMoveOffer({ canMoveToNodeWithRoom: true, moveSizeMb: 269, quotaExceeded: false, funded: true }))
      .toEqual({ sizeMb: 269 });
  });

  it("does NOT offer the move when the server is over disk quota, even though the node would accept it elsewhere", () => {
    expect(deriveMoveOffer({ canMoveToNodeWithRoom: true, moveSizeMb: 269, quotaExceeded: true, funded: true }))
      .toBeUndefined();
  });

  it("does NOT offer the move when the wallet is empty, even though the node would accept it elsewhere", () => {
    expect(deriveMoveOffer({ canMoveToNodeWithRoom: true, moveSizeMb: 269, quotaExceeded: false, funded: false }))
      .toBeUndefined();
  });

  it("does not offer the move when the API says no move is available, regardless of quota/balance", () => {
    expect(deriveMoveOffer({ canMoveToNodeWithRoom: false, moveSizeMb: 269, quotaExceeded: false, funded: true }))
      .toBeUndefined();
  });

  it("omits the size (0) rather than inventing one when it was not measured", () => {
    expect(deriveMoveOffer({ canMoveToNodeWithRoom: true, moveSizeMb: 0, quotaExceeded: false, funded: true }))
      .toEqual({ sizeMb: 0 });
    expect(deriveMoveOffer({ canMoveToNodeWithRoom: true, moveSizeMb: undefined, quotaExceeded: false, funded: true }))
      .toEqual({ sizeMb: 0 });
  });
});
