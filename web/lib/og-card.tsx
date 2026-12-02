// Shared render pieces for the per-document Open Graph cards under
// compare/guides/blog/modpacks. Extracted so the four routes cannot drift apart
// (same reason lib/embed.ts is shared by the badge snippets).
//
// Satori gotchas carried over from app/(marketing)/s/[slug]/opengraph-image.tsx,
// all of them learned the hard way:
//   - a node with more than one child throws unless it sets display:flex, so
//     every text line below is a single interpolated string;
//   - the brand font is read from cwd (module-relative fetch fails in Next 15
//     prerender) and is vendored into the standalone image by the Dockerfile;
//   - the ImageResponse body renders lazily, so a render fault escapes try/catch
//     and reaches Caddy as a 502 — buffered() forces the render in scope.
import { ImageResponse } from "next/og";
import { readFile } from "node:fs/promises";
import { join } from "node:path";

export const OG_SIZE = { width: 1200, height: 630 };
export const OG_CONTENT_TYPE = "image/png";

const BG = "#0b110d";
const TEXT = "#eaf3ec";
const DIM = "#9fb2a6";
const MUTE = "#7e948a";
const GRASS = "#6cc24a";

/** Brand TPS-pulse glyph (ported from app/opengraph-image.tsx). */
export function Glyph({ size = 84 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 12 12">
      <rect width="12" height="12" fill={BG} />
      <rect x="0" y="0" width="12" height="1" fill="#25382c" />
      <rect x="0" y="11" width="12" height="1" fill="#25382c" />
      <rect x="0" y="0" width="1" height="12" fill="#25382c" />
      <rect x="11" y="0" width="1" height="12" fill="#25382c" />
      <rect x="1" y="7" width="2" height="1" fill={GRASS} />
      <rect x="3" y="6" width="1" height="1" fill={GRASS} />
      <rect x="4" y="4" width="1" height="2" fill="#8fe35c" />
      <rect x="5" y="2" width="1" height="2" fill="#8fe35c" />
      <rect x="6" y="4" width="1" height="3" fill="#8fe35c" />
      <rect x="7" y="7" width="1" height="2" fill={GRASS} />
      <rect x="8" y="6" width="1" height="1" fill={GRASS} />
      <rect x="9" y="7" width="2" height="1" fill={GRASS} />
    </svg>
  );
}

export async function loadBrandFont(): Promise<{ name: string; data: Buffer; weight: 400; style: "normal" }[]> {
  // try/catch: a missing font must never 500 an unfurl — Satori falls back.
  try {
    const data = await readFile(join(process.cwd(), "app/_fonts/VT323-Regular.ttf"));
    return [{ name: "VT323", data, weight: 400, style: "normal" }];
  } catch {
    return [];
  }
}

/** Titles vary from ~15 to ~70 chars across collections; step the size so long
 *  ones stay on the card instead of overflowing it. */
function titleSize(title: string): number {
  if (title.length <= 28) return 82;
  if (title.length <= 46) return 68;
  if (title.length <= 64) return 56;
  return 46;
}

export function DocCard({
  eyebrow,
  title,
  footer,
  fonts,
}: {
  eyebrow: string;
  title: string;
  footer: string;
  fonts: { name: string; data: Buffer; weight: 400; style: "normal" }[];
}) {
  return new ImageResponse(
    (
      <div
        style={{
          width: "100%",
          height: "100%",
          display: "flex",
          flexDirection: "column",
          justifyContent: "space-between",
          padding: "72px",
          background: BG,
          color: TEXT,
          fontFamily: "VT323",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", gap: 20 }}>
          <Glyph />
          <div style={{ fontSize: 64 }}>TrueTick</div>
          <div style={{ marginLeft: "auto", fontSize: 28, color: GRASS, fontFamily: "monospace" }}>{eyebrow}</div>
        </div>
        <div style={{ display: "flex", flexDirection: "column" }}>
          <div style={{ fontSize: titleSize(title), lineHeight: 1.1 }}>{title}</div>
        </div>
        <div style={{ fontSize: 26, color: MUTE, fontFamily: "monospace" }}>{footer}</div>
      </div>
    ),
    { ...OG_SIZE, fonts },
  );
}

/** Neutral brand card — used when a slug is unknown or a doc card fails to render. */
export function FallbackCard({ fonts }: { fonts: { name: string; data: Buffer; weight: 400; style: "normal" }[] }) {
  return new ImageResponse(
    (
      <div
        style={{
          width: "100%",
          height: "100%",
          display: "flex",
          flexDirection: "column",
          justifyContent: "center",
          padding: "80px",
          background: BG,
          color: TEXT,
          fontFamily: "VT323",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", gap: 24 }}>
          <Glyph size={96} />
          <div style={{ fontSize: 96 }}>TrueTick</div>
        </div>
        <div style={{ fontSize: 32, marginTop: 24, color: DIM, fontFamily: "monospace", display: "flex" }}>
          Live TPS, never oversold — truetick.gg
        </div>
      </div>
    ),
    { ...OG_SIZE, fonts },
  );
}

/** Forces the lazy ImageResponse render in scope so a fault degrades to the
 *  fallback card instead of tearing the connection (Caddy 502). */
export async function buffered(resp: ImageResponse): Promise<Response> {
  const buf = await resp.arrayBuffer();
  return new Response(buf, {
    headers: { "Content-Type": OG_CONTENT_TYPE, "Cache-Control": "public, max-age=3600" },
  });
}

/** Shared entry point for the four collection OG routes: render the doc card,
 *  degrade to the brand card, and never 5xx. */
export async function renderDocCard(card: { eyebrow: string; title: string; footer: string }): Promise<Response> {
  const fonts = await loadBrandFont();
  try {
    return await buffered(DocCard({ ...card, fonts }));
  } catch {
    try {
      return await buffered(FallbackCard({ fonts }));
    } catch {
      return new Response(null, { status: 204 });
    }
  }
}
