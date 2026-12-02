"use client";

import Link from "next/link";
import { useState } from "react";
import {
  RailLayout,
  Rail,
  RailItem,
  RailSep,
  Identity,
  KV,
  KVRow,
  Card,
  Button,
  Chip,
  useConfirm,
} from "@/components/ui";
import { ChangePasswordForm } from "@/components/ChangePasswordForm";
import { ChangeEmailForm } from "@/components/ChangeEmailForm";
import { DiscordLink } from "@/components/DiscordLink";
import { ConnectedApps } from "@/components/profile/ConnectedApps";
import { InviteFriend } from "@/components/dashboard/InviteFriend";
import { microsToUsd } from "@/lib/money";
import { truncateAccountId } from "@/lib/accountId";
import { PAY_METHODS_SHORT } from "@/lib/payment-methods";
import { walletBillingNote, type Plan } from "@/lib/plan";
import type { AppTokenInfo } from "@/lib/api";
import { changePasswordAction, requestEmailChangeAction } from "@/app/actions";
import {
  IconUsers,
  IconReload,
  IconZap,
  IconCoin,
  IconAlert,
} from "@/components/icons";

// Re-exported for convenience; logic lives in @/lib/accountId (pure, no server-only deps).
export { truncateAccountId } from "@/lib/accountId";

type Section = "account" | "security" | "integrations" | "billing" | "danger";

export interface ProfileRailProps {
  email: string;
  accountId: string;
  role: string;
  emailVerified: boolean;
  serverCount: number;
  // null when the wallet couldn't be read — never an invented 0, which the
  // panes below would print as a literal "$0.00".
  balanceMicros: number | null;
  // Distinguishes WHY balanceMicros is null. true only for a CONFIRMED 403
  // (GetWallet is owner-only, this caller isn't the owner) — false for
  // everything else (timeout, network blip, deploy hiccup), so an owner who
  // hit a transient failure is never told they lack a permission they
  // actually have (rule 5: never state a cause we haven't established).
  // Meaningless when balanceMicros is non-null.
  balanceDenied: boolean;
  // null when GetDiscordLinkStatus couldn't be read — never an invented
  // `false`, which the pane below would print as a literal "Not linked".
  discordLinked: boolean | null;
  // Distinguishes WHY discordLinked is null. true only for a CONFIRMED 403
  // (GetDiscordLinkStatus is member-gated; a "limited" member, ADR-0077, is
  // refused) — false for everything else (timeout, network blip), so a
  // denied caller is never told outright their Discord is unlinked, and an
  // owner/member who hit a transient failure is never told they lack a
  // permission they actually have. Meaningless when discordLinked is
  // non-null.
  discordDenied: boolean;
  discordInvite: string;
  botInvite: string;
  referralCode: string;
  referralInvitedCount: number;
  referralEarnedMicros: number;
  // null when GetAppTokens couldn't be read — never an invented [], which the
  // pane below would print as a false "No apps are signed in" (rule 5/6).
  appTokens: AppTokenInfo[] | null;
  // The account's plans (lib/plan accountPlans), so Billing says how THEIR
  // servers draw from the wallet. Omitted, null or empty (no servers, or the
  // list couldn't be read) → both paid plans' rules, no claim about the
  // account — walletBillingNote's own fallback, the one the wallet page uses.
  plans?: Plan[] | null;
}

// ─── Account pane ────────────────────────────────────────────────────────────

function AccountPane({ email, accountId, role, emailVerified, serverCount }: {
  email: string;
  accountId: string;
  role: string;
  emailVerified: boolean;
  serverCount: number;
}) {
  const initial = email[0]?.toUpperCase() ?? "?";
  return (
    <div>
      {/* Identity renders its own .idhead wrapper */}
      <div style={{ paddingBottom: 22, borderBottom: "1px solid var(--line-soft)", marginBottom: 24 }}>
        <Identity
          initial={initial}
          email={email}
          chips={
            <>
              {emailVerified && <Chip dot="good">Verified</Chip>}
              {!emailVerified && <Chip dot="warn">Unverified</Chip>}
              <Chip>role · {role || "user"}</Chip>
            </>
          }
        />
      </div>
      <div className="divlabel">Account details</div>
      <KV>
        <KVRow k="Email" v={email} copy />
        <KVRow k="Account ID" v={truncateAccountId(accountId)} copy copyValue={accountId} />
        <KVRow k="Servers" v={String(serverCount)} />
      </KV>
      <p className="mono" style={{ fontSize: 12.5, color: "var(--text-mute)", marginTop: 20, maxWidth: 540 }}>
        Your email is your login and where we send account notices.
        The account ID helps support find you quickly. The copy button copies the full ID.
      </p>
    </div>
  );
}

