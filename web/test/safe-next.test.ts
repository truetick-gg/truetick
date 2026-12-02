import { describe, it, expect } from "vitest";
import { safeNext } from "@/lib/safe-next";

describe("safeNext", () => {
  it("keeps dashboard paths with query", () => {
    expect(safeNext("/dashboard/cli-auth?code=ABCD-1234")).toBe("/dashboard/cli-auth?code=ABCD-1234");
    expect(safeNext("/dashboard")).toBe("/dashboard");
  });
  it.each([
    null, undefined, "", "https://evil.com", "//evil.com", "/\\evil.com", "/dashboard/../login",
    "/dashboardx", "/login", "/dashboard\n", "javascript:alert(1)", "/dashboard//evil.com",
  ])("rejects %s", (v) => {
    expect(safeNext(v as string | null | undefined)).toBeNull();
  });

  // Fix round 1: percent-encoded dot-segments survived the old substring
  // check on "/.." (which only matched a literal, undecoded "..") and
  // resolved OUTSIDE /dashboard once actually decoded and normalized.
  it.each([
    "/dashboard/%2e%2e/login",
    "/dashboard/%2E%2E/%2e%2e/api/logout",
    "/dashboard/.%2e/x",
    "/dashboard/%2E%2e/mixed", // mixed-case percent-encoding of ".."
  ])("rejects the encoded dot-segment escape %s", (v) => {
    expect(safeNext(v)).toBeNull();
  });
});

// UI/UX wave 1 (D): a logged-out invitee used to lose the invite token — the
// log-in/sign-up links carried no next and safeNext allowed only /dashboard.
// /invite is the one other page a visitor must come back to after auth.
describe("safeNext — invite links", () => {
  it("allows the invite page with its token", () => {
    expect(safeNext("/invite?token=abc123")).toBe("/invite?token=abc123");
  });

  it.each(["/invite/../login", "/invitex?token=a", "/invite/extra?token=a", "//evil/invite?token=a"])(
    "rejects %s",
    (v) => {
      expect(safeNext(v)).toBeNull();
    },
  );
});
