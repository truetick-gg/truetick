import { describe, it, expect } from "vitest";
import { accountFunded, isComp } from "@/lib/pricing";

describe("accountFunded (mirrors store.AccountFunded)", () => {
  it("positive wallet is funded", () => expect(accountFunded(1, 0)).toBe(true));
  it("empty or negative wallet without a comp is not", () => {
    expect(accountFunded(0, 0)).toBe(false);
    expect(accountFunded(-5, 5000)).toBe(false);
  });
  it("an active comp is funded at $0 and below", () => {
    expect(accountFunded(0, 10000)).toBe(true);
    expect(accountFunded(-1_000_000, 10000)).toBe(true);
  });
  it("unknown balance stays permissive", () => expect(accountFunded(null, 0)).toBe(true));
  it("isComp only at 100 %", () => {
    expect(isComp(10000)).toBe(true);
    expect(isComp(9999)).toBe(false);
    expect(isComp(undefined)).toBe(false);
  });
});