// ─── Security pane ───────────────────────────────────────────────────────────

function SecurityPane() {
  return (
    <div style={{ maxWidth: 460 }}>
      <div className="divlabel">Change password</div>
      <ChangePasswordForm action={changePasswordAction} />

      <div className="divlabel" style={{ marginTop: 32 }}>Change email</div>
      <ChangeEmailForm action={requestEmailChangeAction} />
      <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 10, maxWidth: "52ch" }}>
        We email a confirmation link to the new address. Nothing changes until you click it,
        and clicking it signs out your browser sessions, the same as a password change. Connected apps
        stay signed in until you revoke them under Integrations → Connected apps.
      </p>

      <div className="divlabel" style={{ marginTop: 32 }}>Sessions</div>
      <p className="mono fs-sm" style={{ color: "var(--text-dim)", margin: "0 0 14px", maxWidth: "52ch" }}>
        Browser sessions are tied to your password. Changing your password above signs out all
        other browser sessions immediately: their cookies are rejected on the next request.
      </p>
      <p className="mono fs-xs" style={{ color: "var(--text-mute)", maxWidth: "52ch" }}>
        No per-session revoke endpoint exists yet. To sign out everywhere in the browser, use
        &ldquo;Change password&rdquo; above. It does not touch connected apps (ADR-0084). Those
        keep working until you revoke them individually under Integrations → Connected apps.
      </p>
    </div>
  );
}

// ─── Integrations pane ───────────────────────────────────────────────────────

function IntegrationsPane({ linked, discordDenied, discordInvite, botInvite, appTokens }: {
  linked: boolean | null;
  discordDenied: boolean;
  discordInvite: string;
  botInvite: string;
  appTokens: AppTokenInfo[] | null;
}) {
  return (
    <div style={{ maxWidth: 540 }}>
      <div className="divlabel">Discord</div>
      <Card style={{ padding: 22 }}>
        <h3 className="card-h">
          <span className="ico-sq">
            <IconZap size={16} style={{ color: "var(--grass)" }} />
          </span>
          Discord
        </h3>
        <div className="card-sub">
          Run servers from Discord (status, start/stop, balance) and get DMs for wake/sleep alerts.
        </div>
        {linked === null ? (
          // Unknown, never asserted as "Not linked" — that would be a claim
          // about a state we didn't read (rule 5). A denied read also means
          // the link/unlink actions below would be refused too, so the form
          // is not offered rather than shown and left to fail.
          <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
            {discordDenied
              ? "Only the account owner and members can manage Discord linking."
              : "Discord status couldn't be loaded right now."}
          </p>
        ) : (
          <>
            {!linked && <Chip dot="bad" style={{ display: "inline-flex", marginBottom: 14 }}>Not linked</Chip>}
            {linked && <Chip dot="good" style={{ display: "inline-flex", marginBottom: 14 }}>Linked</Chip>}
            <DiscordLink linked={linked} discordInvite={discordInvite} botInvite={botInvite} />
          </>
        )}
      </Card>

      <div className="divlabel" style={{ marginTop: 32 }}>Connected apps</div>
      <ConnectedApps tokens={appTokens} />
    </div>
  );
}

// ─── Billing pane ────────────────────────────────────────────────────────────

