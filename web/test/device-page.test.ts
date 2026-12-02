import { describe, it, expect, vi } from "vitest";

vi.mock("next/navigation", () => ({
  redirect: vi.fn((to: string) => {
    throw new Error(`redirect:${to}`);
  }),
}));

import Device from "@/app/device/page";

function sp(code?: string) {
  return Promise.resolve(code === undefined ? {} : { code });
}

describe("/device (RFC 8628 verification_uri, ADR-0084)", () => {
  it("redirects to /dashboard/cli-auth carrying the normalized code", async () => {
    await expect(Device({ searchParams: sp("abcd 1234") })).rejects.toThrow(
      "redirect:/dashboard/cli-auth?code=ABCD-1234",
    );
  });

  it("passes an already-canonical code through unchanged", async () => {
    await expect(Device({ searchParams: sp("ABCD-1234") })).rejects.toThrow(
      "redirect:/dashboard/cli-auth?code=ABCD-1234",
    );
  });

  it("drops a malformed code instead of forwarding it", async () => {
    await expect(Device({ searchParams: sp("!!!!") })).rejects.toThrow(
      "redirect:/dashboard/cli-auth",
    );
    // Must not carry a `?code=` for a value that failed normalization.
    await expect(Device({ searchParams: sp("!!!!") })).rejects.toThrow(/^redirect:\/dashboard\/cli-auth$/);
  });

  it("handles a missing code param", async () => {
    await expect(Device({ searchParams: sp() })).rejects.toThrow(/^redirect:\/dashboard\/cli-auth$/);
  });
});
