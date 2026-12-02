import { describe, it, expect } from "vitest";
import { normalizeUserCode } from "@/lib/user-code";

describe("normalizeUserCode", () => {
  it("passes through an already-canonical code", () => {
    expect(normalizeUserCode("ABCD-1234")).toBe("ABCD-1234");
  });
  it("uppercases", () => {
    expect(normalizeUserCode("abcd-1234")).toBe("ABCD-1234");
  });
  it("trims surrounding whitespace", () => {
    expect(normalizeUserCode("  ABCD-1234  ")).toBe("ABCD-1234");
  });
  it("strips a space in place of the hyphen and re-inserts the canonical one", () => {
    expect(normalizeUserCode("ABCD 1234")).toBe("ABCD-1234");
  });
  it("strips a doubled hyphen and re-derives the canonical one", () => {
    expect(normalizeUserCode("ABCD--1234")).toBe("ABCD-1234");
  });
  it("accepts 8 characters with no separator at all", () => {
    expect(normalizeUserCode("abcd1234")).toBe("ABCD-1234");
  });
  it("accepts a misplaced hyphen as long as 8 alnum chars remain", () => {
    expect(normalizeUserCode("AB-CD1234")).toBe("ABCD-1234");
  });
  it.each([
    null, undefined, "", "ABCD-123", "ABCD-12345", "ABCD1234EXTRA", "ABCD_1234", "!!!!-!!!!",
  ])("rejects %s", (v) => {
    expect(normalizeUserCode(v as string | null | undefined)).toBeNull();
  });
});