function BillingPane({ balanceMicros, balanceDenied, referralCode, referralInvitedCount, referralEarnedMicros, plans }: {
  balanceMicros: number | null;
  balanceDenied: boolean;
  referralCode: string;
  referralInvitedCount: number;
  referralEarnedMicros: number;
  plans: Plan[] | null;
}) {
  return (
    <div style={{ maxWidth: 620 }}>
      <div className="divlabel">Wallet</div>
      <Card
        glow
        style={{
          padding: 22,
          display: "flex",
          alignItems: "center",
          gap: 20,
          flexWrap: "wrap",
        }}
      >
        <div>
          <div className="mono fs-2xs"
            style={{
              letterSpacing: ".12em",
              textTransform: "uppercase",
              color: "var(--text-mute)",
            }}>
            Balance
          </div>
          {balanceMicros === null ? (
            <div className="mono fs-md"
              style={{ color: "var(--text-mute)", lineHeight: 1.4, marginTop: 8, maxWidth: 240 }}>
              {balanceDenied ? "Only the account owner can see the balance" : "Balance couldn't be loaded right now"}
            </div>
          ) : (
            <div
              className="h-display"
              style={{ fontSize: 48, color: "var(--grass-bright)", lineHeight: 1, marginTop: 4 }}
            >
              {microsToUsd(balanceMicros)}
            </div>
          )}
        </div>
        <div style={{ marginLeft: "auto", display: "flex", gap: 8, flexWrap: "wrap" }}>
          <Link href="/dashboard/wallet">
            <Button variant="primary">
              <IconCoin size={15} /> Top up
            </Button>
          </Link>
          <Link href="/dashboard/wallet">
            <Button>View ledger</Button>
          </Link>
        </div>
      </Card>
      <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 14 }}>
        {/* Per plan, like the wallet page: this pane used to tell every
            account it pays metered, flat-only and Free-only included. */}
        {walletBillingNote(plans)} Top up by {PAY_METHODS_SHORT} via Paddle.
      </p>

      {referralCode && (
        <>
          <div className="divlabel" style={{ marginTop: 32 }}>Invite</div>
          <Card style={{ padding: 22 }}>
            <InviteFriend
              code={referralCode}
              invitedCount={referralInvitedCount}
              earnedMicros={referralEarnedMicros}
            />
          </Card>
        </>
      )}
    </div>
  );
}

// ─── Danger pane ─────────────────────────────────────────────────────────────

// Refund copy follows /refunds, not the wallet balance: only credit the owner
// PAID for and hasn't spent is refundable, back to the original payment method
// (§1, §3 — so PayPal payers too, not "your card"); credit that arrived without
// a payment (ledger kinds signup_credit, promo, referral_*, contribution_reward)
// "does not convert into a refund", and a mixed wallet's refund "is capped at
// what you actually paid us". The panel can't split the balance into those two
// kinds (no API field), so it never names a refund amount: it states the rule,
// shows the balance as the ceiling, and says plainly when there is nothing to
// refund.
const PAID_CREDIT_RULE =
  "Credit you paid for and haven't spent is refunded to your original payment method per the refund policy";
const UNPAID_CREDIT_RULE = "welcome, promo, referral and Earn credit isn't";

