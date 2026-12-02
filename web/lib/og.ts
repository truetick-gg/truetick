// Single source for Open Graph images on the marketing site.
//
// WHY THIS EXISTS (measured 2026-08-12): 61 of the 62 sitemap URLs shipped with
// NO og:image at all. Only "/" had one — and it is the only marketing page that
// does not export its own `openGraph` object.
//
// The cause is in Next's own metadata merge (next/dist/lib/metadata/
// resolve-metadata.js): a segment's file-convention image is folded in only when
// that level's metadata does NOT own an `images` key
//
//     if (openGraph && !source?.openGraph?.hasOwnProperty('images')) { … }
//
// while `case 'openGraph'` replaces `target.openGraph` wholesale with the page's
// object. So any page exporting `openGraph: {…}` discards the root
// app/opengraph-image.tsx card, and every share of it unfurls as naked text —
// on exactly the channels (Discord, Reddit, HN, X) the link-building lane runs on.
//
// Fix: pages pass their openGraph through og(), which injects the brand card
// unless the page supplies its own images. This does not depend on segment or
// merge order, so it cannot regress the way the file convention silently did.
// Collection pages under compare/guides/blog/modpacks instead ship a per-doc
// titled card via their own opengraph-image.tsx and are exempt (see og.test.ts).
import type { Metadata } from "next";

type OpenGraph = NonNullable<Metadata["openGraph"]>;

// The brand card rendered by app/opengraph-image.tsx, referenced by its route
// path. Dimensions must match `size` in that file — og.test.ts asserts they do.
export const OG_BRAND_IMAGE = {
  url: "/opengraph-image",
  width: 1200,
  height: 630,
  alt: "TrueTick — Minecraft hosting that shows the TPS",
};

/** Adds the brand OG card to a page's openGraph unless it declares its own images. */
export function og<T extends OpenGraph>(openGraph: T): T {
  return { images: [OG_BRAND_IMAGE], ...openGraph };
}
