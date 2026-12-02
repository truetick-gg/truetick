// Server-list icon helpers for the panel's "Server list" card (ADR-0080).
// checkIcon mirrors internal/servericon.Validate (PNG signature + IHDR 64×64)
// and both run on the same fixtures (internal/servericon/testdata), so the
// panel never calls a file the node — or Paper — will reject.

export type IconFormat = "WebP" | "JPEG" | "GIF" | "BMP" | "unknown";
export type IconCheck =
  | { kind: "ok" }
  | { kind: "not-png"; format: IconFormat }
  | { kind: "bad-png" }
  | { kind: "wrong-size"; width: number; height: number };

export const ICON_SIZE = 64;
const PNG_MAGIC = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];

function ascii(b: Uint8Array, from: number, len: number): string {
  return String.fromCharCode(...b.subarray(from, from + len));
}

export function sniffFormat(b: Uint8Array): IconFormat {
  if (ascii(b, 0, 4) === "RIFF" && ascii(b, 8, 4) === "WEBP") return "WebP";
  if (b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff) return "JPEG";
  if (ascii(b, 0, 4) === "GIF8") return "GIF";
  if (ascii(b, 0, 2) === "BM") return "BMP";
  return "unknown";
}

export function checkIcon(b: Uint8Array): IconCheck {
  const isPng = b.length >= 8 && PNG_MAGIC.every((v, i) => b[i] === v);
  if (!isPng) return { kind: "not-png", format: sniffFormat(b) };
  if (b.length < 24 || ascii(b, 12, 4) !== "IHDR") return { kind: "bad-png" };
  const dv = new DataView(b.buffer, b.byteOffset, b.byteLength);
  const width = dv.getUint32(16);
  const height = dv.getUint32(20);
  if (width !== ICON_SIZE || height !== ICON_SIZE) return { kind: "wrong-size", width, height };
  return { kind: "ok" };
}

export type FitMode = "fit" | "fill";
export type DrawRect = { sx: number; sy: number; sw: number; sh: number; dx: number; dy: number; dw: number; dh: number };

// fit: the whole picture, transparent margins; fill: centre square crop.
export function iconDrawRect(srcW: number, srcH: number, mode: FitMode, size = ICON_SIZE): DrawRect {
  if (mode === "fill") {
    const side = Math.min(srcW, srcH);
    return {
      sx: Math.floor((srcW - side) / 2), sy: Math.floor((srcH - side) / 2), sw: side, sh: side,
      dx: 0, dy: 0, dw: size, dh: size,
    };
  }
  const scale = Math.min(size / srcW, size / srcH);
  const dw = Math.max(1, Math.round(srcW * scale));
  const dh = Math.max(1, Math.round(srcH * scale));
  return { sx: 0, sy: 0, sw: srcW, sh: srcH, dx: Math.floor((size - dw) / 2), dy: Math.floor((size - dh) / 2), dw, dh };
}

// Pixel art (≤64 px) is scaled up without smoothing so it stays crisp.
export function isPixelArt(srcW: number, srcH: number): boolean {
  return srcW <= ICON_SIZE && srcH <= ICON_SIZE;
}

// halvingChain: intermediate sizes for a stepwise downscale (each twice the
// next, ending just above dst) — one big drawImage step aliases badly.
export function halvingChain(srcW: number, srcH: number, dstW: number, dstH: number): Array<{ w: number; h: number }> {
  let w = dstW;
  let h = dstH;
  while (w * 2 <= srcW && h * 2 <= srcH) {
    w *= 2;
    h *= 2;
  }
  const out: Array<{ w: number; h: number }> = [];
  while (w > dstW) {
    out.push({ w, h });
    w /= 2;
    h /= 2;
  }
  return out;
}

export function pngDataUrl(b: Uint8Array): string {
  let s = "";
  for (const x of b) s += String.fromCharCode(x);
  return "data:image/png;base64," + btoa(s);
}

// Uint8Array<ArrayBuffer> (not the ArrayBufferLike default): TypeScript 5.9
// (web/package-lock.json) only accepts the ArrayBuffer-backed form as a fetch
// body.
export type ConvertedIcon = { png: Uint8Array<ArrayBuffer>; srcW: number; srcH: number };

function canvas(w: number, h: number): [HTMLCanvasElement, CanvasRenderingContext2D] {
  const c = document.createElement("canvas");
  c.width = w;
  c.height = h;
  const ctx = c.getContext("2d");
  if (!ctx) throw new Error("canvas unavailable");
  return [c, ctx];
}

// convertToIconPng decodes any browser-readable image and re-encodes it as a
// 64×64 PNG (metadata dropped by the re-encode). Throws when the browser
// cannot decode the file (e.g. HEIC outside Safari). Browser-only: jsdom has
// no canvas, so this is verified live on DEV, not in vitest.
export async function convertToIconPng(file: Blob, mode: FitMode): Promise<ConvertedIcon> {
  const bmp = await createImageBitmap(file);
  try {
    const r = iconDrawRect(bmp.width, bmp.height, mode);
    const [out, ctx] = canvas(ICON_SIZE, ICON_SIZE);
    let src: CanvasImageSource = bmp;
    let { sx, sy, sw, sh } = r;
    if (isPixelArt(bmp.width, bmp.height)) {
      ctx.imageSmoothingEnabled = false;
    } else {
      for (const step of halvingChain(sw, sh, r.dw, r.dh)) {
        const [c, cc] = canvas(step.w, step.h);
        cc.imageSmoothingQuality = "high";
        cc.drawImage(src, sx, sy, sw, sh, 0, 0, step.w, step.h);
        src = c;
        sx = 0;
        sy = 0;
        sw = step.w;
        sh = step.h;
      }
      ctx.imageSmoothingQuality = "high";
    }
    ctx.drawImage(src, sx, sy, sw, sh, r.dx, r.dy, r.dw, r.dh);
    const blob = await new Promise<Blob | null>((res) => out.toBlob(res, "image/png"));
    if (!blob) throw new Error("PNG encode failed");
    return { png: new Uint8Array(await blob.arrayBuffer()), srcW: bmp.width, srcH: bmp.height };
  } finally {
    bmp.close();
  }
}