function DangerPane({ email, balanceMicros, balanceDenied }: { email: string; balanceMicros: number | null; balanceDenied: boolean }) {
  const confirm = useConfirm();

  async function handleDelete() {
    const ok = await confirm({
      tone: "danger",
      icon: <IconAlert size={16} />,
      title: "Delete account",
      body: "This permanently closes your TrueTick account and cannot be undone.",
      consequences: [
        "All servers and their world data are deleted",
        balanceMicros === null
          ? balanceDenied
            ? `${PAID_CREDIT_RULE}; ${UNPAID_CREDIT_RULE} (only the account owner can see the amount)`
            : `${PAID_CREDIT_RULE}; ${UNPAID_CREDIT_RULE} (the balance couldn't be loaded right now)`
          : balanceMicros > 0
            ? `${PAID_CREDIT_RULE}, up to your ${microsToUsd(balanceMicros)} balance; ${UNPAID_CREDIT_RULE}`
            : `Your balance is ${microsToUsd(balanceMicros)}, so there is no unused credit to refund`,
        "This cannot be undone",
      ],
      requireText: email,
      confirmLabel: "Delete everything",
      busyLabel: "Opening request…",
      // No delete API exists — confirmed intent opens a pre-filled support email.
      run: async () => {
        window.location.href = `mailto:support@truetick.gg?subject=${encodeURIComponent(`Account deletion request: ${email}`)}&body=${encodeURIComponent(`Please delete my TrueTick account.\n\nEmail: ${email}\n\nI understand this is permanent and my worlds will be removed. Unused credit I paid for should be refunded per the refund policy.`)}`;
      },
    });
    void ok; // result is unused — run() redirected on confirm
  }

  return (
    <div style={{ maxWidth: 620 }}>
      <div className="divlabel">Danger</div>
      <div className="danger">
        <h3>
          <span className="ico-sq danger">
            <IconAlert size={16} />
          </span>
          Delete account
        </h3>
        <p className="fs-md" style={{ color: "var(--text-dim)", margin: "0 0 16px", maxWidth: "56ch" }}>
          Closing your account permanently deletes all servers and their worlds. Credit you paid for
          and haven&apos;t spent is refunded to your original payment method per the{" "}
          <Link href="/refunds" style={{ color: "var(--grass-bright)" }}>refund policy</Link>;{" "}
          {UNPAID_CREDIT_RULE}.{" "}
          {balanceMicros === null
            ? balanceDenied
              ? "(Only the account owner can see the amount.)"
              : "(The balance couldn't be loaded right now.)"
            : balanceMicros > 0
              ? `Your balance is ${microsToUsd(balanceMicros)}. A refund is capped at the part you paid for.`
              : `Your balance is ${microsToUsd(balanceMicros)}, so there's nothing to refund.`}{" "}
          This can&apos;t be undone.
        </p>
        <div style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
          <Button variant="danger" onClick={handleDelete}>
            Delete account…
          </Button>
          {/* A backup, not "worlds": the panel downloads backup archives
              (Backups section); a world folder has no download action. */}
          <span className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
            Prefer a copy first? Download a backup of each server.
          </span>
        </div>
      </div>
    </div>
  );
}

// ─── Root rail component (default export) ────────────────────────────────────

export function ProfileRail({
  email,
  accountId,
  role,
  emailVerified,
  serverCount,
  balanceMicros,
  balanceDenied,
  discordLinked,
  discordDenied,
  discordInvite,
  botInvite,
  referralCode,
  referralInvitedCount,
  referralEarnedMicros,
  appTokens,
  plans = null,
}: ProfileRailProps) {
  const [section, setSection] = useState<Section>("account");

  return (
    <RailLayout>
      <Rail>
        <RailItem
          active={section === "account"}
          icon={<IconUsers size={16} />}
          onClick={() => setSection("account")}
        >
          Account
        </RailItem>
        <RailItem
          active={section === "security"}
          icon={<IconReload size={16} />}
          onClick={() => setSection("security")}
        >
          Security
        </RailItem>
        <RailItem
          active={section === "integrations"}
          icon={<IconZap size={16} />}
          onClick={() => setSection("integrations")}
        >
          Integrations
        </RailItem>
        <RailItem
          active={section === "billing"}
          icon={<IconCoin size={16} />}
          onClick={() => setSection("billing")}
        >
          Billing
        </RailItem>
        <RailSep />
        <RailItem
          active={section === "danger"}
          danger
          icon={<IconAlert size={16} />}
          onClick={() => setSection("danger")}
        >
          Danger
        </RailItem>
      </Rail>

      <div className="rail-pane">
        {section === "account" && (
          <AccountPane
            email={email}
            accountId={accountId}
            role={role}
            emailVerified={emailVerified}
            serverCount={serverCount}
          />
        )}
        {section === "security" && <SecurityPane />}
        {section === "integrations" && (
          <IntegrationsPane
            linked={discordLinked}
            discordDenied={discordDenied}
            discordInvite={discordInvite}
            botInvite={botInvite}
            appTokens={appTokens}
          />
        )}
        {section === "billing" && (
          <BillingPane
            balanceMicros={balanceMicros}
            balanceDenied={balanceDenied}
            referralCode={referralCode}
            referralInvitedCount={referralInvitedCount}
            referralEarnedMicros={referralEarnedMicros}
            plans={plans}
          />
        )}
        {section === "danger" && <DangerPane email={email} balanceMicros={balanceMicros} balanceDenied={balanceDenied} />}
      </div>
    </RailLayout>
  );
}
