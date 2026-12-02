import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";

// `lib/api` starts with `import "server-only"`, which throws outside a server
// context. Stub it so the module can be imported under vitest, same as every
// other test that touches @/lib/api (see test/api.test.ts).
vi.mock("server-only", () => ({}));

const getPublicServerStatus = vi.fn();
vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  getPublicServerStatus: (slug: string, timeoutMs?: number) => getPublicServerStatus(slug, timeoutMs),
}));

import { HeroLive } from "@/components/landing/HeroLive";
import { SHOWCASE_SLUG } from "@/lib/links";

describe("HeroLive", () => {
  beforeEach(() => {
    // Do NOT write `beforeEach(() => getPublicServerStatus.mockReset())`:
    // mockReset() returns the mock itself (chainable), and vitest treats any
    // function returned from beforeEach as a post-test cleanup hook — it
    // re-invokes getPublicServerStatus() after the test body finishes, using
    // whatever implementation was active during the test. For the rejecting
    // test that produces a second, unawaited rejected promise attributed to
    // the test, reported as an unrelated-looking failure (see
    // test/status-page.test.tsx for the same gotcha). Block body -> no
    // return value.
    getPublicServerStatus.mockReset();
  });

  it("renders the card with the fetched status", async () => {
    getPublicServerStatus.mockResolvedValue({
      displayLabel: "demo", state: "running", live: true,
      tps: 20, mspt: 3.1, players: 6, tpsSource: "TPS_SOURCE_MEASURED",
      targetTps: 20, msptP95: 4, tickStatus: "", series: [],
      version: "1.21.4", flavor: "PAPER", uptimeSeconds: 1,
      region: "na", nodeLabel: "na-3", addr: "",
      uptimePct24h: 0, uptimePct7d: 0, peakPlayers24h: 0, peakPlayers7d: 0,
    });
    render(await HeroLive());
    expect(screen.getByText("20.0")).toBeInTheDocument();
  });

  it("fails soft to the null card when the control plane throws", async () => {
    getPublicServerStatus.mockRejectedValue(new Error("ECONNREFUSED"));
    render(await HeroLive());
    expect(screen.getByText(/temporarily unavailable/i)).toBeInTheDocument();
  });

  // I1 (final whole-branch review): this call carries no cache (cp() hardcodes
  // `cache: "no-store"`), so a hung control plane blocks every request's TTFB
  // for as long as the timeout allows. The default (20s) is far too long for
  // an uncached call on the marketing front door — this pins the short one.
  it("passes a short timeout, not cp()'s 20s default", async () => {
    getPublicServerStatus.mockResolvedValue({
      displayLabel: "demo", state: "hibernated", live: false,
      tps: 0, mspt: 0, players: 0, tpsSource: "TPS_SOURCE_UNSPECIFIED",
      targetTps: 0, msptP95: 0, tickStatus: "", series: [],
      version: "1.21.4", flavor: "PAPER", uptimeSeconds: 1,
      region: "na", nodeLabel: "na-3", addr: "",
      uptimePct24h: 0, uptimePct7d: 0, peakPlayers24h: 0, peakPlayers7d: 0,
    });
    render(await HeroLive());
    expect(getPublicServerStatus).toHaveBeenCalledWith(SHOWCASE_SLUG, 2_000);
  });
});
