import { DocsThemeConfig, useConfig } from 'nextra-theme-docs'
import { useRouter } from 'next/router'
import React from 'react'

const Logo = () => (
  <span style={{ display: 'flex', alignItems: 'center', gap: '10px', fontFamily: 'monospace' }}>
    {/* TPS-pulse brand mark (simplified 12×12 voxel grid) */}
    <svg
      width="28"
      height="28"
      viewBox="0 0 12 12"
      xmlns="http://www.w3.org/2000/svg"
      aria-hidden="true"
      style={{ shapeRendering: 'crispEdges', imageRendering: 'pixelated' }}
    >
      <rect width="12" height="12" fill="#0b110d" />
      <rect x="0" y="5" width="2" height="2" fill="#6cc24a" />
      <rect x="2" y="5" width="2" height="2" fill="#6cc24a" />
      <rect x="4" y="3" width="2" height="2" fill="#6cc24a" />
      <rect x="4" y="5" width="2" height="2" fill="#6cc24a" />
      <rect x="4" y="7" width="2" height="2" fill="#6cc24a" />
      <rect x="6" y="5" width="2" height="2" fill="#6cc24a" />
      <rect x="8" y="5" width="2" height="2" fill="#6cc24a" />
      <rect x="10" y="5" width="2" height="2" fill="#6cc24a" />
      <rect x="0" y="0" width="12" height="1" fill="#25382c" />
      <rect x="0" y="11" width="12" height="1" fill="#25382c" />
      <rect x="0" y="0" width="1" height="12" fill="#25382c" />
      <rect x="11" y="0" width="1" height="12" fill="#25382c" />
    </svg>
    <span style={{ fontSize: '1rem', fontWeight: 600, letterSpacing: '0.01em', color: '#eaf3ec' }}>
      TrueTick <span style={{ color: '#6cc24a' }}>·</span> Docs
    </span>
  </span>
)

const config: DocsThemeConfig = {
  logo: <Logo />,
  project: {
    link: 'https://github.com/truetick-gg/truetick',
  },
  docsRepositoryBase: 'https://github.com/truetick-gg/truetick/tree/main/docs-site',
  footer: {
    text: (
      <span style={{ color: '#9fb2a6', fontSize: '0.85rem' }}>
        © {new Date().getFullYear()} TrueTick — honest Minecraft hosting.{' '}
        <a href="https://truetick.gg" style={{ color: '#6cc24a', textDecoration: 'none' }}>
          truetick.gg
        </a>
      </span>
    ),
  },
  useNextSeoProps() {
    const { frontMatter } = useConfig()
    return {
      titleTemplate: frontMatter.title
        ? `${frontMatter.title} — TrueTick Docs`
        : '%s — TrueTick Docs',
    }
  },
  head: () => {
    const { frontMatter } = useConfig()
    const { asPath } = useRouter()
    // Self-referencing canonical per page so the static-export docs don't compete
    // with themselves on trailing-slash/query variants. Strip query + hash.
    const path = asPath.split('#')[0].split('?')[0]
    const canonical = 'https://docs.truetick.gg' + (path === '/' ? '' : path)
    return (
      <>
        <meta name="viewport" content="width=device-width, initial-scale=1.0" />
        <link rel="canonical" href={canonical} />
        <meta property="og:title" content={frontMatter.title ?? 'TrueTick Docs'} />
        <meta
          property="og:description"
          content={frontMatter.description ?? 'TrueTick API documentation — honest Minecraft hosting platform'}
        />
        {/* Brand TPS-pulse mark (the /favicon.ico referenced before never existed → 404). */}
        <link rel="icon" href="/mark-16.svg" type="image/svg+xml" />
        <link rel="icon" href="/icon-192.png" type="image/png" sizes="192x192" />
      </>
    )
  },
  primaryHue: 110,
  primarySaturation: 50,
  sidebar: {
    titleComponent: ({ title }) => <>{title}</>,
    defaultMenuCollapseLevel: 1,
    toggleButton: true,
  },
  toc: {
    backToTop: true,
  },
}

export default config
