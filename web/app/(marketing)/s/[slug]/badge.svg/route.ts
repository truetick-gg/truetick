import { getPublicServerStatus } from "@/lib/api";
import { badgeModel, badgeAriaLabel, type BadgeModel } from "@/lib/badge";

export const dynamic = "force-dynamic";

const esc = (s: string) =>
  s.replace(/[<>&'"]/g, (c) => ({ "<": "&lt;", ">": "&gt;", "&": "&amp;", "'": "&apos;", '"': "&quot;" }[c] as string));

const svg = (body: string, w: number, h: number, label?: string) =>
  `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}" role="img"${
    label ? ` aria-label="${esc(label)}"` : ""
  }>${body}</svg>`;

// Brand TPS-pulse voxel glyph — ported verbatim from the Glyph() rects in
// app/(marketing)/s/[slug]/opengraph-image.tsx (12x12 grid), translated/scaled
// to sit inside the badge frame like the approved mockup ("B · Брендовый
// пиксель"). Static brand art, not data-driven — no badgeModel field maps here.
function glyph(x: number, y: number, scale: number): string {
  return `<g transform="translate(${x},${y}) scale(${scale})">` +
    `<rect width="12" height="12" fill="#0b110d"/>` +
    `<rect x="0" y="0" width="12" height="1" fill="#25382c"/>` +
    `<rect x="0" y="11" width="12" height="1" fill="#25382c"/>` +
    `<rect x="0" y="0" width="1" height="12" fill="#25382c"/>` +
    `<rect x="11" y="0" width="1" height="12" fill="#25382c"/>` +
    `<rect x="1" y="7" width="2" height="1" fill="#6cc24a"/>` +
    `<rect x="3" y="6" width="1" height="1" fill="#6cc24a"/>` +
    `<rect x="4" y="4" width="1" height="2" fill="#8fe35c"/>` +
    `<rect x="5" y="2" width="1" height="2" fill="#8fe35c"/>` +
    `<rect x="6" y="4" width="1" height="3" fill="#8fe35c"/>` +
    `<rect x="7" y="7" width="1" height="2" fill="#6cc24a"/>` +
    `<rect x="8" y="6" width="1" height="1" fill="#6cc24a"/>` +
    `<rect x="9" y="7" width="2" height="1" fill="#6cc24a"/>` +
    `</g>`;
}

// style B — 196x40 brand-pixel badge (default). Geometry ported verbatim from
// the approved mockup's "ground" (glyph-included) B variant: dark rounded
// frame, voxel glyph, TRUETICK eyebrow + label, big TPS number colored by
// band, unit label, state dot. Live/sleeping swap the right-hand block —
// same frame either way, matching the mockup's honest-empty-state intent
// (no invented TPS when the server is asleep).
function badgeB(m: BadgeModel): string {
  const labelFill = m.live ? "#eaf3ec" : "#9fb2a6";
  const brandFill = m.live ? "#9fb2a6" : "#6f857b";
  const right = m.live
    ? `<text x="118" y="27" fill="${m.tpsColor}" font-family="ui-monospace,monospace" font-size="20" font-weight="700">${esc(m.tpsText)}</text>` +
      `<text x="166" y="27" fill="#6f857b" font-family="ui-monospace,monospace" font-size="11">TPS</text>`
    : `<text x="118" y="26" fill="#7e948a" font-family="ui-monospace,monospace" font-size="14">${esc(m.stateText)}</text>`;
  const body =
    `<rect x="1" y="1" width="194" height="38" rx="6" fill="#0b110d" stroke="#25382c" stroke-width="2"/>` +
    glyph(14, 11, 1.5) +
    `<text x="42" y="17" fill="${brandFill}" font-family="ui-monospace,monospace" font-size="10" letter-spacing="1">TRUETICK</text>` +
    `<text x="42" y="32" fill="${labelFill}" font-family="ui-monospace,monospace" font-size="12">${esc(m.label)}</text>` +
    right +
    `<circle cx="186" cy="13" r="3.5" fill="${m.tpsColor}"/>`;
  return svg(body, 196, 40, badgeAriaLabel(m));
}

// Sparkline points for style C: last ~16 series values mapped across the
// mockup's plot box (x 160..248, y 36..48). Honest-empty-state: fewer than 2
// points draws nothing rather than a fabricated trend line.
function sparklinePoints(series: number[]): string {
  const pts = series.slice(-16);
  if (pts.length < 2) return "";
  const min = Math.min(...pts);
  const max = Math.max(...pts);
  const span = max - min || 1;
  const x0 = 160, x1 = 248, yBottom = 48, yTop = 36;
  const step = (x1 - x0) / (pts.length - 1);
  return pts
    .map((v, i) => {
      const x = x0 + i * step;
      const y = yBottom - ((v - min) / span) * (yBottom - yTop);
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(" ");
}

// style C — 256x60 mini-card with sparkline (?style=card). Geometry ported
// verbatim from the approved mockup's "C · Мини-карточка со спарклайном":
// state dot, address/label, big TPS, players + uptime%, live sparkline over
// the last samples. Sleeping swaps the whole lower block for the honest
// state line; "wakes on join" rides under it only when a join starts the
// server (badgeModel.wakeLine, from wakesOnJoin).
function badgeC(m: BadgeModel): string {
  const points = m.live ? sparklinePoints(m.series) : "";
  const right = m.live
    ? `<text x="14" y="46" fill="${m.tpsColor}" font-family="ui-monospace,monospace" font-size="24" font-weight="700">${esc(m.tpsText)}</text>` +
      `<text x="68" y="46" fill="#6f857b" font-family="ui-monospace,monospace" font-size="11">TPS</text>` +
      `<text x="98" y="42" fill="#9fb2a6" font-family="ui-monospace,monospace" font-size="10">${esc(m.playersText)} online</text>` +
      `<text x="98" y="53" fill="#6f857b" font-family="ui-monospace,monospace" font-size="9">${esc(m.uptimeText)} up · 24h</text>` +
      (points
        ? `<polyline points="${points}" fill="none" stroke="#6cc24a" stroke-width="1.6"/>` +
          `<line x1="160" y1="50" x2="248" y2="50" stroke="#1e2b24" stroke-width="1"/>`
        : "")
    : `<text x="14" y="45" fill="#7e948a" font-family="ui-monospace,monospace" font-size="16">${esc(m.stateText)}</text>` +
      (m.wakeLine ? `<text x="14" y="53" fill="#5b6b63" font-family="ui-monospace,monospace" font-size="9">${esc(m.wakeLine)}</text>` : "");
  const body =
    `<rect x="1" y="1" width="254" height="58" rx="7" fill="#0b110d" stroke="#25382c" stroke-width="2"/>` +
    `<circle cx="16" cy="17" r="4" fill="${m.tpsColor}"/>` +
    `<text x="27" y="21" fill="${m.live ? "#cfe0d6" : "#9fb2a6"}" font-family="ui-monospace,monospace" font-size="12">${esc(m.label)}</text>` +
    right;
  return svg(body, 256, 60, badgeAriaLabel(m));
}

// Neutral brand fallback — 404 / disabled / control-plane down / render fault.
// Never invents a TPS number; the em-dash is the honest "no data" state.
// 196x40 canvas — matches badgeB's outer size, so an embedder hardcoding
// <img width=196 height=40> from the B mockup doesn't get a letterboxed
// error state.
function neutral(): string {
  return svg(
    `<rect x="1" y="1" width="194" height="38" rx="6" fill="#0b110d" stroke="#25382c" stroke-width="2"/>` +
      `<text x="16" y="25" fill="#7e948a" font-family="ui-monospace,monospace" font-size="13">— · truetick.gg</text>`,
    196,
    40,
    "TrueTick live server status",
  );
}

function svgResponse(body: string): Response {
  return new Response(body, {
    headers: {
      "Content-Type": "image/svg+xml; charset=utf-8",
      "Cache-Control": "public, max-age=15",
    },
  });
}

// The entire body lives inside one try/catch — including parsing `params`
// and the request URL — so there is zero path that can throw out of GET.
// An embeddable badge must never 5xx: a broken <img> tag on someone else's
// README/Discord is worse than an honest "no data" placeholder.
export async function GET(req: Request, { params }: { params: Promise<{ slug: string }> }): Promise<Response> {
  try {
    const { slug } = await params;
    const style = new URL(req.url).searchParams.get("style") === "card" ? "card" : "default";
    const s = await getPublicServerStatus(slug);
    const m = badgeModel(slug, s, style);
    return svgResponse(style === "card" ? badgeC(m) : badgeB(m));
  } catch {
    // 404 (unknown/disabled slug), control-plane down, bad params, or a
    // render fault → neutral brand badge, still HTTP 200.
    return svgResponse(neutral());
  }
}
