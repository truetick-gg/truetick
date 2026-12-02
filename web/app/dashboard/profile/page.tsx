import { requireSession } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { getDiscordLinkStatus, listServers, getWallet, getReferralInfo, listAppTokens, ApiError } from "@/lib/api";
import { DISCORD_INVITE, DISCORD_BOT_INVITE } from "@/lib/links";
import { ProfileRail } from "@/components/profile/ProfileRail";
import { accountPlans } from "@/lib/plan";

export const metadata = { title: "Profile" };

export default async function ProfilePage() {
  const s = await requireSession();

  // Parallel fetches — all best-effort: hiccups degrade gracefully (defaults below).
  const [discordOutcome, servers, walletOutcome, referral, appTokens] = await Promise.all([
    // GetDiscordLinkStatus is member-gated (requireMemberOf(..., "member")) —
    // a "limited" member (ADR-0077) is refused every time. Mirrors the
    // getWallet classification right below: a confirmed 403 is a real "you
    // may not see this" fact, but any other failure (timeout, deploy blip)
    // tells us nothing about linked-ness at all. Collapsing every failure
    // into `{linked: false}` — the old code — told a denied caller their
    // Discord was NOT linked, which may be false (rule 5: never state a
    // cause, or a state, we haven't established).
    getDiscordLinkStatus(callerOf(s)).then(
      (d): { linked: boolean | null; discordDenied: boolean } => ({ linked: d.linked, discordDenied: false }),
      (e): { linked: boolean | null; discordDenied: boolean } => ({
        linked: null,
        discordDenied: e instanceof ApiError && e.status === 403,
      }),
    ),
    listServers(callerOf(s)).catch(() => []),
    // Owner-only RPC — a member's fetch correctly 403s instead of the old
    // fail-open bypass. But the .catch() this used to be must NOT collapse
    // every failure into "denied": a 403 IS a confirmed denial, while a 408
    // timeout or a connection refusal during a deploy tells us nothing about
    // permission at all. An owner who hits one of those must never be told,
    // in their own delete-account dialog, that they may not see their own
    // refundable balance — rule 5, never state a cause we haven't established.
    getWallet(callerOf(s)).then(
      (w): { balanceMicros: number | null; balanceDenied: boolean } => ({ balanceMicros: w.balanceMicros, balanceDenied: false }),
      (e): { balanceMicros: number | null; balanceDenied: boolean } => ({
        balanceMicros: null,
        balanceDenied: e instanceof ApiError && e.status === 403,
      }),
    ),
    getReferralInfo(callerOf(s)).catch(() => ({ code: "", invitedCount: 0, earnedMicros: 0 })),
    // null (not []) on failure — ConnectedApps distinguishes "couldn't load"
    // from a real, honest "no apps signed in" empty state (rule 5/6).
    listAppTokens(callerOf(s)).catch(() => null),
  ]);

  return (
    <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60 }}>
      <h1 className="section-title" style={{ margin: "0 0 24px" }}>Profile</h1>
      <ProfileRail
        email={s.email}
        accountId={s.accountId}
        role={s.role}
        emailVerified={s.emailVerified}
        serverCount={servers.length}
        balanceMicros={walletOutcome.balanceMicros}
        balanceDenied={walletOutcome.balanceDenied}
        discordLinked={discordOutcome.linked}
        discordDenied={discordOutcome.discordDenied}
        discordInvite={DISCORD_INVITE}
        botInvite={DISCORD_BOT_INVITE}
        referralCode={referral.code}
        referralInvitedCount={referral.invitedCount}
        referralEarnedMicros={referral.earnedMicros}
        appTokens={appTokens}
        // How THIS account's plans bill (Billing pane). A failed server read
        // lands here as [] → the plan-neutral rules, same as no servers.
        plans={accountPlans(servers)}
      />
    </main>
  );
}
