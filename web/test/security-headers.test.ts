import { describe, it, expect } from "vitest";
// @ts-expect-error next.config.mjs has no type declaration
import rawConfig from "../next.config.mjs";

// L-6: the app shipped no security headers at all — every page (incl. /dashboard)
// was framable (clickjacking) and MIME-sniffable, with no HSTS. These headers are
// safe (they restrict framing/sniffing, not resource loading), so they enforce.

type HeaderRule = { source: string; headers: { key: string; value: string }[] };
const config = rawConfig as { headers: () => Promise<HeaderRule[]> };

describe("security headers (L-6)", () => {
  it("applies clickjacking + sniffing + referrer + HSTS headers to every route", async () => {
    const rules = await config.headers();
    expect(rules.some((r) => r.source === "/:path*")).toBe(true);

    const flat: Record<string, string> = Object.fromEntries(
      rules.flatMap((r) => r.headers).map((h) => [h.key, h.value]),
    );
    expect(flat["X-Frame-Options"]).toBe("DENY");
    expect(flat["X-Content-Type-Options"]).toBe("nosniff");
    expect(flat["Referrer-Policy"]).toBe("strict-origin-when-cross-origin");
    expect(flat["Strict-Transport-Security"]).toContain("max-age=");
    expect(flat["Content-Security-Policy"]).toContain("frame-ancestors 'none'");
  });
});
