import { BrandMark } from "@/components/BrandMark";
import { DISCORD_INVITE, DOCS_URL } from "@/lib/links";
import { FREE_PLAN_ENDED, UNPAID_CREDIT_ENDED } from "@/lib/pricing";

// Shared marketing footer (was inline in app/page.tsx). Copy unchanged except
// hrefs: brand #top -> /, and in-page anchors made absolute (/#section) so
// they work from any route.
export function MarketingFooter() {
  return (
    <footer className="foot">
      <div className="wrap">
        <div className="foot-grid">
          <div>
            <a className="brand" href="/" style={{ marginBottom: 14 }}>
              <BrandMark size={28} />
              TrueTick
            </a>
            <p style={{ color: "var(--text-dim)", fontSize: 14.5, maxWidth: "34ch" }}>
              Minecraft hosting that shows you the TPS. Metered + scale-to-zero.
            </p>
          </div>
          <div>
            <h3>Product</h3>
            <a href="/#panel">Features</a>
            <a href="/pricing">Pricing</a>
            {FREE_PLAN_ENDED ? null : <a href="/free">Free tier</a>}
            {UNPAID_CREDIT_ENDED ? null : <a href="/earn">Earn credits</a>}
            <a href="/minecraft-server-cost">Calculator</a>
            <a href="/#panel">TPS dashboard</a>
            <a href="/blog">Blog</a>
          </div>
          <div>
            <h3>Learn</h3>
            <a href="/compare/aternos">vs Aternos</a>
            <a href="/guides/how-to-make-a-minecraft-server">How to make a server</a>
            <a href="/modpacks">Modpacks</a>
            {/* The only per-core page had one contextual inbound link (from /guides,
                measured 2026-09-24) — a demand probe nobody can reach measures nothing. */}
            <a href="/minecraft-server-hosting/paper">Paper hosting</a>
            <a href="/compare">Compare</a>
            <a href="/guides">Guides</a>
            <a href="/help">Help: using the panel</a>
            {/* /benchmarks had ZERO inbound links from the whole site (measured
                2026-08-12) — nav, footer and body copy all missed it, so the one
                asset built to attract links was reachable only via sitemap. */}
            <a href="/benchmarks">Benchmarks</a>
            <a href="/tickwait">TickWait: measure CPU wait</a>
          </div>
          <div>
            <h3>Developers</h3>
            <a href="/developers">For developers</a>
            <a href={DOCS_URL} target="_blank" rel="noopener noreferrer">Docs</a>
            <a href={`${DOCS_URL}/api-reference`} target="_blank" rel="noopener noreferrer">API reference</a>
            <a href={`${DOCS_URL}/libraries/cli`} target="_blank" rel="noopener noreferrer">CLI</a>
            <a href={`${DOCS_URL}/libraries/mcp`} target="_blank" rel="noopener noreferrer">MCP server</a>
          </div>
          <div>
            <h3>Company</h3>
            <a href="/about">About</a>
            <a href="/contact">Contact</a>
            <a href="/#honesty">Why others lag</a>
            <a href="/help/import-world">Migration</a>
            <a href="/#faq">FAQ</a>
            <a href="/terms">Terms</a>
            <a href="/privacy">Privacy</a>
            <a href="/refunds">Refunds</a>
          </div>
          <div>
            <h3>Support</h3>
            <a href="/contact">Contact us</a>
            {/* Went to the old /#objections block, not Discord (UI/UX audit 2026-09-23). */}
            <a href={DISCORD_INVITE} target="_blank" rel="noopener noreferrer">Discord <span aria-hidden="true">↗</span></a>
            <a href="/status">Status</a>
            <a href="/trust">Trust &amp; security</a>
            <a href="https://status.truetick.gg" target="_blank" rel="noopener noreferrer">Uptime <span aria-hidden="true">↗</span></a>
          </div>
        </div>
        <div className="foot-bottom">
          <span className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
            © 2026 TrueTick. Not affiliated with Mojang / Microsoft.
          </span>
          <div className="pay">
            <span className="pay-badge">Cards</span>
            <span className="pay-badge">PayPal</span>
            <span className="pay-badge">Paddle</span>
          </div>
        </div>
      </div>
    </footer>
  );
}
