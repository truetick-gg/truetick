import { describe, it, expect } from "vitest";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { checkIcon, iconDrawRect, isPixelArt, halvingChain, pngDataUrl } from "@/lib/server-icon";

// Same fixtures as internal/servericon's Go tests — the two validators must agree.
// Resolved from the vitest cwd (web/), not import.meta.url: vitest rewrites that to a
// vite /@fs/ URL on Windows and the path comes out doubled.
const fx = (name: string) =>
  new Uint8Array(readFileSync(join(process.cwd(), "..", "internal", "servericon", "testdata", name)));

describe("checkIcon (mirrors servericon.Validate)", () => {
  it("accepts a 64×64 PNG", () => expect(checkIcon(fx("ok-64.png"))).toEqual({ kind: "ok" }));
  it("names a WebP renamed to .png", () => expect(checkIcon(fx("webp-as-png.png"))).toEqual({ kind: "not-png", format: "WebP" }));
  it("names a JPEG renamed to .png", () => expect(checkIcon(fx("jpeg-as-png.png"))).toEqual({ kind: "not-png", format: "JPEG" }));
  it("reports the size of a non-64 PNG", () =>
    expect(checkIcon(fx("png-128.png"))).toEqual({ kind: "wrong-size", width: 128, height: 128 }));
  it("flags a PNG signature without an IHDR", () =>
    expect(checkIcon(new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]))).toEqual({ kind: "bad-png" }));
  it("calls random bytes unknown", () => expect(checkIcon(new Uint8Array([1, 2, 3]))).toEqual({ kind: "not-png", format: "unknown" }));
});

describe("iconDrawRect", () => {
  it("fit letterboxes a 16:9 banner", () =>
    expect(iconDrawRect(1920, 1080, "fit")).toEqual({ sx: 0, sy: 0, sw: 1920, sh: 1080, dx: 0, dy: 14, dw: 64, dh: 36 }));
  it("fill crops a 16:9 banner to its centre square", () =>
    expect(iconDrawRect(1920, 1080, "fill")).toEqual({ sx: 420, sy: 0, sw: 1080, sh: 1080, dx: 0, dy: 0, dw: 64, dh: 64 }));
  it("fit scales small pixel art up to the full icon", () =>
    expect(iconDrawRect(16, 16, "fit")).toEqual({ sx: 0, sy: 0, sw: 16, sh: 16, dx: 0, dy: 0, dw: 64, dh: 64 }));
});

describe("scaling choice", () => {
  it("≤64 px on both sides is pixel art (no smoothing)", () => {
    expect(isPixelArt(16, 16)).toBe(true);
    expect(isPixelArt(64, 64)).toBe(true);
    expect(isPixelArt(65, 64)).toBe(false);
  });
  it("halves down from the largest power-of-two multiple that fits", () => {
    expect(halvingChain(1080, 1080, 64, 64).map((s) => s.w)).toEqual([1024, 512, 256, 128]);
    expect(halvingChain(1920, 1080, 64, 36)).toEqual([
      { w: 1024, h: 576 }, { w: 512, h: 288 }, { w: 256, h: 144 }, { w: 128, h: 72 },
    ]);
    expect(halvingChain(100, 100, 64, 64)).toEqual([]);
  });
});

describe("pngDataUrl", () => {
  it("base64-encodes bytes into a PNG data URL", () =>
    expect(pngDataUrl(new Uint8Array([0x89, 0x50]))).toBe("data:image/png;base64,iVA="));
});
