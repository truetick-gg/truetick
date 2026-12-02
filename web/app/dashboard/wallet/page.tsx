import { notFound } from "next/navigation";
import { requireSession, forceLogout } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import {
  getWallet, listLedger, getReferralInfo, getAutoTopUp, getSpendForecast, getFreeUsage, getSpendCap, getAccountLimits, listServers, ApiError,
  type Wallet, type LedgerEntry, type ReferralInfo, type AutoTopUpSettings, type FreeUsage, type SpendCap, type AccountLimits, type Server,
} from "@/lib/api";
import { microsToUsd } from "@/lib/money";
import { accountPlans, walletBillingNote, walletEmptyBody } from "@/lib/plan";
import { shouldShowEmpty, isLowBalance, forecastDaysLeft, forecastLine, freeHoursLine } from "@/lib/walletUtils";
import { LedgerTable } from "@/components/LedgerTable";
import { PaddleCheckout } from "@/components/PaddleCheckout";
import { DevTopUpButtons } from "@/components/WalletTopUp";
import { isPaddleConfigured } from "@/lib/paddle";
import { LivePoller } from "@/components/LivePoller";
import { Card, Empty, RunBanner, SectionCard } from "@/components/ui";
import { IconCoin } from "@/components/icons/pixel";
import { PromoForm } from "@/components/PromoForm";
import { InviteFriend } from "@/components/dashboard/InviteFriend";
import AutoTopUpCard from "@/components/dashboard/AutoTopUpCard";
import SpendCapCard from "@/components/dashboard/SpendCapCard";
import { EarnCreditsCard } from "@/components/earn/EarnCreditsCard";
import { UNPAID_CREDIT_ENDED, isComp } from "@/lib/pricing";
import { PartnerDiscountBanner } from "@/components/dashboard/PartnerDiscountBanner";
import { PAY_METHODS_SHORT, PAY_METHODS_LONG } from "@/lib/payment-methods";
import { ActiveAccountNotice } from "@/components/ActiveAccountNotice";
import { myAccounts } from "@/lib/myAccounts";

export const metadata = { title: "Wallet" };

