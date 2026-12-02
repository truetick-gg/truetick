import Image from "next/image";
import { DOCS_URL } from "@/lib/links";

/**
 * Wide rows, screenshot and copy alternating sides. Replaces the old
 * #showcase section and the six-tile FeaturesSection, which between them used
 * one composition ("text left, box right") for the third time on the page and
 * showed the product exactly zero times.
 *
 * Screenshots are of the showcase server (spec §8), shot from the real panel.
 *
 * Landing compression (2026-11-09): the console/files row and the eight-card
 * CapabilityStrip below this section became two plain sentences at the end of
 * the tour (PanelMore). Console and files are what every host has; the tour
 * keeps the three things that are ours: the tick, the catalog check and the
 * assistant (with the one real customer quote the site has).
 */
const ROWS = [
  {
    img: "/landing/tour-tick.png",
    // Real PNG dimensions (1144x600, retaken 2026-11-07 on demo) — do not swap in a placeholder ratio.
    // Next emits these as the box's intrinsic aspect-ratio; .tour-shot img
    // sets height:auto with no object-fit, so a wrong pair here stretches a
    // correctly-proportioned screenshot into the wrong box (found in review:
    // all three rows previously shared one hardcoded 1600x1000/1.6:1 box).
    // Re-shot 2026-08-31 with the spec line cropped out: the original frame
    // included "NA 2 (Beauharnois)", i.e. a node id, on a page whose rule is
    // that no individual node is ever named. landing-honesty.test.tsx enforces
    // that rule over textContent, and pixels are invisible to it — so the shot
    // has to be composed to obey a rule no test can check for it. The
    // 2026-11-07 retake clips from the tiles down, so the spec line stays out.
    imgW: 1144,
    imgH: 600,
    alt: "Server overview showing live TPS and MSPT tiles above a 24-hour tick history chart",
    eyebrow: "Tick health",
    h: "Live tick health, with 24 hours of history",
    // Shortened in the unslop pass (2026-11-06). "From Minecraft 1.20.3" binds
    // to all four cores: below it Paper and Purpur fall back to their own
    // /tps and /mspt (tickFlavorFor → "paper", internal/serverstats/
    // collector.go) — a core-reported rate with no p95 — so the floor and that
    // fallback are both stated, as in the home FAQ.
    p: "On Paper, Purpur, Vanilla and Fabric from Minecraft 1.20.3, we count TPS off the world's own tick counter and show MSPT with its p95. Forge, NeoForge, and Paper and Purpur below 1.20.3 report their own rate, with no p95. Below 1.20.3, Vanilla and Fabric have no tick command at all, so the panel says that instead of showing a number.",
  },
  {
    img: "/landing/tour-plugins.png",
    // Real PNG dimensions — retaken 2026-11-07 on demo (first shot 2026-09-25 on DEV once rows gained a Version button).
    imgW: 1140,
    imgH: 675,
    alt: "Plugins pane with three installed plugins, each with Version and Remove buttons, above the Modrinth catalog, where the installed ones are marked Installed",
    eyebrow: "Plugins and mods",
    h: "Install from Modrinth without leaving the panel",
    p: "Search the catalog and click Add. It covers Paper and Purpur plugins and Fabric, Forge and NeoForge modpacks. The panel checks a pack's loader against your server first, so a pack for the wrong loader is refused before it can break the boot.",
  },
];

/**
 * The assistant row has no screenshot — the shot slot carries a customer's own
 * words instead. Verbatim excerpts (ellipsis marks a cut, nothing reworded) from
 * a server owner on the TrueTick Discord, 2026-10-08 and 2026-10-09, the second
 * in reply to the founder asking for a concrete example. Not attributed by
 * handle without their OK. Every claim in the copy maps to
 * content/help/server-assistant.md: cards for console commands, Skript and
 * plugin installs; Undo for 7 days on settings, files and ports; no wallet
 * charge, a monthly allowance; Velocity proxies don't get it.
 */
function AssistantRow() {
  return (
    <div className="tour-row">
      <figure className="tour-shot tour-quote">
        <blockquote>
          <p>&ldquo;I can do simple but tedious tasks like so much faster now&rdquo;</p>
          <p>
            &ldquo;I use it for managing files like I can create a file named &lsquo;example&rsquo; I can
            add text to that file this is very good for skripts. And also you can add plugins with it
            &hellip; it&apos;s even integrated into the panel so it doesn&apos;t feel like those cheap ai
            helpers in websites.&rdquo;
          </p>
        </blockquote>
        <figcaption>— a TrueTick server owner, on our Discord · October 2026</figcaption>
      </figure>
      <div className="tour-copy">
        <span className="eyebrow">Ask about this server</span>
        <h3 className="section-title tour-h">An assistant that reads your server and makes the change</h3>
        <p className="section-sub">
          Ask in your own words, like &ldquo;set up voice chat&rdquo;. It reads your server&apos;s TPS,
          logs, files and plugins and makes the change. Console commands, Skript scripts and plugin
          installs wait until you click Apply, and its changes to settings, files and ports can be
          undone for 7 days. It&apos;s an AI and can be wrong, so it tells you what it changed. It
          doesn&apos;t charge your wallet; each account gets a monthly allowance.
        </p>
        <p style={{ marginTop: 14 }}>
          <a className="link" href="/help/server-assistant" data-umami-event="cta-assistant-help">How the assistant works →</a>
        </p>
      </div>
    </div>
  );
}

export function PanelTour() {
  return (
    <section className="sec" id="panel">
      <div className="wrap">
        <div className="sec-head">
          <span className="eyebrow">The panel</span>
          <h2 className="section-title">What you use day to day</h2>
        </div>
        <div className="tour">
          {ROWS.map((r, i) => (
            <div className={"tour-row" + (i % 2 ? " flip" : "")} key={r.img}>
              <div className="tour-shot">
                <Image src={r.img} alt={r.alt} width={r.imgW} height={r.imgH} sizes="(max-width: 980px) 100vw, 55vw" />
              </div>
              <div className="tour-copy">
                <span className="eyebrow">{r.eyebrow}</span>
                <h3 className="section-title tour-h">{r.h}</h3>
                <p className="section-sub">{r.p}</p>
              </div>
            </div>
          ))}
          <AssistantRow />
        </div>
        <PanelMore />
      </div>
    </section>
  );
}

/**
 * What CapabilityStrip's eight cards said, as two sentences. Every item is
 * still true and still linked from the help centre; the landing just stops
 * giving each one a box. Bedrock is flat-only (a Bedrock join can't wake a
 * sleeping server) and Paper/Purpur-only (help/connect-and-share.md); the
 * database is MySQL-compatible. Not "one-click rollback", which the strip
 * used to say: a restore needs a stopped server and the word "restore" typed
 * into a dialog (help/backups-restore.md), so no click count is promised.
 */
function PanelMore() {
  return (
    <div className="tour-more">
      <p>
        Also in the panel: a console and file manager in the browser, SFTP, daily backups you can
        restore or download, a MySQL-compatible database per server, extra ports for voice chat and
        web maps, Bedrock crossplay for Paper and Purpur on the flat plan, teammates and a scheduler.
      </p>
      <p>
        Everything the panel does is also a REST call, with a TypeScript SDK, a CLI and an MCP
        server.{" "}
        <a className="link" href="/developers" data-umami-event="cta-developers">For developers →</a>
        {" · "}
        <a className="link" href={DOCS_URL} target="_blank" rel="noopener noreferrer" data-umami-event="cta-docs">Read the docs →</a>
      </p>
    </div>
  );
}
