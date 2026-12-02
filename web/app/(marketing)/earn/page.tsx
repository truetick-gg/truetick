import { EarnEnded } from "@/components/earn/EarnEnded";
import { UNPAID_CREDIT_ENDED } from "@/lib/pricing";
import type { Metadata } from "next";
import Link from "next/link";
import { og } from "@/lib/og";
import { CopyChip } from "@/components/ui";
import { DISCLOSURE_TEXT } from "@/lib/earnUtils";
import { IconCoin, IconCheck } from "@/components/icons";
import {
  EARN_POST_USD,
  EARN_VIDEO_USD,
  EARN_MODPACK_USD,
  EARN_ACCOUNT_CAP_USD,
  EARN_PROGRAM_CAP_USD,
  EARN_MONTHLY_SUBMISSIONS_DEFAULT,
} from "@/lib/pricing";

// The rate/cap numbers rendered below come from lib/pricing.ts, which mirrors
// cmd/controlplane/config.go's defaults and carries the update-together
// reminder for whoever next changes a rate there.

export const metadata: Metadata = {
  title: "Earn hosting credit for content",
  description:
    `Post, video or modpack about running a server here? Approved submissions ` +
    `credit your wallet — $${EARN_POST_USD}/$${EARN_VIDEO_USD}/$${EARN_MODPACK_USD} by kind, capped at ` +
    `$${EARN_ACCOUNT_CAP_USD}/month per account.`,
  alternates: { canonical: "/earn" },
  openGraph: og({
    title: "Earn hosting credit — TrueTick",
    description: "Post, video, or modpack about running a server here. Approved submissions credit your wallet toward hosting.",
    url: "/earn",
    type: "website",
  }),
};

/**
 * /earn — public, pre-signup rules page for the contribution program.
 *
 * No session, no API call: everyone who lands here is, by definition, not
 * necessarily a customer yet. The live, account-scoped version of this
 * (real enabled kinds, real cap headroom, the submit form) is
 * /dashboard/earn, gated behind requireSession — see that page and
 * lib/earnUtils.ts for the -1-sentinel handling this static page doesn't
 * need (there is no "your account" here, just the program's own rules).
 *
 * Copy here is guarded by earnCopyGuard (lib/earn-copy.ts, test/earn.test.ts):
 * it throws on a claim of unbounded duration, a claim that nothing here is
 * capped, or a promised review turnaround. Separately, by review rather than
 * by regex, this page also avoids invented participant or payout counts and
 * avoids describing ourselves with the epithet the guard's own module
 * comment uses for the program — show the caps and the refusal behavior
 * instead of a label for it.
 *
 * The hero badge deliberately does NOT claim a live "open" state (fix round
 * 1, Task 10 review): this page reads no data and has no public source for
 * program_paused (GetEarnStatus is account-scoped), so a green "open" dot
 * would be false exactly when the program cap is exhausted for the month or
 * an operator has paused it — both real, expected states, not edge cases.
 * The badge instead states the one thing that's always true: the program has
 * monthly caps.
 */