export default async function WalletPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  // Plain requireSession() — NOT { revalidate: true }. Same reasoning as
  // /dashboard: this page renders under LivePoller (every 10s, every open
  // tab, forever), and a tick whose session probe can't be read would fail
  // the render (SessionCheckUnavailable), so it must not run on a per-tick
  // timer here. The stale-cookie check below stays as
  // a cheap first pass for the common case; getWallet/listLedger (both
  // owner-only) are the source of truth and are handled below by their
  // ACTUAL error, not by re-deriving it from a fresh getUserSecurity call.
  const s = await requireSession();
  if (s.memberRole !== "owner") notFound();

  const sp = await searchParams;
  const topupRaw = sp.topup;
  const prefillUsd = typeof topupRaw === "string" && /^\d+$/.test(topupRaw) ? Number(topupRaw) : undefined;

  let wallet: Wallet;
  let ledger: LedgerEntry[];
  let referral: ReferralInfo;
  let autoTopUp: AutoTopUpSettings | null;
  let forecast: { weeklyBurnMicros: number; activeDays: number } | null;
  let freeUsage: FreeUsage | null;
  let spendCap: SpendCap | null;
  let limits: AccountLimits | null;
  // The account's servers, only to say how ITS plans bill (walletBillingNote).
  // A failed read degrades to the plan-neutral rules and is never read as a
  // membership signal — getWallet/listLedger below stay the source of truth.
  let servers: Server[] | null;
  try {
    [wallet, ledger, referral, autoTopUp, forecast, freeUsage, spendCap, limits, servers] = await Promise.all([
      getWallet(callerOf(s)),
      listLedger(callerOf(s)),
      getReferralInfo(callerOf(s)).catch(() => ({ code: "", invitedCount: 0, earnedMicros: 0 })),
      getAutoTopUp(callerOf(s)).catch(() => null),
      getSpendForecast(callerOf(s)).catch(() => null),
      getFreeUsage(callerOf(s)).catch(() => null),
      getSpendCap(callerOf(s)).catch(() => null),
      getAccountLimits(callerOf(s)).catch(() => null),
      listServers(callerOf(s)).catch(() => null),
    ]);
  } catch (e) {
    // getWallet/listLedger both gate at requireMemberOf(..., "owner"):
    //   403 = a real member, just not (or no longer) an owner — the SAME
    //         verdict the stale-cookie check above already expresses for a
    //         member; a demoted owner reaches this via the fresh RPC result
    //         instead of a re-read cookie.
    //   404 = not a member of the account at all — removed entirely.
    // Anything else (timeout, 500, network blip) must NOT be read as either
    // — rethrow and let it surface normally, same as before this page ever
    // tried to distinguish membership state at all.
    if (e instanceof ApiError && e.status === 403) notFound();
    if (e instanceof ApiError && e.status === 404) return forceLogout();
    throw e;
  }

  const paddleConfigured = isPaddleConfigured();
  const showEmpty = shouldShowEmpty(wallet.balanceMicros, ledger.length);
  // A comped account is not stopped at $0, so "top up to keep running" would be false.
  const lowBalance = !showEmpty && isLowBalance(wallet.balanceMicros) && !isComp(limits?.discountBps);
  const forecastDays = forecast
    ? forecastDaysLeft(wallet.balanceMicros, forecast.weeklyBurnMicros, forecast.activeDays)
    : null;
  const forecastText = forecastLine(wallet.balanceMicros, forecast);
  // Free-hours tile: shown when the account owns a free-plan server (the
  // server list read above) or has used free hours this UTC calendar month
  // (usedSeconds > 0). The grant is the account's, so hours used by a server
  // since deleted or switched to a paid plan still count against it. If the
  // server list couldn't be read (servers === null), only the usage signal is
  // left: a free server that hasn't run this month then shows no tile — a
  // false negative, never a false claim.
  const ownsFreeServer = !!servers?.some((sv) => sv.plan === "free");
  const showFreeTile = !!freeUsage && (freeUsage.usedSeconds > 0 || ownsFreeServer);
  const freeTileText = freeUsage ? freeHoursLine(freeUsage.usedSeconds, freeUsage.grantSeconds) : "";

  // Top-up controls — shared between empty state and normal view
  const topUpControls = paddleConfigured ? (
    <PaddleCheckout email={s.email} prefillUsd={prefillUsd} />
  ) : (
    <DevTopUpButtons />
  );

  // How the account's own plans draw from the wallet. This used to describe
  // metered billing to every owner — wrong for flat (billed per UTC day it
  // runs) and free (never touches the wallet) — and to say spending happens
  // only when players are on, while the meter bills awake minutes, players or
  // not.
  const plans = servers ? accountPlans(servers) : null;
  const billingNote = walletBillingNote(plans);

  // One line about how money gets in, kept WITH the top-up controls it
  // describes — it used to float between the promo form and the invite card,
  // where it read as a caveat about promo codes.
  const topUpNote = paddleConfigured
    ? `${PAY_METHODS_LONG} ${billingNote}`
    : "Dev environment: Paddle not configured. Top-ups are credited instantly for testing.";

  const accounts = await myAccounts(s.accountId, s.userId).catch(() => []);
  return (
    <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60, maxWidth: 720 }}>
      <ActiveAccountNotice accounts={accounts} activeAccountId={s.accountId} lead="This is the wallet of" />
      <h1 className="section-title" style={{ marginBottom: 24 }}>Wallet</h1>

      {/* Every block on the same .block surface, spaced by the stack — "Promo
          code" and "Ledger" used to sit bare on the body grid between cards. */}
      <div className="section-stack">
        {limits && <PartnerDiscountBanner discountBps={limits.discountBps} discountUntil={limits.discountUntil} />}

        {showFreeTile && (
          <Card style={{ padding: 20, display: "flex", alignItems: "center", gap: 12 }}>
            <IconCoin size={16} />
            <div>
              <div className="mono fs-2xs"
                style={{ letterSpacing: ".1em", textTransform: "uppercase", color: "var(--text-mute)" }}>
                Free hours
              </div>
              <div className="mono fs-md" style={{ color: "var(--text)", marginTop: 2 }}>
                {freeTileText}
              </div>
            </div>
          </Card>
        )}

        {showEmpty ? (
          <>
            <div>
              <Empty
                title="Your wallet is empty"
                body={walletEmptyBody(plans, PAY_METHODS_SHORT)}
                actions={topUpControls}
              />
              <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 12, textAlign: "center" }}>
                {paddleConfigured ? `${PAY_METHODS_LONG} No transactions yet.` : topUpNote}
              </p>
            </div>
            <SectionCard title="Promo code">
              <PromoForm />
            </SectionCard>
          </>
        ) : (
          <>
            {lowBalance && (
              <RunBanner tone="warn">
                Low balance. Top up to keep your servers running when funds run out.
              </RunBanner>
            )}

            <Card glow style={{ padding: 24, display: "flex", alignItems: "center", gap: 24, flexWrap: "wrap" }}>
              <div>
                <div className="mono fs-2xs"
                  style={{ letterSpacing: ".12em", textTransform: "uppercase", color: "var(--text-mute)" }}>
                  Balance
                </div>
                <div
                  className="h-display"
                  style={{ fontSize: "clamp(40px, 6vw, 56px)", color: "var(--grass-bright)", marginTop: 4, lineHeight: 1 }}
                >
                  {microsToUsd(wallet.balanceMicros)}
                </div>
                {forecastDays != null ? (
                  <p className="mono fs-xs" style={{ color: "var(--text-dim)", marginTop: 6 }}>
                    {forecastText}
                  </p>
                ) : (
                  <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 6 }}>
                    {forecastText}
                  </p>
                )}
              </div>
              <div style={{ marginLeft: "auto" }}>
                {topUpControls}
              </div>
              <p className="mono fs-xs" style={{ flexBasis: "100%", color: "var(--text-mute)", margin: 0 }}>
                {topUpNote}
              </p>
            </Card>

            {autoTopUp && (
              <Card style={{ padding: 24 }}>
                <AutoTopUpCard
                  enabled={autoTopUp.enabled}
                  thresholdUsd={autoTopUp.thresholdMicros / 1_000_000}
                  amountUsd={autoTopUp.amountMicros / 1_000_000}
                  capUsd={autoTopUp.monthlyCapMicros / 1_000_000}
                />
              </Card>
            )}

            {spendCap && (
              <Card style={{ padding: 24 }}>
                <SpendCapCard capMicros={spendCap.capMicros} monthSpendMicros={spendCap.monthSpendMicros} />
              </Card>
            )}

            <SectionCard title="Promo code">
              <PromoForm />
            </SectionCard>
          </>
        )}

        {referral.code && !UNPAID_CREDIT_ENDED && (
          <Card style={{ padding: 24 }}>
            <InviteFriend
              code={referral.code}
              invitedCount={referral.invitedCount}
              earnedMicros={referral.earnedMicros}
            />
          </Card>
        )}

        {UNPAID_CREDIT_ENDED ? null : <EarnCreditsCard />}

        {!showEmpty && (
          <SectionCard title="Ledger">
            <LedgerTable entries={ledger} />
          </SectionCard>
        )}
      </div>

      <LivePoller intervalMs={10000} />
    </main>
  );
}
