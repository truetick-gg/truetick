import type { Metadata } from "next";
import Link from "next/link";
import { og } from "@/lib/og";
import { TermsChangeNotice, NEW_PRIVACY_IDLE_REMOVAL } from "@/components/marketing/TermsChangeNotice";

export const metadata: Metadata = {
  title: "Privacy Policy",
  description: "What TrueTick collects, why, and what we never do with it.",
  alternates: { canonical: "/privacy" },
  openGraph: og({
    title: "TrueTick — Privacy Policy",
    description: "What TrueTick collects, why, and what we never do with it.",
    url: "/privacy",
    type: "website",
  }),
};

export default function Privacy() {
  return (
    <main className="wrap doc-wrap">
      <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
        <Link href="/">← TrueTick</Link> · Last updated: October 11, 2026
      </p>
      <h1 className="section-title" style={{ margin: "8px 0 24px" }}>Privacy Policy</h1>
      <TermsChangeNotice section="section 4" newText={NEW_PRIVACY_IDLE_REMOVAL} />
      <div className="blog-prose">
        <p>
          Short version: we collect what&apos;s needed to run your servers and bill you, we
          don&apos;t sell or share your data for advertising, and our analytics are cookieless.
        </p>
        <p>
          TrueTick is operated by a sole proprietor (ФОП) registered in Ukraine, who is the data
          controller for the information described here. The operator&apos;s legal name is available
          on request and in the Ukrainian state register (ЕДР). Contact:{" "}
          <a href="mailto:support@truetick.gg">support@truetick.gg</a>.
        </p>

        <h2>1. What we collect</h2>
        <ul>
          <li>
            <strong>Account:</strong> your email address and a hash of your password (we never
            store the password itself). If you arrived through a link with campaign tags
            (utm_source, utm_medium, utm_campaign), we keep those tags with your account to see
            which channels bring customers. Before that they&apos;re held in your browser tab&apos;s
            session storage (gone when the tab closes), never in a cookie, and sent to us only
            when you sign up.
          </li>
          <li>
            <strong>Billing:</strong> your wallet balance and a ledger of charges and top-ups.
            Card details never reach us — checkout is handled entirely by Paddle, our payment
            processor and merchant of record.
          </li>
          <li>
            <strong>Server data:</strong> the worlds, configs and files you upload or generate.
            We store them to run your servers and touch them only for operations (backups,
            quotas, support you ask for).
          </li>
          <li>
            <strong>Operational data:</strong> server state and performance metrics (TPS, MSPT,
            player counts), plus logs needed to keep the platform healthy.
          </li>
          <li>
            <strong>IP addresses:</strong> used transiently for security rate-limiting on login
            and signup.
          </li>
          <li>
            <strong>TickWait reports:</strong> if you run our free <Link href="/tickwait">TickWait</Link>{" "}
            plugin and choose to share a report, we store what it uploads: per-hour sums of its CPU
            measurements and of the number of players online, an hour-of-day profile, the
            server&apos;s CPU model, CPU count and limit, cgroup version, operating system, kernel,
            Java and server versions, and any host or plan label you typed. Not the server&apos;s
            address, player names or world. The IP address an upload or a deletion comes from is
            counted in memory toward hourly limits, and an upload&apos;s is compared with our own
            servers&apos; addresses (to mark reports sent from TrueTick machines); it isn&apos;t saved
            with the report. A shared report is public to anyone with its link.
          </li>
          <li>
            <strong>Analytics:</strong> first-party, cookieless page analytics (self-hosted
            Umami). No cross-site tracking, no advertising identifiers.
          </li>
        </ul>

        <h2>2. What we use it for</h2>
        <p>
          Running your servers, charging your wallet for what you actually use, preventing abuse,
          sending transactional email (such as address verification) when that feature is
          enabled, answering your questions in the server assistant when you use it, publishing
          the TickWait reports you choose to share, and measuring which marketing channels bring
          customers (the campaign tags in §1). Nothing else.
        </p>

        <h2>3. Who else sees data</h2>
        <p>Only processors necessary to operate the service:</p>
        <ul>
          <li><strong>Paddle</strong> — payment processing and invoicing (their privacy policy applies at checkout);</li>
          <li><strong>OVHcloud</strong> — the data center hardware your servers run on: Beauharnois, Canada (NA region) or Gravelines, France (EU region), depending on which you picked;</li>
          <li><strong>Cloudflare</strong> — DNS and network protection for truetick.gg;</li>
          <li><strong>Resend</strong> — delivery of transactional email, when enabled;</li>
          <li><strong>Anthropic</strong> — generates the server assistant&apos;s replies. Only when you use the assistant: what you ask, and what it reads from that server (metrics, lag diagnoses, logs and files), is sent to Anthropic&apos;s API.</li>
        </ul>
        <p>We do not sell personal data and we do not share it with advertisers.</p>

        <h2>4. Retention</h2>
        <p>
          Account data lives while your account does. Deleting a server removes its files and
          backups from our systems. Billing records are kept as long as accounting law requires.
          Stale operational logs are rotated out. A shared TickWait report stays until it&apos;s
          deleted with the token the plugin received when it uploaded it (/tickwait unshare), or
          by us on request. Server assistant conversations are deleted 30
          days after their last message. Anthropic, which generates the assistant&apos;s replies,
          separately deletes API inputs and outputs from its own backend within 30 days of receipt
          or generation, except where it must keep them longer to comply with the law or to
          enforce its Usage Policy: inputs and outputs its automated trust-and-safety systems flag
          as violating that policy are kept for up to 2 years, per{" "}
          <a href="https://privacy.claude.com/en/articles/7996866-how-long-do-you-store-my-organization-s-data">
            its retention policy
          </a>. By default, Anthropic does not use API inputs or outputs to train its models, per{" "}
          <a href="https://privacy.claude.com/en/articles/7996868-is-my-data-used-for-model-training">
            its training-data policy
          </a>.
        </p>

        <h2>5. Your rights</h2>
        <p>
          You can ask us to show, correct, export or delete the personal data we hold about you —
          email <a href="mailto:support@truetick.gg">support@truetick.gg</a> from your account
          address. If you&apos;re in the EU/EEA or UK, this includes your GDPR rights; deletion
          requests are honoured except where billing records must legally be retained.
        </p>

        <h2>6. Security</h2>
        <p>
          Traffic is TLS-encrypted, passwords are hashed with bcrypt, file access is jailed per
          server, and the control plane is not exposed to the public internet. No system is
          perfect; if we learn of a breach affecting your data we will notify you without undue
          delay.
        </p>

        <h2>7. Contact</h2>
        <p>
          Privacy questions: <a href="mailto:support@truetick.gg">support@truetick.gg</a>.
        </p>
      </div>
    </main>
  );
}
