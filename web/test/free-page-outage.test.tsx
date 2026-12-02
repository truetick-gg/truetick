import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";

// UI/UX audit 2026-09-23 (wave 3): /free awaited getFreeAvailability() with the
// default 20 s timeout and no catch — a slow control plane held the free-tier
// acquisition page for 20 s, a failing one replaced it with the error page. It
// now waits briefly and, on failure, says the live numbers are unavailable —
// never "Free is not available yet", which would be a claim about the pool.
const getFreeAvailability = vi.hoisted(() => vi.fn(async (_timeoutMs?: number) => { throw new Error("control plane down"); }));
vi.mock("@/lib/api", () => ({ getFreeAvailability }));

import FreePage from "@/app/(marketing)/free/page";

// The free plan ended on 2026-11-05 (lib/pricing FREE_PLAN_ENDED). These tests
// cover the free plan's code path, which stays in place: run it with the
// switch off. The ended state is test/free-plan-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), FREE_PLAN_ENDED: false }));

describe("/free when the free pool can't be read", () => {
  it("renders, says the live numbers are unavailable, and makes no claim about the pool", async () => {
    render(await FreePage());
    expect(screen.getAllByText(/live free-pool numbers aren't available right now/i).length).toBeGreaterThan(0);
    expect(screen.queryByText(/free is not available yet/i)).toBeNull();
    for (const a of screen.getAllByRole("link", { name: /sign up to check/i })) {
      expect(a).toHaveAttribute("href", "/signup?intent=free");
    }
  });

  it("asks with a short timeout instead of the 20 s default", async () => {
    getFreeAvailability.mockClear();
    render(await FreePage());
    const t = getFreeAvailability.mock.calls[0]?.[0];
    expect(typeof t).toBe("number");
    expect(t).toBeLessThanOrEqual(3000);
  });
});

describe("/free hero during an outage", () => {
  it("drops the regions chip instead of showing a dash that reads as 'no regions'", async () => {
    const { container } = render(await FreePage());
    expect(container.querySelector(".hero-trust")?.textContent ?? "").not.toMatch(/regions/);
  });
});
