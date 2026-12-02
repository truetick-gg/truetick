import type { Metadata } from "next";
import Link from "next/link";
import { CtaBand } from "@/components/landing/CtaBand";
import { DOCS_URL } from "@/lib/links";
import { devPageJsonLd, ldJson } from "@/lib/jsonld";
import { IconZap, IconBox, IconCommand, IconPulse } from "@/components/icons";
import { og } from "@/lib/og";
import { IDLE_SLEEP_MINUTES } from "@/lib/pricing";

export const metadata: Metadata = {
  title: "Developers: Minecraft server API, SDK, CLI & MCP",
  description: "Minecraft hosting you can script: a REST API, a TypeScript SDK, a CLI with a live plugin dev loop, and an MCP server to run your server from Claude.",
  alternates: { canonical: "/developers" },
  openGraph: og({ title: "TrueTick for developers", description: "Minecraft hosting you can script: a REST API, a TypeScript SDK, a CLI dev loop, and MCP.", url: "/developers", type: "website" }),
};

const SURFACES = [
  { ic: <IconZap size={24} />, h: "REST API", p: "Manage servers, files, backups, and mods over HTTP. Requests authenticate with a scoped ttk_ key in the x-api-key header and are rate-limited. No admin endpoints are exposed.", cmd: "curl -H \"x-api-key: ttk_…\" https://api.truetick.gg/v1/whoami", href: `${DOCS_URL}/api-reference` },
  { ic: <IconBox size={24} />, h: "TypeScript SDK", p: "Typed client for servers, live metrics, console, files, backups, and mods.", cmd: "npm i @truetick/sdk", href: `${DOCS_URL}/libraries/sdk` },
  { ic: <IconCommand size={24} />, h: "CLI", p: "Manage servers from your terminal, with a live dev loop for plugins and mods.", cmd: "npx @truetick/cli servers list", href: `${DOCS_URL}/libraries/cli` },
  { ic: <IconPulse size={24} />, h: "MCP server", p: "Run and inspect your servers straight from Claude or any MCP client.", cmd: "npx -y @truetick/mcp", href: `${DOCS_URL}/libraries/mcp` },
];

export default function Developers() {
  return (
    <main>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(devPageJsonLd()) }} />

      {/* hero */}
      <section className="sec page-hero"><div className="wrap"><div className="sec-head">
        <span className="eyebrow">For developers</span>
        <h1 className="section-title">Run your Minecraft server from code</h1>
        <p className="section-sub">A REST API, a TypeScript SDK, a CLI, and an MCP server. You get the same never-oversold CPU and live TPS as in the panel, and you can script it.</p>
        <div className="hero-cta" style={{ marginTop: 24 }}>
          <a href={DOCS_URL} className="btn btn-primary btn-lg" target="_blank" rel="noopener noreferrer" data-umami-event="cta-docs-dev">Read the docs ↗</a>
          <Link href="/dashboard/api-keys" className="btn btn-lg">Get an API key</Link>
        </div>
      </div></div></section>

      {/* the dev loop (lead) */}
      <section className="sec sec-alt">
        <div className="wrap hero-grid" style={{ alignItems: "center" }}>
          <div>
            <span className="eyebrow">The dev loop</span>
            {/* Not "edit, save": cli/src/commands/dev.ts watches the built
                artifact (project.artifact), so a source save alone does
                nothing until your build writes a new jar. */}
            <h2 className="section-title" style={{ margin: "16px 0 18px" }}>Build your plugin and it&apos;s live</h2>
            <p className="section-sub">
              <code>truetick dev</code> watches the jar your build produces. When the jar changes, it uploads the new jar over
              SFTP, restarts the server and tails the live log. Your dev server is metered and scales to zero. You pay
              while it&apos;s awake, and by default it goes back to sleep {IDLE_SLEEP_MINUTES} minutes after the last
              player leaves (set <code>idleTimeoutMinutes</code> per server to change that).
            </p>
            <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 18 }}>
              Full walkthrough: <a href={`${DOCS_URL}/guides/deploy-a-plugin`} className="link" target="_blank" rel="noopener noreferrer">deploy a plugin ↗</a>
            </p>
          </div>
          <div className="console-box">
            <div className="console-line mono">$ truetick login --key ttk_…</div>
            <div className="console-line mono">$ truetick init --create --name Dev --ram 4096 --type PAPER --yes</div>
            <div className="console-line mono">$ truetick dev</div>
            <div className="console-line mono" style={{ color: "var(--text-mute)" }}>new jar → upload → restart → live logs, on every build</div>
          </div>
        </div>
      </section>

      {/* four surfaces */}
      <section className="sec"><div className="wrap">
        <div className="sec-head">
          <span className="eyebrow">Four ways in</span>
          <h2 className="section-title">One platform, four surfaces</h2>
        </div>
        <div className="feat-grid">
          {SURFACES.map(s => (
            <div className="feat" key={s.h}>
              <div className="ico" style={{ color: "var(--grass)" }}>{s.ic}</div>
              <h3>{s.h}</h3>
              <p>{s.p}</p>
              <div className="console-line mono fs-xs" style={{ marginTop: 10}}>{s.cmd}</div>
              <p style={{ marginTop: 10 }}><a href={s.href} className="link" target="_blank" rel="noopener noreferrer">Docs ↗</a></p>
            </div>
          ))}
        </div>
      </div></section>

      {/* honesty for code */}
      <section className="sec sec-alt">
        <div className="wrap"><div className="sec-head">
          <span className="eyebrow">Over the API</span>
          <h2 className="section-title">Same rules as the panel</h2>
          <p className="section-sub">
            Read live TPS/MSPT from <code>/metrics</code> for tick-capable cores. These are the same numbers the panel shows,
            from the same never-oversold CPU. Keys are scoped, billing is metered or flat as in the panel, and the public
            reference exposes no admin endpoints. A key can&apos;t do anything you can&apos;t do in the panel.
          </p>
        </div></div>
      </section>

      <CtaBand />
    </main>
  );
}
