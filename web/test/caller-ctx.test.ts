import { describe, it, expect } from "vitest";
import { callerOf } from "@/lib/caller";

describe("callerOf", () => {
  it("carries both the account and the acting user", () => {
    expect(callerOf({ accountId: "acc-1", userId: "user-1" })).toEqual({
      account: "acc-1",
      userId: "user-1",
    });
  });
});