export default function EarnPage() {
  if (UNPAID_CREDIT_ENDED) return <EarnEnded />;
  return (
    <>
      <section className="hero">
        <div className="wrap">
          <span className="chip">
            <span className="dot dot-mute" />
            <span>Earn credits · capped monthly</span>
          </span>
          <h1 className="h-display">
            <span>Get paid in hosting credit for </span>
            <span style={{ color: "var(--grass-bright)" }}>real coverage</span>
            <span>.</span>
          </h1>
          <p className="lead">
            Write a post, record a video, or ship a modpack or plugin about running a server here.
            Submit the link from the panel and a person reviews it by hand. An approved submission
            credits your wallet — credit that pays for hosting on this platform, and nothing else.
          </p>
          <div className="hero-cta">
            <Link href="/signup" className="btn btn-primary btn-lg">Create an account</Link>
            <Link href="#rates" className="btn btn-lg">See what pays</Link>
          </div>
          <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 18 }}>
            Already have an account? Submit from the <Link href="/dashboard/earn">Earn tab</Link> in the panel.
          </p>
        </div>
      </section>

      {/* ============ WHAT PAYS ============ */}
      <section className="sec sec-alt" id="rates">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">What each kind pays</span>
            <h2 className="section-title">Three kinds of submission.</h2>
            <p className="section-sub">
              These are the current published rates, mirrored from the operator&rsquo;s config — an
              operator can change that config, so check the panel&rsquo;s Earn tab for the live rate
              before you submit anything.
            </p>
          </div>
          <div className="feat-grid">
            <div className="feat">
              <div className="ico" style={{ color: "var(--grass)" }}><IconCoin size={24} /></div>
              <h3>Written post — ${EARN_POST_USD}</h3>
              <p>A blog post, forum writeup, or Reddit post about running a server here.</p>
            </div>
            <div className="feat">
              <div className="ico" style={{ color: "var(--grass)" }}><IconCoin size={24} /></div>
              <h3>Video — ${EARN_VIDEO_USD}</h3>
              <p>A YouTube video, TikTok, or similar — a walkthrough, a review, a build log.</p>
            </div>
            <div className="feat">
              <div className="ico" style={{ color: "var(--grass)" }}><IconCoin size={24} /></div>
              <h3>Modpack or plugin — ${EARN_MODPACK_USD}</h3>
              <p>A modpack or plugin you publish on Modrinth or CurseForge, built for or tested on a server here.</p>
            </div>
          </div>
        </div>
      </section>

      {/* ============ CAPS ============ */}
      <section className="sec">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">The caps</span>
            <h2 className="section-title">Two ceilings, both real numbers.</h2>
            <p className="section-sub">
              A submission goes through only if its whole reward still fits at or under the cap
              that applies to it — not queued for partial credit, not accepted for a smaller
              amount. Right up against a cap, that can refuse a submission before the number
              below is reached.
            </p>
          </div>
          <div className="incl-grid">
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div>
                <b>${EARN_ACCOUNT_CAP_USD} per month, per account.</b>
                <span className="sub">
                  Counted at the moment you submit, from submissions that are pending or already
                  approved. With $45 already used this month, a ${EARN_MODPACK_USD} modpack
                  submission is refused even though $5 is still technically left — its reward has
                  to fit in what remains, whole. A rejection frees that headroom immediately, not
                  at the start of the next month: rejected submissions don&rsquo;t count toward the
                  cap at all.
                </span>
              </div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div>
                <b>${EARN_PROGRAM_CAP_USD} per month, across the whole program.</b>
                <span className="sub">
                  One shared ceiling across every account, same rule: a submission is accepted only
                  if its reward fits inside whatever&rsquo;s left of the program&rsquo;s cap for the
                  month. Once nothing large enough is left, submissions close for everyone — that
                  reopens as soon as a pending submission is rejected and frees space, or the next
                  month starts, whichever comes first.
                </span>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* ============ DISCLOSURE ============ */}
      <section className="sec sec-alt">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Disclosure</span>
            <h2 className="section-title">Say where the credit came from.</h2>
            <p className="section-sub">
              Hosting credit is compensation, so your post or video has to say so before you submit it
              — not after. Put this sentence in it, word for word:
            </p>
          </div>
          <CopyChip text={DISCLOSURE_TEXT} />
          <p className="section-sub" style={{ marginTop: 18, maxWidth: "70ch" }}>
            The submission form asks you to confirm that sentence is already in the content. Checking
            the box without it actually there is the fastest way to get a submission rejected on
            review.
          </p>
        </div>
      </section>

      {/* ============ THE RULES ============ */}
      <section className="sec">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">The rest of the rules</span>
            <h2 className="section-title">What review does and doesn&rsquo;t promise.</h2>
          </div>
          <div className="incl-grid">
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div>
                <b>Your account&rsquo;s email has to be verified first.</b>
                <span className="sub">
                  A submission from an account that hasn&rsquo;t confirmed its email is refused.
                  A fresh account starts unverified — check your inbox for the confirmation link
                  before you head to the Earn tab to submit.
                </span>
              </div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div>
                <b>Reward doesn&rsquo;t depend on tone.</b>
                <span className="sub">
                  A critical, warts-and-all review pays exactly the same as a glowing one, at the same
                  rate for its kind. We&rsquo;re paying for real coverage of running a server here, not
                  for praise.
                </span>
              </div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div>
                <b>Credit spends on hosting here, nothing else.</b>
                <span className="sub">
                  An approved submission adds wallet credit that pays your hosting bill on this
                  platform. It doesn&rsquo;t cash out, doesn&rsquo;t withdraw, and doesn&rsquo;t reverse
                  to a card.
                </span>
              </div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div>
                <b>A credited server gets no priority in capacity.</b>
                <span className="sub">
                  Running on earned credit doesn&rsquo;t reserve you a slot. If the capacity pool is
                  busy when your server tries to wake or start, it gets refused the same way any paying
                  server does.
                </span>
              </div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div>
                <b>A person reviews every submission by hand.</b>
                <span className="sub">
                  We don&rsquo;t publish a turnaround time for review — check your submission&rsquo;s
                  status in the panel.
                </span>
              </div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div>
                <b>A monthly submission limit applies.</b>
                <span className="sub">
                  {EARN_MONTHLY_SUBMISSIONS_DEFAULT} per account per calendar month (UTC) by current
                  default config. Every submission counts toward it, including ones later rejected —
                  the panel&rsquo;s Earn tab shows exactly how many you have left this month before
                  you submit.
                </span>
              </div>
            </div>
            <div className="incl-row">
              <span className="m"><IconCheck size={18} /></span>
              <div>
                <b>A link that&rsquo;s pending or already paid can&rsquo;t be submitted again.</b>
                <span className="sub">
                  Submit a link that&rsquo;s already pending review or already approved — by any
                  account, not just yours — and it&rsquo;s refused as a duplicate. A rejected link
                  is different: fix whatever got it rejected (missing disclosure is the usual
                  reason) and submit that same link again.
                </span>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* ============ CTA BAND ============ */}
      <section className="sec sec-alt" style={{ paddingTop: 42 }}>
        <div className="wrap">
          <div className="cta-band">
            <h2 className="h-display">Ready to submit?</h2>
            <p className="section-sub" style={{ margin: "14px auto 28px" }}>
              {/* The existing-account path (Earn tab, behind login) already has
                  its own link in the hero above — this band is for the
                  pre-signup audience the rest of the page was written for
                  (fix round 1, Task 10 review: a second "Go to the Earn tab"
                  button here just led that audience to a login wall). */}
              Create an account to get started — the Earn tab in the panel is where you pick a
              type and paste your link.
            </p>
            <div style={{ display: "flex", gap: 14, justifyContent: "center", flexWrap: "wrap" }}>
              <Link href="/signup" className="btn btn-primary btn-lg">Create an account</Link>
            </div>
          </div>
        </div>
      </section>
    </>
  );
}
