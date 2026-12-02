import "./globals.css";
import type { Metadata } from "next";
import { VT323, JetBrains_Mono, Manrope } from "next/font/google";
import { UtmCapture } from "@/components/UtmCapture";
import { SEASON_SCRIPT } from "@/lib/season";

// Self-host the three brand fonts via next/font (build-time, no runtime Google
// Fonts @import — Next's css-loader strips external @import url(), which left the
// voxel fonts unloaded). Each exposes a CSS variable consumed by tokens.css.
const vt323 = VT323({ weight: "400", subsets: ["latin"], variable: "--font-vt323", display: "swap" });
const jetbrainsMono = JetBrains_Mono({ subsets: ["latin"], variable: "--font-jetbrains", display: "swap" });
const manrope = Manrope({ subsets: ["latin"], variable: "--font-manrope", display: "swap" });

export const metadata: Metadata = {
  metadataBase: new URL("https://truetick.gg"),
  title: { default: "TrueTick — Minecraft hosting that shows the TPS", template: "%s — TrueTick" },
  // 88 chars was well under the snippet window (measured 2026-08-12), and this is
  // the fallback description for every page that doesn't set its own, so it earns
  // the room. Deliberately no blanket TPS/MSPT claim: tick metrics are not
  // universal across cores and versions, and a sitewide default can't carry that.
  description: "Minecraft server hosting that shows the tick: guaranteed CPU that is never oversold, and metered billing that charges only while your server is awake.",
  alternates: {
    canonical: "/",
    // Blog feed for readers/aggregators (and some AI ingest). The keywords meta
    // was dropped — Google/Bing ignore it and it only broadcast our target terms.
    types: { "application/rss+xml": "/blog/rss.xml" },
  },
  // Favicon set (design-system TPS-pulse mark). Without this block the head has
  // no icon link at all and the tab falls back to a 404'd /favicon.ico.
  icons: {
    icon: [
      { url: "/brand/mark-16.svg", type: "image/svg+xml" },
      { url: "/brand/icon-192.png", type: "image/png", sizes: "192x192" },
    ],
    apple: "/brand/icon-192.png",
  },
  // "while awake", not "per played hour": metered bills every running minute,
  // including the idle wait after the last player leaves.
  openGraph: {
    title: "TrueTick — Minecraft hosting that shows the TPS",
    description: "Live TPS, no overselling, billed only while your server is awake.",
    url: "/",
    siteName: "TrueTick",
    type: "website",
    locale: "en_US",
  },
  twitter: {
    card: "summary_large_image",
    site: "@Truetickgg",
    creator: "@Truetickgg",
    title: "TrueTick — Minecraft hosting that shows the TPS",
    description: "Live TPS, no overselling, billed only while your server is awake.",
  },
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    // suppressHydrationWarning: SEASON_SCRIPT may stamp data-season on <html>
    // before React hydrates (lib/season.ts); that one attribute is expected to differ.
    <html lang="en" className={`${vt323.variable} ${jetbrainsMono.variable} ${manrope.variable}`} suppressHydrationWarning>
      <head><script dangerouslySetInnerHTML={{ __html: SEASON_SCRIPT }} /></head>
      <body><UtmCapture />{children}</body>
    </html>
  );
}
