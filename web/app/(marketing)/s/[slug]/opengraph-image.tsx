import { ImageResponse } from "next/og";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { getPublicServerStatus } from "@/lib/api";
import { ogStatusModel, type OgStatusModel } from "@/lib/og-status";

export const alt = "Live Minecraft server status — TPS by TrueTick";
export const size = { width: 1200, height: 630 };
export const contentType = "image/png";
export const revalidate = 15;

// Brand TPS-pulse glyph (ported from app/opengraph-image.tsx).
function Glyph() {
  return (
    <svg width="84" height="84" viewBox="0 0 12 12">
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
  );
}

async function loadFont(): Promise<{ name: string; data: Buffer; weight: 400; style: "normal" }[]> {
  // VT323 is read at RUNTIME for this dynamic route (the static OG route bakes it
  // at build). Vendored into the standalone image via Dockerfile COPY. try/catch:
  // a missing font must NOT 500 the unfurl — Satori falls back to a default font.
  try {
    const data = await readFile(join(process.cwd(), "app/_fonts/VT323-Regular.ttf"));
    return [{ name: "VT323", data, weight: 400, style: "normal" }];
  } catch {
    return [];
  }
}

function Stat({ k, v, color }: { k: string; v: string; color?: string }) {
  return (
    <div style={{ display: "flex", flexDirection: "column" }}>
      <div style={{ fontSize: 96, color: color ?? "#eaf3ec", fontFamily: "VT323", lineHeight: 1 }}>{v}</div>
      <div style={{ fontSize: 28, color: "#7e948a", fontFamily: "monospace", marginTop: 6 }}>{k}</div>
    </div>
  );
}

function Card({ slug, m, fonts }: { slug: string; m: OgStatusModel; fonts: any[] }) {
  return new ImageResponse(
    (
      <div style={{ width: "100%", height: "100%", display: "flex", flexDirection: "column", justifyContent: "space-between", padding: "72px", background: "#0b110d", color: "#eaf3ec", fontFamily: "VT323" }}>
        <div style={{ display: "flex", alignItems: "center", gap: 20 }}>
          <Glyph />
          <div style={{ fontSize: 72 }}>TrueTick</div>
          <div style={{ marginLeft: "auto", fontSize: 30, color: m.live ? "#54e088" : "#7e948a", fontFamily: "monospace" }}>{m.stateText}</div>
        </div>
        <div style={{ display: "flex", flexDirection: "column" }}>
          <div style={{ fontSize: 56, marginBottom: 4 }}>{m.label}</div>
          <div style={{ fontSize: 28, color: "#7e948a", fontFamily: "monospace" }}>{m.sub}</div>
          <div style={{ display: "flex", gap: 80, marginTop: 32 }}>
            <Stat k="TPS" v={m.tpsText} color={m.tpsColor} />
            <Stat k="MSPT" v={m.msptText} />
            <Stat k="PLAYERS" v={m.playersText} />
            <Stat k="UPTIME" v={m.uptimeText} />
          </div>
        </div>
        {/* One text node: JSX `…/{slug}` would compile to TWO children, and Satori
            throws on a multi-child node without display:flex (this 502'd the route). */}
        <div style={{ fontSize: 26, color: "#6cc24a", fontFamily: "monospace" }}>{`live TPS · no overselling · truetick.gg/s/${slug}`}</div>
      </div>
    ),
    { ...size, fonts },
  );
}

function Fallback({ fonts }: { fonts: any[] }) {
  return new ImageResponse(
    (
      <div style={{ width: "100%", height: "100%", display: "flex", flexDirection: "column", justifyContent: "center", padding: "80px", background: "#0b110d", color: "#eaf3ec", fontFamily: "VT323" }}>
        <div style={{ display: "flex", alignItems: "center", gap: 24 }}>
          <Glyph />
          <div style={{ fontSize: 96 }}>TrueTick</div>
        </div>
        <div style={{ fontSize: 32, marginTop: 24, color: "#9fb2a6", fontFamily: "monospace", display: "flex" }}>Live TPS, never oversold — truetick.gg</div>
      </div>
    ),
    { ...size, fonts },
  );
}

// Buffer the ImageResponse body so Satori/resvg render errors are catchable HERE.
// An ImageResponse renders lazily as its body stream is consumed — if we returned
// it directly, a render-time throw would escape every try/catch below and surface
// as a torn upstream connection (Caddy 502). Awaiting arrayBuffer() forces the
// render in-scope so a failing card degrades to the brand fallback, never a 502.
async function buffered(resp: ImageResponse): Promise<Response> {
  const buf = await resp.arrayBuffer();
  return new Response(buf, {
    headers: { "Content-Type": "image/png", "Cache-Control": "public, max-age=15" },
  });
}

export default async function Image({ params }: { params: Promise<{ slug: string }> }) {
  const { slug } = await params;
  const fonts = await loadFont();
  try {
    const s = await getPublicServerStatus(slug);
    return await buffered(Card({ slug, m: ogStatusModel(slug, s), fonts }));
  } catch {
    // 404 (disabled/unknown), control-plane down, or a card render fault → neutral
    // brand card. If even that fails to render, return 204 (no image) rather than
    // 502 — the unfurl keeps its title/description; an OG route must never 5xx.
    try {
      return await buffered(Fallback({ fonts }));
    } catch {
      return new Response(null, { status: 204 });
    }
  }
}
