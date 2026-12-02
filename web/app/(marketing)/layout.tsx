import { MarketingNav } from "@/components/landing/MarketingNav";
import { MarketingFooter } from "@/components/landing/MarketingFooter";
import { BlockByteStrip } from "@/components/BlockByteStrip";
import { UmamiScript } from "@/lib/analytics-script";
import { SupportWidget } from "@/components/SupportWidget";
import { submitSupport } from "@/app/actions";

// Shared shell for every public marketing page: one nav + footer everywhere.
// URLs are unchanged — the route group is invisible in the path.
//
// The .marketing-shell wrapper (I2, final whole-branch review) scopes the
// 1440px --maxw grid to this route group only — .wrap's default (1200px,
// tokens.css) is what every app/dashboard/ page still gets. It carries no
// `position`, so it does not become the containing block for GridTwinkle's
// absolutely-positioned `.twinkle` layer (that stays anchored to `body`,
// which is `position: relative` — see base.css).
//
// The twinkle cells live on the home page's first screen only since the
// unslop pass (founder, 2026-11-06): on every page and every scroll they read
// as noise between paragraphs. The faint grid itself stays everywhere.
// .shell-fill takes the leftover height so a short page's footer sits at the
// bottom of the screen (landing.css).
export default function MarketingLayout({ children }: { children: React.ReactNode }) {
  return (
    <div className="marketing-shell">
      <BlockByteStrip />
      <MarketingNav />
      {children}
      <div className="shell-fill" />
      <MarketingFooter />
      <SupportWidget action={submitSupport} />
      <UmamiScript />
    </div>
  );
}
