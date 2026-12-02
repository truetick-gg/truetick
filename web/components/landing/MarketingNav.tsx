import { BrandMark } from "@/components/BrandMark";
import { NavLink } from "@/components/NavLink";
import { MobileNav } from "@/components/landing/MobileNav";
import { DOCS_URL } from "@/lib/links";
import { FREE_PLAN_ENDED } from "@/lib/pricing";

// Shared marketing chrome: the same nav on every public page (was inline in app/page.tsx).
// Section links are absolute (/#panel) so they work from any route.
export function MarketingNav() {
  return (
    <nav className="nav">
      <div className="wrap nav-in">
        <a className="brand" href="/">
          <BrandMark size={30} />
          TrueTick
        </a>
        <div className="nav-links">
          <a href="/#panel">Features</a>
          <a href="/pricing">Pricing</a>
          {FREE_PLAN_ENDED ? null : <NavLink href="/free">Free</NavLink>}
          {/* Front door of the content layer. Until 2026-08-12 /guides, /compare,
              /modpacks and /benchmarks were reachable from the footer only (and
              /benchmarks from nowhere at all), so the pages we most want crawled
              and read had no sitewide entry point. */}
          <NavLink href="/guides">Guides</NavLink>
          <a href="/#faq">FAQ</a>
          <NavLink href="/developers">Developers</NavLink>
          <a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Docs ↗</a>
          <NavLink href="/blog">Blog</NavLink>
          <NavLink href="/status">Status</NavLink>
        </div>
        <div className="nav-right">
          <a href="/login" className="btn btn-ghost">Log in</a>
          <a href="/signup" className="btn btn-primary" data-umami-event="cta-create-nav">Create server</a>
          <MobileNav />
        </div>
      </div>
    </nav>
  );
}
