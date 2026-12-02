import { describe, it, expect } from "vitest";
import { truncateAccountId } from "@/lib/accountId";

describe("truncateAccountId", () => {
  it("leaves short ids untouched", () => {
    expect(truncateAccountId("abc123")).toBe("abc123");
  });

  it("leaves an id of exactly 14 chars untouched", () => {
    expect(truncateAccountId("12345678901234")).toBe("12345678901234");
  });

  it("truncates a UUID keeping first 8 + ellipsis + last 4", () => {
    const id = "8f3c2a91-77de-4b0a-9e21-1c5b6f0d4477";
    expect(truncateAccountId(id)).toBe("8f3c2a91…4477");
  });

  it("truncates a 16-char id correctly", () => {
    const id = "abcdefgh12345678";
    expect(truncateAccountId(id)).toBe("abcdefgh…5678");
  });
});
