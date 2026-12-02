import type { Metadata } from "next";
import Link from "next/link";
import { og } from "@/lib/og";
import { DISCORD_INVITE } from "@/lib/links";

export const metadata: Metadata = {
  title: "Contact",
  description: "How to reach TrueTick: support inbox, Discord, and where to look first for account, billing or server problems.",
  alternates: { canonical: "/contact" },
  openGraph: og({
    title: "Contact TrueTick",
    description: "Support inbox, Discord, and where to look first for account, billing or server problems.",
    url: "/contact",
    type: "website",
  }),
};

/**
 * /contact — the site had none before 2026-08-12.
 *
 * Founder decision, same date: state NO response time. The support widget
 * already refuses to invent one ("no invented response times, no fake online
 * indicator") and this page must not undercut that by promising hours we have
 * never measured. Channels only.
 */
export default function Contact() {
  const hasDiscord = DISCORD_INVITE && DISCORD_INVITE !== "#";
  return (
    <main className="wrap doc-wrap">
      <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
        <Link href="/">← TrueTick</Link>
      </p>
      <h1 className="section-title" style={{ margin: "8px 0 24px" }}>Contact</h1>
      <div className="blog-prose">
        <p>
          Two channels, both read by the people who build the platform. There is no ticket queue and
          no first-line script to get past.
        </p>

        <h2>Email</h2>
        <p>
          <a href="mailto:support@truetick.gg">support@truetick.gg</a> is best for anything touching
          your account: billing, refunds, a payment that looks wrong, or a request to delete your
          data. Write from your account address if you can, so we can find you without a round trip.
        </p>

        <h2>Discord</h2>
        <p>
          {hasDiscord ? (
            <>
              <a href={DISCORD_INVITE} target="_blank" rel="noopener noreferrer">Our Discord server</a>{" "}
              is the fastest place for &ldquo;is this normal?&rdquo; questions, such as lag you
              cannot explain, a plugin that will not load or a modpack that crashes on boot. Server owners
              help each other there too, and it is where we post when something on the platform is
              broken.
            </>
          ) : (
            <>
              The Discord invite is not configured on this build. Use{" "}
              <a href="mailto:support@truetick.gg">support@truetick.gg</a> instead.
            </>
          )}
        </p>

        <h2>Before you write, these answer most things faster</h2>
        <ul>
          <li>
            <Link href="/status">Live platform status</Link>: if TPS or capacity looks wrong across
            the board, it will show there first.
          </li>
          <li>
            <Link href="/guides">Guides</Link>: setup, server networks, and the config we ship on
            every new server.
          </li>
          <li>
            <Link href="/pricing">Pricing</Link> and the{" "}
            <Link href="/minecraft-server-cost">cost calculator</Link>: for &ldquo;why is my bill
            this?&rdquo;, the calculator usually answers it in a few seconds.
          </li>
          <li>
            <Link href="/refunds">Refund policy</Link>: unspent wallet credit is refundable, and the
            page explains how.
          </li>
        </ul>

        <h2>What we will not tell you here</h2>
        <p>
          We don&apos;t give a reply time. We have not measured it well enough to promise a number, and we do not
          print response times we cannot back. There is no support SLA. If that matters for what
          you are running, it is a fair reason to pick a bigger host.
        </p>

        <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
          TrueTick is operated by a sole proprietor (ФОП) registered in Ukraine; see the{" "}
          <Link href="/terms">terms</Link> and <Link href="/about">about page</Link>.
        </p>
      </div>
    </main>
  );
}
