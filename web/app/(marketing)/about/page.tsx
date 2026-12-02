import type { Metadata } from "next";
import Link from "next/link";
import { og } from "@/lib/og";
import { RATE_PER_GB_HR, FLAT_PER_GB_MO, IDLE_SLEEP_MINUTES } from "@/lib/pricing";

export const metadata: Metadata = {
  title: "About TrueTick",
  description: "What TrueTick is, the one promise it makes about your CPU, how that promise is enforced in code, and what it deliberately does not claim.",
  alternates: { canonical: "/about" },
  openGraph: og({
    title: "About TrueTick",
    description: "The one promise we make about your CPU, how it's enforced in code, and what we deliberately don't claim.",
    url: "/about",
    type: "website",
  }),
};

/**
 * /about — measured gap 2026-08-12: the site had no /about and no /contact at
 * all, while taking card payments. "Who is behind this site" is a standard
 * quality signal and we had nowhere for a reader (or a rater) to land.
 *
 * Scope decision by the founder, same date: this page describes the PROJECT, not
 * a person — no name, no photo, no byline. So it leans entirely on artifacts a
 * reader can verify for themselves, which is the only substitute available.
 *
 * Honesty rules that apply hardest here (every claim below is traceable):
 *   - prices interpolate from lib/pricing.ts, never typed in;
 *   - no uptime figure, no SLA, no review score, no customer count;
 *   - no region names — the fleet is rendered live on /status, and hardcoding
 *     it here would drift the moment a node moves.
 */
export default function About() {
  return (
    <main className="wrap doc-wrap">
      <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
        <Link href="/">← TrueTick</Link>
      </p>
      <h1 className="section-title" style={{ margin: "8px 0 24px" }}>About TrueTick</h1>
      <div className="blog-prose">
        <p>
          TrueTick is Minecraft server hosting with one promise you can check:{" "}
          <strong>the CPU your server is sold is the CPU your server gets.</strong> Most of this
          site exists so you can verify it.
        </p>

        <h2>Why the CPU matters most</h2>
        <p>
          A Minecraft server runs its world on one thread. Twenty times a second it has to finish a
          tick, and if it can&apos;t, the game slows down for everyone on it. So whether a server
          feels good depends less on how much RAM you bought and more on how much of one CPU core it
          gets to itself. If a host sells the same core to many servers, you won&apos;t notice in the
          morning, but you will at 8pm.
        </p>
        <p>
          We don&apos;t do that, and it isn&apos;t a policy someone has to remember. It&apos;s
          admission control in the platform: when a node has no capacity left, the system refuses to
          create or wake a server there instead of squeezing it in.
        </p>

        <h2>What you can check yourself</h2>
        <ul>
          <li>
            <strong>Live TPS and MSPT in your panel.</strong> On Paper, Purpur, Vanilla and Fabric
            from 1.20.3, TPS is read from the server&apos;s own tick counter; Forge, NeoForge and
            older Paper and Purpur report their own rate. Vanilla and Fabric below 1.20.3 have no
            tick command, and the panel says so instead of showing a number.
          </li>
          <li>
            <strong>A public fleet page.</strong> <Link href="/status">/status</Link> shows the
            current totals, including the CPU still unreserved on the nodes answering now.
          </li>
          <li>
            <strong>Benchmarks with their method.</strong>{" "}
            <Link href="/benchmarks">/benchmarks</Link> lists the machine, the image digest, the
            load manifest, every raw sample, and the runs we threw out for bad methodology.
          </li>
          <li>
            <strong>Comparison pages that credit competitors.</strong>{" "}
            <Link href="/compare">/compare</Link> is written by the paid host, which is a conflict of
            interest, so those pages link the competitor&apos;s own sources and say where they are
            better.
          </li>
        </ul>

        <h2>How billing works</h2>
        <p>
          You top up a wallet and your servers draw it down. Metered servers are billed{" "}
          ${RATE_PER_GB_HR.toFixed(3)} per active GB-hour and cost nothing while asleep. An empty
          server stays up for its idle timeout ({IDLE_SLEEP_MINUTES} minutes by default; owners can
          set their own per server), then shuts down and wakes again when a player connects.
          Always-on servers are{" "}
          ${FLAT_PER_GB_MO.toFixed(2)} per GB of RAM per month. Which one is cheaper depends entirely
          on how many hours a day your server is awake; the{" "}
          <Link href="/minecraft-server-cost">cost calculator</Link> answers that for your case, and
          unspent credit is refundable under the <Link href="/refunds">refund policy</Link>.
        </p>

        <h2>Who operates it</h2>
        <p>
          TrueTick is operated by a sole proprietor (ФОП) registered in Ukraine, the same entity
          named in the <Link href="/terms">terms of service</Link>. Card payments are handled by
          Paddle as merchant of record, so Paddle appears on your statement and issues invoices and
          refunds. It is a small operation: support is{" "}
          <Link href="/contact">one inbox and one Discord</Link>, answered by people who work on the
          platform itself.
        </p>

        <h2>What we deliberately do not claim</h2>
        <p>
          You won&apos;t find an uptime percentage, a star rating or a customer count here, because
          we don&apos;t have measurements for them that we&apos;d stand behind. There is no uptime
          SLA and no promised response time. Where we have no number, the page says so.
        </p>
      </div>
    </main>
  );
}
