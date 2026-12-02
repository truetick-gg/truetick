// web/app/opengraph-image.tsx
import { ImageResponse } from "next/og";
import { readFile } from "node:fs/promises";
import { join } from "node:path";

export const alt = "TrueTick — Minecraft hosting that shows the TPS";
export const size = { width: 1200, height: 630 };
export const contentType = "image/png";

export default async function OgImage() {
  // VT323 (brand display font) loaded explicitly — Satori/next-og can't read CSS
  // vars or auto-load Google Fonts. Read from cwd because the module-relative
  // `fetch(new URL(..., import.meta.url))` idiom fails in Next 15 static prerender.
  // Safe: this route is statically prerendered, so the font is read once at build
  // and the PNG is baked in — never read at runtime. If this route is ever made
  // dynamic, vendor the TTF into the standalone build (Dockerfile COPY) first.
  const data = await readFile(
    join(process.cwd(), "app/_fonts/VT323-Regular.ttf"),
  );
  return new ImageResponse(
    (
      <div style={{
        width: "100%", height: "100%", display: "flex", flexDirection: "column",
        justifyContent: "center", padding: "80px", background: "#0b110d", color: "#eaf3ec",
        fontFamily: "VT323",
      }}>
        <div style={{ display: "flex", alignItems: "center", gap: 24 }}>
          <svg width="96" height="96" viewBox="0 0 12 12">
            <rect width="12" height="12" fill="#0b110d" />
            <rect x="0" y="0" width="12" height="1" fill="#25382c" />
            <rect x="0" y="11" width="12" height="1" fill="#25382c" />
            <rect x="0" y="0" width="1" height="12" fill="#25382c" />
            <rect x="11" y="0" width="1" height="12" fill="#25382c" />
            <rect x="1" y="7" width="2" height="1" fill="#6cc24a" />
            <rect x="3" y="6" width="1" height="1" fill="#6cc24a" />
            <rect x="4" y="4" width="1" height="2" fill="#8fe35c" />
            <rect x="5" y="2" width="1" height="2" fill="#8fe35c" />
            <rect x="6" y="4" width="1" height="3" fill="#8fe35c" />
            <rect x="7" y="7" width="1" height="2" fill="#6cc24a" />
            <rect x="8" y="6" width="1" height="1" fill="#6cc24a" />
            <rect x="9" y="7" width="2" height="1" fill="#6cc24a" />
          </svg>
          <div style={{ fontSize: 110 }}>TrueTick</div>
        </div>
        <div style={{ fontSize: 36, marginTop: 28, color: "#9fb2a6", display: "flex", fontFamily: "monospace" }}>
          Live TPS, never oversold, $0 while asleep
        </div>
        <div style={{ fontSize: 28, marginTop: 16, color: "#6cc24a", display: "flex", fontFamily: "monospace" }}>
          pay while it&apos;s awake · truetick.gg
        </div>
      </div>
    ),
    { ...size, fonts: [{ name: "VT323", data, weight: 400, style: "normal" }] },
  );
}
