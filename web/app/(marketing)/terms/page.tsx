import type { Metadata } from "next";
import Link from "next/link";
import { og } from "@/lib/og";
import { TermsChangeNotice, NEW_TERMS_IDLE_REMOVAL } from "@/components/marketing/TermsChangeNotice";

export const metadata: Metadata = {
  title: "Terms of Service",
  description: "The terms that govern your use of TrueTick Minecraft hosting.",
  alternates: { canonical: "/terms" },
  openGraph: og({
    title: "TrueTick — Terms of Service",
    description: "The terms that govern your use of TrueTick Minecraft hosting.",
    url: "/terms",
    type: "website",
  }),
};

// Honest-tone legal copy: no promises the platform doesn't keep (no fake uptime
// SLA), and the billing/enforcement described here mirrors what the code does.
export default function Terms() {
  return (
    <main className="wrap doc-wrap">
      <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
        <Link href="/">← TrueTick</Link> · Last updated: June 16, 2026
      </p>
      <h1 className="section-title" style={{ margin: "8px 0 24px" }}>Terms of Service</h1>
      <TermsChangeNotice section="section 5" newText={NEW_TERMS_IDLE_REMOVAL} />
      <div className="blog-prose">
        <p>
          These terms govern your use of TrueTick (&quot;we&quot;, &quot;us&quot;), a Minecraft
          server hosting service available at truetick.gg. By creating an account you agree to
          them. If you don&apos;t agree, don&apos;t use the service.
        </p>

        <h2>1. Your account</h2>
        <p>
          You need an account with a working email address. Keep your password to yourself —
          everything done from your account is on you. You must be at least 13 years old, or the
          minimum age of digital consent in your country, whichever is higher.
        </p>

        <h2>2. The service</h2>
        <p>
          TrueTick runs Minecraft servers on a prepaid wallet. Two plans exist: metered (you pay
          per gigabyte-hour while your server is actually running; sleeping servers cost nothing)
          and flat (a fixed daily charge while the server exists and runs that day). Servers
          scale to zero when empty and wake when a player joins.
        </p>
        <p>
          We don&apos;t oversell hardware. That cuts both ways: when a node is at
          capacity, creating or starting a server may be refused rather than silently degrading
          everyone else&apos;s performance. Live TPS/MSPT metrics are shown as measured — when we
          have no data, we show nothing rather than an invented number.
        </p>
        <p>
          We aim for high availability but do not promise a specific uptime percentage. Current
          and historical service state is published on our <Link href="/status">status page</Link>.
        </p>

        <h2>3. Payments</h2>
        <p>
          Payments are processed by Paddle, our merchant of record — Paddle is the seller for the
          transaction, handles payment data and issues invoices. Prices are in USD. Wallet credit
          is a prepayment for hosting, not a deposit: it earns no interest and isn&apos;t
          transferable between accounts. Refunds are covered by the{" "}
          <Link href="/refunds">refund policy</Link>. When your balance reaches zero, running
          servers are stopped; your data stays on disk per section 5.
        </p>

        <h2>4. Acceptable use</h2>
        <p>You may not use TrueTick to:</p>
        <ul>
          <li>host or distribute illegal content, malware, or content you have no rights to;</li>
          <li>attack other systems (DDoS, scanning, credential stuffing) or abuse other players;</li>
          <li>mine cryptocurrency or run workloads unrelated to Minecraft;</li>
          <li>evade resource limits, disk quotas, or per-account caps.</li>
        </ul>
        <p>
          We may suspend or stop servers that break these rules. We&apos;d rather talk first —
          good-faith mistakes get a message, not an instant ban.
        </p>

        <h2>5. Your content and backups</h2>
        <p>
          Your worlds, configs and uploads are yours. We store and process them only to run your
          servers. Daily snapshot backups are made on a best-effort basis with limited retention —
          for anything you can&apos;t afford to lose, download your own copies. Deleting a server
          deletes its data and backups from our systems.
        </p>

        <h2>6. Termination</h2>
        {/* Known gap, held on purpose (2026-09-23): "unused wallet credit" is
            wider than /refunds §1 (2026-08-28), which refunds only credit that
            was paid for. Narrowing it changes the Terms, and §8 promises that a
            material change is announced at least 14 days before it takes effect —
            whether this one is material is the founder's call. The aligned text
            is in commit 49dadc54; don't apply it without that decision. */}
        <p>
          You can delete your servers and stop using the service at any time. We may suspend or
          terminate accounts that violate section 4 or attempt to defraud the service. On
          termination we&apos;ll refund unused wallet credit unless the account was used for fraud
          or illegal activity.
        </p>

        <h2>7. Disclaimers and liability</h2>
        <p>
          The service is provided &quot;as is&quot;. To the maximum extent permitted by law, our
          total liability for any claim is limited to the amount you paid us in the three months
          before the claim arose. We are not liable for lost worlds you didn&apos;t back up,
          third-party mods or plugins, or downtime of upstream providers.
        </p>

        <h2>8. Changes</h2>
        <p>
          We may update these terms. Material changes are announced on this page (and by email
          once transactional email is enabled) at least 14 days before they take effect.
          Continuing to use the service after that means you accept the new terms.
        </p>

        <h2>9. Contact and governing law</h2>
        <p>
          TrueTick is operated by a sole proprietor (ФОП) registered in Ukraine.
          Questions: <a href="mailto:support@truetick.gg">support@truetick.gg</a> or our community
          Discord. These terms are governed by the laws of Ukraine, without affecting mandatory
          consumer protections of the country you live in.
        </p>
        <p>
          Minecraft is a trademark of Mojang Synergies AB. TrueTick is not affiliated with Mojang
          or Microsoft.
        </p>
      </div>
    </main>
  );
}
