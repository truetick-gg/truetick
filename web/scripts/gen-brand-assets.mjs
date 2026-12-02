// web/scripts/gen-brand-assets.mjs
// Regenerates favicon/touch/manifest images from the brand mark SVGs.
// Usage (from web/): node scripts/gen-brand-assets.mjs
import sharp from "sharp";
import pngToIco from "png-to-ico";
import { readFile, writeFile } from "node:fs/promises";
import { resolve, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const webRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");

const mark = await readFile(resolve(webRoot, "public/brand/mark.svg"));
const mark16 = await readFile(resolve(webRoot, "public/brand/mark-16.svg"));

// Rasterise at native 12px grid and upscale nearest — pixels stay crisp.
const px = (svg, size) =>
  sharp(svg).resize(size, size, { kernel: "nearest" }).png().toBuffer();

// favicon.ico: 16 (simplified mark) + 32 (canonical)
await writeFile(
  resolve(webRoot, "app/favicon.ico"),
  await pngToIco([await px(mark16, 16), await px(mark, 32)])
);

// apple-icon: canonical mark 144px centred on dark 180px canvas
await writeFile(
  resolve(webRoot, "app/apple-icon.png"),
  await sharp({ create: { width: 180, height: 180, channels: 4, background: "#0b110d" } })
    .composite([{ input: await px(mark, 144) }])
    .png()
    .toBuffer()
);

// manifest icons: 192 = 12×16 (exact); 512 = 504 (12×42) + 4px background border
await writeFile(resolve(webRoot, "public/brand/icon-192.png"), await px(mark, 192));
await writeFile(
  resolve(webRoot, "public/brand/icon-512.png"),
  await sharp(await px(mark, 504))
    .extend({ top: 4, bottom: 4, left: 4, right: 4, background: "#0b110d" })
    .png()
    .toBuffer()
);
console.log("brand assets written: favicon.ico, apple-icon.png, icon-192/512.png");
