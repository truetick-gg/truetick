import { describe, it, expect } from "vitest";
import { SHOWCASE_SLUG } from "@/lib/links";

describe("showcase slug", () => {
  it("is the public slug, pinned — not the server's hostname", () => {
    // Pinned deliberately. The showcase server's hostname is "demo", but the
    // control plane publishes it at a suffixed slug. Verified live 2026-08-29:
    //   /s/demo-k0man9 -> 200 (TPS 20.0)
    //   /s/demo        -> 404
    // A wrong slug here is a 404 in the hero's only outbound link, and nothing
    // else in the test suite can reach the control plane to notice.
    expect(SHOWCASE_SLUG).toBe("demo-k0man9");
  });

  it("is not the bare hostname — that form 404s", () => {
    // The rule, independent of today's value: whatever the slug is, it must
    // carry the control plane's suffix rather than being the bare hostname.
    expect(SHOWCASE_SLUG).toMatch(/^[a-z0-9]+(-[a-z0-9]+)+$/);
    expect(SHOWCASE_SLUG).not.toBe("demo");
  });
});
