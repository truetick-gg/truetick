import { describe, it, expect, vi } from "vitest";

vi.mock("@/lib/api", () => ({
  getPublicServerStatus: vi.fn(),
  ApiError: class extends Error {
    status = 404;
  },
}));

import { GET } from "@/app/(marketing)/s/[slug]/badge.svg/route";
import { getPublicServerStatus } from "@/lib/api";

const params = (slug: string) => ({ params: Promise.resolve({ slug }) });
const req = (url = "https://truetick.gg/s/x/badge.svg") => new Request(url);

describe("badge.svg route", () => {
  it("live server → svg with TPS, 200, cache 15s, never 5xx", async () => {
    (getPublicServerStatus as any).mockResolvedValue({
      displayLabel: "survival", live: true, tps: 20, mspt: 8, players: 4,
      tpsSource: "TPS_SOURCE_CORE",
      series: [], uptimePct24h: 99, peakPlayers24h: 9,
    });
    const res = await GET(req(), params("survival"));
    expect(res.status).toBe(200);
    expect(res.headers.get("Content-Type")).toContain("image/svg+xml");
    expect(res.headers.get("Cache-Control")).toContain("max-age=15");
    const svg = await res.text();
    expect(svg).toContain("<svg");
    expect(svg).toContain("20.0");
  });

  it("api throws → neutral badge, still 200 (never 5xx)", async () => {
    (getPublicServerStatus as any).mockRejectedValue(new Error("control-plane down"));
    const res = await GET(req(), params("survival"));
    expect(res.status).toBe(200);
    const svg = await res.text();
    expect(svg).toContain("<svg");
    expect(svg).toContain("truetick.gg");
    // Honest empty-state: never fabricate a TPS number for the fallback badge.
    expect(svg).not.toMatch(/\d+\.\d\s*TPS/);
  });

  it("card style renders a sparkline polyline", async () => {
    (getPublicServerStatus as any).mockResolvedValue({
      displayLabel: "s", live: true, tps: 20, mspt: 8, players: 4, tpsSource: "TPS_SOURCE_CORE",
      // These points predate per-point tpsSource and always meant real
      // readings — they must say so now that an unsourced point is dropped
      // from the plot rather than charted as a zero.
      series: [{ tps: 19.9, tpsSource: "TPS_SOURCE_CORE" }, { tps: 20, tpsSource: "TPS_SOURCE_CORE" }],
      uptimePct24h: 99, peakPlayers24h: 9,
    });
    const res = await GET(req("https://truetick.gg/s/s/badge.svg?style=card"), params("s"));
    expect(await res.text()).toContain("<polyline");
  });

  // End-to-end proof at the ROUTE, not just badgeModel: unmeasured points must
  // not reach the polyline of the SVG customers embed in their READMEs. The
  // card degrades to no sparkline rather than drawing a plunge to zero.
  it("card style omits the polyline when no point in the window was measured", async () => {
    (getPublicServerStatus as any).mockResolvedValue({
      displayLabel: "s", live: true, tps: 0, mspt: 3, players: 0, tpsSource: "TPS_SOURCE_UNSPECIFIED",
      series: [
        { tps: 0, tpsSource: "TPS_SOURCE_UNSPECIFIED" },
        { tps: 0, tpsSource: "TPS_SOURCE_UNSPECIFIED" },
      ],
      uptimePct24h: 99, peakPlayers24h: 9,
    });
    const res = await GET(req("https://truetick.gg/s/s/badge.svg?style=card"), params("s"));
    const svg = await res.text();
    expect(svg).not.toContain("<polyline");
    // The rest of the card is still real and still drawn.
    expect(svg).toContain("online");
  });
});
