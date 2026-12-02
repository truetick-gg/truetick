'use client'

import React, { useMemo } from 'react'
import { ApiReferenceReact } from '@scalar/api-reference-react'
import { useTheme } from 'next-themes'
import '@scalar/api-reference-react/style.css'

// Fix round 1, item 1: Scalar's stock palette fails WCAG AA at the sizes it's
// actually rendered at. Measured (chrome-devtools, computed color vs.
// effective background, both themes) against Scalar 0.9.72's real variables
// (node_modules/@scalar/api-reference-react/dist/style.css — `.light-mode`/
// `.dark-mode` set --scalar-color-1/2/3 and --scalar-color-accent; confirmed
// these are the classes Scalar puts on <body>, not a guess):
//   light --scalar-color-3 #8e8e8e on --scalar-background-1 #fff   = 3.28:1  FAIL
//   light --scalar-color-2 #757575 on --scalar-background-2 #f6f6f6 = 4.26:1  FAIL
//   dark  --scalar-color-3 #797979 on --scalar-background-1 #0f0f0f = 4.40:1  FAIL
//   our brand green #6cc24a used as TEXT (light --scalar-color-accent) on #fff = 2.22:1  FAIL
// Replacement values below were computed against the WCAG contrast formula
// for all three of Scalar's background tiers (background-1/2/3: #fff/#f6f6f6/
// #e7e7e7 light, #0f0f0f/#1a1a1a/#272727 dark) — every one clears 4.5:1 with
// margin (worst case 4.57:1 on light color-3 vs background-3; see the fix
// report for the full table). Dark color-2 and the dark accent are left at
// Scalar's stock values because they already clear AA everywhere (5.99:1 and
// 6.72:1 worst case) — only override what's actually broken.
//
// Fix round 2, item 1: the first pass missed Scalar's SEMANTIC palette
// (--scalar-color-green/red/blue/orange/purple/yellow), which drives every
// HTTP-method badge (@scalar/helpers/dist/http/http-info.js:
// GET=blue, POST=green, PUT=orange, PATCH=yellow, DELETE=red, OPTIONS=purple)
// plus .property-required (orange), .property-read-only (blue), and
// .property-write-only (green) labels. My round-1 audit script silently
// skipped every one of these: style.css has an
// `@supports (color: color(display-p3 1 1 1))` block that re-declares all
// six on top of the sRGB base values, Chrome resolves getComputedStyle().color
// to `color(display-p3 …)` for them, and my parseColor only matched
// `rgba?(...)` — so these elements were dropped from the audit (`fg` came
// back null), not measured and passed. Real ratios (computed from the P3
// values' CIE Y luminance, not gamut-mapped sRGB, since Y is luminance
// regardless of source gamut): light green 4.06:1, red 4.49:1, yellow
// 1.75:1(!), blue 4.11:1, orange 3.16:1 — every one under 4.5 on
// background-1 alone, worse on -2/-3; purple was the only one already
// passing (9.16:1 min). Dark mode: red 3.85:1 min, the rest already passed.
// Replacements darken (light) / lighten (dark) each stock hue along its own
// line toward black/white until every one of Scalar's three background
// tiers clears 4.5:1, then keep going a little further for margin (worst
// case 4.53:1, see the fix report's full table) — not just retuning the
// exact colors named in the founder's screenshot.
const CONTRAST_FIX_CSS = `
.light-mode {
  --scalar-color-2: #636363;
  --scalar-color-3: #676767;
  --scalar-color-accent: #316a1c;
  --scalar-color-green: #05754f;
  --scalar-color-red: #d00005;
  --scalar-color-yellow: #7c6411;
  --scalar-color-blue: #006bab;
  --scalar-color-orange: #b53e00;
  /* --scalar-color-query backs the (unused-by-us) HTTP QUERY method badge —
     no operation in our spec uses it today, but it's the same REQUEST_METHODS
     palette family and a future addition shouldn't silently reintroduce this
     class of bug. Stock #007b80 fails background-3 (4.10:1); this clears
     4.60:1 there. */
  --scalar-color-query: #007277;
}
.dark-mode {
  --scalar-color-3: #9a9a9a;
  --scalar-color-accent: #6cc24a;
  --scalar-color-red: #e86665;
}
`

// Self-hosted Scalar (ADR-0035 keeps the portal static). No proxyUrl on
// purpose: "Try it" must call api.truetick.gg directly (CORS is open there,
// ADR-0084) — a third-party proxy would see users' keys.
export default function ApiReference() {
  const { resolvedTheme } = useTheme()
  const isDark = resolvedTheme === 'dark'

  // Fix round 1, item 6: memoize so an unrelated re-render of this component
  // doesn't hand ApiReferenceReact a new object identity, which would fire
  // its `updateConfiguration` effect for no reason. Only recompute when the
  // theme actually changes.
  const configuration = useMemo(
    () => ({
      url: '/openapi.json',
      hideDownloadButton: false,
      withDefaultFonts: false,
      // Follow the Nextra light/dark toggle instead of Scalar's own — one
      // switch, one source of truth, no light-on-white/dark-on-dark
      // combinations the founder hit with Redoc (2026-09-22 screenshot).
      forceDarkModeState: (isDark ? 'dark' : 'light') as 'dark' | 'light',
      hideDarkModeToggle: true,
      customCss: CONTRAST_FIX_CSS,
      // Fix round 1, item 4: explicitly disable Scalar-cloud features so a
      // future version bump can't silently turn one on for a static,
      // self-hosted portal that never talks to Scalar's backend.
      showDeveloperTools: 'never' as const,
      agent: { disabled: true },
      mcp: { disabled: true },
      telemetry: false,
      // Same rationale: the sidebar's "Open API Client" link sends the spec
      // URL to client.scalar.com. hideClientButton isn't one of the four
      // named in the review, but it's the same class of Scalar-cloud
      // surface, found while verifying the other four actually worked.
      hideClientButton: true,
    }),
    [isDark],
  )

  return (
    // Fix round 1, item 6: `key={resolvedTheme}` is not a defensive extra —
    // it is THE mechanism that makes theme changes take effect. Scalar's own
    // React wrapper (@scalar/api-reference-react/dist/index.js) calls
    // createApiReference() exactly once per mount and only ever calls
    // updateConfiguration() afterward; updateConfiguration does not reliably
    // re-derive the dark/light choice (that's the bug this whole override
    // exists to work around — see the fix report). Changing `key` forces
    // React to unmount and remount ApiReferenceReact from scratch whenever
    // resolvedTheme's value changes, so createApiReference() runs again with
    // the now-current, correct isDark baked in from the start.
    <ApiReferenceReact key={resolvedTheme} configuration={configuration} />
  )
}
