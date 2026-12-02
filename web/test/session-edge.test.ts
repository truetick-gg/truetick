import { describe, it, expect } from "vitest";
import { looksFresh, decodeSessionPayload, SESSION_TTL_MS } from "../lib/session-edge";
import { createSession } from "../lib/session";

function tokenWithT(t: unknown): string {
  const payload = Buffer.from(JSON.stringify({ a: "acc", e: "e@x", r: "user", v: false, s: 0, u: "uid1", m: "owner", t })).toString("base64url");
  return `${payload}.deadbeef`;
}

describe("looksFresh (edge-safe staleness probe)", () => {
  it("accepts a token issued now", () => {
    expect(looksFresh(tokenWithT(Date.now()))).toBe(true);
  });

  it("accepts a real createSession token (format compatibility)", () => {
    expect(looksFresh(createSession("acc", "e@x", undefined, undefined, undefined, "uid1"))).toBe(true);
  });

  it("rejects a token older than the TTL", () => {
    expect(looksFresh(tokenWithT(Date.now() - SESSION_TTL_MS - 1000))).toBe(false);
  });

  it("rejects an implausibly future token", () => {
    expect(looksFresh(tokenWithT(Date.now() + 120_000))).toBe(false);
  });

  it("rejects garbage, missing and malformed tokens", () => {
    expect(looksFresh(undefined)).toBe(false);
    expect(looksFresh("present")).toBe(false);
    expect(looksFresh("not-base64!!.sig")).toBe(false);
    expect(looksFresh(tokenWithT("not-a-number"))).toBe(false);
  });

  it("rejects tokens whose payload shape the server gate would reject (pre-role {a,e,t})", () => {
    // the go-live panel minted sessions without r — readSession rejects them by
    // shape, so the edge probe must too, or the bounce loop comes back
    const preRole = Buffer.from(JSON.stringify({ a: "acc", e: "e@x", t: Date.now() })).toString("base64url");
    expect(looksFresh(`${preRole}.sig`)).toBe(false);
    const noEmail = Buffer.from(JSON.stringify({ a: "acc", r: "user", t: Date.now() })).toString("base64url");
    expect(looksFresh(`${noEmail}.sig`)).toBe(false);
  });

  it("rejects pre-verify tokens missing v (emailVerified)", () => {
    // abuse-hardening added v to the payload shape; readSession requires it, so
    // the edge probe must reject pre-verify {a,e,r,t} tokens too
    const preVerify = Buffer.from(JSON.stringify({ a: "acc", e: "e@x", r: "user", t: Date.now() })).toString("base64url");
    expect(looksFresh(`${preVerify}.sig`)).toBe(false);
  });

  it("rejects pre-epoch tokens missing s (sessionEpoch)", () => {
    // the session-binding fix added s (password epoch) to the payload shape;
    // readSession requires it, so the edge probe must reject pre-epoch
    // {a,e,r,v,t} tokens too, or the bounce loop returns
    const preEpoch = Buffer.from(JSON.stringify({ a: "acc", e: "e@x", r: "user", v: false, t: Date.now() })).toString("base64url");
    expect(looksFresh(`${preEpoch}.sig`)).toBe(false);
  });

  it("rejects pre-subuser tokens missing u (userId) — F7 safeguard", () => {
    // ADR-0025: u is required; tokens minted before subuser phase must force re-login
    const preSubuser = Buffer.from(JSON.stringify({ a: "acc", e: "e@x", r: "user", v: false, s: 0, m: "owner", t: Date.now() })).toString("base64url");
    expect(looksFresh(`${preSubuser}.sig`)).toBe(false);
  });

  it("decodeSessionPayload exposes u and m from a real createSession token", () => {
    const token = createSession("acc", "e@x", "user", false, 0, "uid-abc", "owner");
    const o = decodeSessionPayload(token);
    expect(o).not.toBeNull();
    expect(o!.u).toBe("uid-abc");
    expect(o!.m).toBe("owner");
  });

  it("decodeSessionPayload returns null for a token missing u", () => {
    const payload = Buffer.from(JSON.stringify({ a: "acc", e: "e@x", r: "user", v: false, s: 0, m: "owner", t: Date.now() })).toString("base64url");
    expect(decodeSessionPayload(`${payload}.sig`)).toBeNull();
  });
});
