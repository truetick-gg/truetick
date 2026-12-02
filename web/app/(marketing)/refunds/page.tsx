import type { Metadata } from "next";
import Link from "next/link";
import { og } from "@/lib/og";

export const metadata: Metadata = {
  title: "Refund Policy",
  // Fix round 2, Task 10 review: this description surfaces verbatim in
  // Google results and link previews, so it carries the same scoping as the
  // page body — "unused credit" alone overclaimed for credit nobody paid for.
  description: "Unused credit you paid for is refundable; credit awarded by programs like Earn isn't. Here's exactly how it works.",
  alternates: { canonical: "/refunds" },
  openGraph: og({
    title: "TrueTick — Refund Policy",
    description: "Unused credit you paid for is refundable; credit awarded by programs like Earn isn't. Here's exactly how it works.",
    url: "/refunds",
    type: "website",
  }),
};

export default function Refunds() {
  return (
    <main className="wrap doc-wrap">
      <p className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
        <Link href="/">← TrueTick</Link> · Last updated: August 28, 2026
      </p>
      <h1 className="section-title" style={{ margin: "8px 0 24px" }}>Refund Policy</h1>
      <div className="blog-prose">
        <p>
          {/* The lead carries the scoping, not just section 1 below: most people read
              the bold summary and stop, and an unscoped "credit you haven't spent is
              refundable" contradicted what /earn tells a submitter about the same
              wallet balance. The metadata description was narrowed for exactly this
              reason — the lead is the more-read surface of the two. */}
          TrueTick is prepaid: you top up a wallet, your servers draw it down. That makes refunds
          simple — <strong>credit you paid for and haven&apos;t spent is refundable; usage
          you&apos;ve already consumed is not; and credit that reached your wallet without a
          payment was never a purchase to refund.</strong>
        </p>

        <h2>1. Unused credit</h2>
        <p>
          Ask within 14 days of a top-up and we&apos;ll refund it in full if none of it was spent,
          or the unspent remainder if some was. After 14 days, unused credit is still refundable
          on request when you close your account — we keep your money for hosting, not for
          breakage.
        </p>
        <p>
          {/* Fix round 1, Task 10 review: CreditWallet backs a Paddle top-up,
              a signup bonus, a redeemed promo code, and an approved
              contribution alike, differing only by ledger kind — without
              this scoping sentence, this page and /earn told a submitter two
              opposite things about the same wallet balance.
              Fix round 2: generalized past naming only the Earn program
              (naming one source and staying silent on signup/promo credit
              invited reading "so the rest refunds"), and added the
              mixed-balance rule a closing account needs. */}
          This section is about credit you paid for. Credit that reached your wallet without a
          payment — a signup bonus, a redeemed promo code, or an approved{" "}
          <Link href="/earn">Earn program</Link> contribution, for example — was never purchased,
          so there is nothing to refund it against: it is not withdrawable and does not convert
          into a refund, only into hosting usage on this platform. If your wallet mixes both
          kinds, a refund is capped at what you actually paid us — never more.
        </p>

        <h2>2. Consumed usage</h2>
        <p>
          Time your servers actually ran (metered gigabyte-hours or flat daily charges) is not
          refundable — the hardware was reserved for you and nobody else, that&apos;s the
          no-overselling deal.
        </p>

        <h2>3. How to request</h2>
        <p>
          Email <a href="mailto:support@truetick.gg">support@truetick.gg</a> from your account
          address (or ping us on Discord) with the top-up you want refunded. Refunds are
          processed by Paddle, our merchant of record, back to the original payment method —
          typically within 3–10 business days depending on your bank.
        </p>

        <h2>4. The fine print</h2>
        <ul>
          <li>
            Statutory consumer rights (EU/UK and elsewhere) are not limited by this policy.
          </li>
          <li>
            Accounts terminated for fraud or illegal use (see the{" "}
            <Link href="/terms">terms</Link>) may have refunds withheld where the law allows.
          </li>
          <li>Chargebacks filed instead of a refund request may lead to account suspension while we sort it out — please just ask first.</li>
        </ul>
      </div>
    </main>
  );
}
