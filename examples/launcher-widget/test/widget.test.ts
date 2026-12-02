import { describe, it, expect } from "vitest";
import { renderSignedIn } from "../src/widget";

describe("renderSignedIn", () => {
  it("shows real counts, join addresses, and an honest unknown player count", () => {
    const el = document.createElement("div");
    renderSignedIn(el, {
      my: [{ id: "alpha", address: "alpha.truetick.gg:25565", state: "running", role: "owner", playersOnline: 3 }],
      shared: [{ id: "bravo", address: "bravo.truetick.gg:25565", state: "hibernated", role: "member" }],
    }, { tab: "my", onTab: () => {}, onCreate: () => {}, onManage: () => {}, onSignOut: () => {} });
    expect(el.textContent).toContain("My Servers (1)");
    expect(el.textContent).toContain("Shared Servers (1)");
    expect(el.textContent).toContain("alpha.truetick.gg:25565");
    expect(el.textContent).toContain("3 online");
  });
  it("renders the empty state", () => {
    const el = document.createElement("div");
    renderSignedIn(el, { my: [], shared: [] }, { tab: "my", onTab: () => {}, onCreate: () => {}, onManage: () => {}, onSignOut: () => {} });
    expect(el.textContent).toContain("No servers yet");
  });
  // ADR-0084 final review I3: a private network backend has no public address
  // (the API sends it empty) — the row must say how to join, not show an
  // empty address with a Copy button that copies nothing.
  it("shows 'Join via network' and no Copy button when the address is empty", () => {
    const el = document.createElement("div");
    renderSignedIn(el, { my: [{ id: "lobby", address: "", state: "running", role: "owner" }], shared: [] },
      { tab: "my", onTab: () => {}, onCreate: () => {}, onManage: () => {}, onSignOut: () => {} });
    expect(el.textContent).toContain("Join via network");
    expect(el.querySelector(".tt-copy")).toBeNull();
  });
  it("treats an absent address the same as an empty one", () => {
    const el = document.createElement("div");
    renderSignedIn(el, { my: [], shared: [{ id: "lobby", state: "running", role: "member" }] },
      { tab: "shared", onTab: () => {}, onCreate: () => {}, onManage: () => {}, onSignOut: () => {} });
    expect(el.textContent).toContain("Join via network");
    expect(el.querySelector(".tt-copy")).toBeNull();
  });
  // ADR-0084 final review C1: the API no longer returns the owning account's
  // name, so a shared row shows no owner line at all.
  it("shows no owner line on the Shared tab", () => {
    const el = document.createElement("div");
    renderSignedIn(el, { my: [], shared: [{ id: "bravo", address: "bravo.truetick.gg:25565", state: "hibernated", role: "member" }] },
      { tab: "shared", onTab: () => {}, onCreate: () => {}, onManage: () => {}, onSignOut: () => {} });
    expect(el.querySelector(".tt-row-account")).toBeNull();
    expect(el.textContent).toContain("bravo.truetick.gg:25565");
  });
  it("never invents a player count", () => {
    const el = document.createElement("div");
    renderSignedIn(el, { my: [], shared: [{ id: "b", address: "b.truetick.gg:25565", state: "hibernated", role: "limited" }] },
      { tab: "shared", onTab: () => {}, onCreate: () => {}, onManage: () => {}, onSignOut: () => {} });
    expect(el.textContent).toContain("—");
    expect(el.textContent).not.toMatch(/\d+ online/);
  });
});
