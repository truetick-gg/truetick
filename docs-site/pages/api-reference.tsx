import dynamic from 'next/dynamic'
import type { NextPage } from 'next'
import Head from 'next/head'
import { useEffect, useState } from 'react'
import { ThemeProvider, useTheme } from 'next-themes'

// Scalar (@scalar/api-reference-react) renders its own themed root and
// cannot SSR; load client-only. It follows the Nextra light/dark toggle
// itself (see components/ApiReference.tsx) — this page adds no theme-locked
// colors of its own, which is what the founder's Redoc screenshot lacked.
const ApiReferenceClient = dynamic(() => import('../components/ApiReference'), {
  ssr: false,
  loading: () => <div className="api-reference-loading">Loading API reference…</div>,
})

// Fix round 1, item 5: this page previously had no way back to the rest of
// the docs site and no visible theme control (Scalar's own toggle is
// deliberately hidden — see ApiReference.tsx — so there was only ever the
// site-wide toggle on OTHER pages). TOPBAR_HEIGHT is reserved from Scalar's
// own layout via --scalar-custom-header-height (the CSS variable Scalar's
// stylesheet already reads for exactly this "embedded in someone else's
// header" case — node_modules/@scalar/api-reference-react/dist/style.css,
// `--refs-header-height: calc(var(--scalar-custom-header-height,0px) + …)`),
// so the sidebar/content height math stays correct instead of the reference
// silently overflowing/underlapping by 40px.
const TOPBAR_HEIGHT = 40

function TopBar() {
  const { resolvedTheme, setTheme } = useTheme()
  // Legitimate use of the mount-gate pattern (unlike the bug this fixed
  // elsewhere): this button's LABEL depends on client-only theme state, so
  // rendering it before hydration would show a value the server couldn't
  // have known and briefly flip after mount. That's a one-tick label
  // mismatch on a decorative button, not — as the earlier bug was — the
  // thing that decides Scalar's one-shot dark/light initialization.
  const [mounted, setMounted] = useState(false)
  useEffect(() => setMounted(true), [])

  return (
    <div className="ttk-docs-topbar">
      <a href="/">← TrueTick Docs</a>
      {mounted && (
        <button
          type="button"
          onClick={() => setTheme(resolvedTheme === 'dark' ? 'light' : 'dark')}
          aria-label="Toggle color theme"
        >
          {resolvedTheme === 'dark' ? 'Light mode' : 'Dark mode'}
        </button>
      )}
    </div>
  )
}

// This page is a plain Next.js page, not an .mdx doc page, so nextra-theme-docs
// never wraps it in its <Layout> (which is what normally mounts next-themes'
// ThemeProvider for the rest of the site). Without a provider here, useTheme()
// in ApiReference.tsx always reports "undefined" and Scalar defaults to light
// regardless of the site's toggle. Re-declare the exact same provider config
// nextra-theme-docs uses internally (attribute/defaultTheme/storageKey) so this
// page reads the same shared localStorage key and system-preference listener —
// same resolved theme as every other page, without duplicating state.
const ApiReferencePage: NextPage = () => {
  return (
    <ThemeProvider attribute="class" defaultTheme="system" storageKey="theme" disableTransitionOnChange>
      <Head>
        <title>API Reference — TrueTick Docs</title>
        <meta
          name="description"
          content="TrueTick REST API reference — 98 operations across 90 paths for server lifecycle, live metrics and tick history, file manager, backups, billing, sign-in, and multi-region capacity."
        />
        <meta name="viewport" content="width=device-width, initial-scale=1.0" />
        <style>{`
          :root {
            --scalar-custom-header-height: ${TOPBAR_HEIGHT}px;
          }
          html, body, #__next {
            height: 100%;
            margin: 0;
            padding: 0;
          }
          .ttk-docs-topbar {
            display: flex;
            align-items: center;
            justify-content: space-between;
            box-sizing: border-box;
            height: ${TOPBAR_HEIGHT}px;
            padding: 0 16px;
            font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif;
            font-size: 13px;
            background: #ffffff;
            border-bottom: 1px solid #dfdfdf;
          }
          .ttk-docs-topbar a {
            color: #316a1c;
            font-weight: 600;
            text-decoration: none;
          }
          .ttk-docs-topbar a:hover {
            text-decoration: underline;
          }
          .ttk-docs-topbar button {
            font: inherit;
            color: #1b1b1b;
            background: transparent;
            border: 1px solid #dfdfdf;
            border-radius: 6px;
            padding: 4px 10px;
            cursor: pointer;
          }
          html.dark .ttk-docs-topbar {
            background: #0f0f0f;
            border-bottom-color: #272727;
          }
          html.dark .ttk-docs-topbar a {
            color: #6cc24a;
          }
          html.dark .ttk-docs-topbar button {
            color: #e7e7e7;
            border-color: #272727;
          }
          /* Fix round 1, item 6: the loading fallback (shown for the one tick
             before the Scalar chunk downloads) previously followed only
             prefers-color-scheme, so a visitor who explicitly chose a theme
             different from their OS setting saw the wrong one flash. The
             site's own ThemeProvider (mounted above, in the initial render)
             injects a blocking script that sets html.dark/html.light from
             localStorage before first paint — see next-themes' source — so
             by the time anything is visible, that class is already correct.
             prefers-color-scheme remains only as the pre-hydration/no-JS
             fallback; the html.* rules, being more specific, always win once
             the class is present. */
          .api-reference-loading {
            display: flex;
            align-items: center;
            justify-content: center;
            height: calc(100vh - ${TOPBAR_HEIGHT}px);
            font-family: 'JetBrains Mono', monospace;
            font-size: 14px;
            color: #57606a;
            background: #fff;
          }
          @media (prefers-color-scheme: dark) {
            .api-reference-loading {
              color: #9fb2a6;
              background: #0b110d;
            }
          }
          html.dark .api-reference-loading {
            color: #9fb2a6;
            background: #0b110d;
          }
          html.light .api-reference-loading {
            color: #57606a;
            background: #fff;
          }
        `}</style>
      </Head>
      <TopBar />
      <ApiReferenceClient />
    </ThemeProvider>
  )
}

export default ApiReferencePage
