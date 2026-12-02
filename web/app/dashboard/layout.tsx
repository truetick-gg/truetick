import { Suspense, type ReactNode } from "react";
import { cookies } from "next/headers";
import { readSession, COOKIE, adminEntryHref } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { logout } from "@/app/actions";
import { VerifyBanner } from "@/components/VerifyBanner";
import { verifyBannerNeeded } from "@/lib/verifyBanner";
import { VerifiedCookieSync } from "@/components/VerifiedCookieSync";
import { VerifiedNotice } from "@/components/VerifiedNotice";
import { SuspendedBanner } from "@/components/SuspendedBanner";
import { BlockByteStrip } from "@/components/BlockByteStrip";
import { UNPAID_CREDIT_ENDED } from "@/lib/pricing";
import { DashboardNav } from "@/components/DashboardNav";
import { ConfirmRoot } from "@/components/ui/ConfirmRoot";
import { PromptRoot } from "@/components/ui/PromptRoot";
import { SupportWidget } from "@/components/SupportWidget";
import { GridTwinkle } from "@/components/GridTwinkle";
import { submitSupport } from "@/app/actions";

export default async function DashboardLayout({ children }: { children: ReactNode }) {
  // Gate the nav balance on a valid session. The API client uses the
  // server-side MCHOST_API_KEY, so getWallet() would succeed even on /login;
  // showing the balance to an unauthenticated viewer would leak it. Scope the
  // balance to the session's account.
  let balance = "";
  const s = readSession((await cookies()).get(COOKIE)?.value);
  let accts: { accountId: string; name: string; role: string; frozen: boolean }[] = [];
  const isOwner = s?.memberRole === "owner";
  // ADR-0077: the Earn RPCs (GetEarnStatus, ListContributions) gate at
  // requireMemberOf(..., "member"), which "limited" does not satisfy. The menu
  // entry is gated on the same predicate so the one role that cannot use the
  // page is not the one role offered a link to it.
  // The Earn program has ended (lib/pricing UNPAID_CREDIT_ENDED, 2026-11-05).
  const canEarn = (s?.memberRole === "owner" || s?.memberRole === "member") && !UNPAID_CREDIT_ENDED;
  if (s) {
    try {
      const { myAccounts } = await import("@/lib/myAccounts");
      // Wallet is owner-only billing UI — members don't see it, so skip the fetch.
      if (isOwner) {
        const { getWallet } = await import("@/lib/api");
        const { microsToUsd } = await import("@/lib/money");
        [balance, accts] = await Promise.all([
          getWallet(callerOf(s)).then((w) => microsToUsd(w.balanceMicros)),
          myAccounts(s.accountId, s.userId),
        ]);
      } else {
        accts = await myAccounts(s.accountId, s.userId);
      }
    } catch {}
  }
  // Build-flag-gated (like CF_ENABLED): only nag about verification when the
  // deployment actually requires it, and only for an unverified session.
  // lib/verifyBanner.ts: when the cookie says unverified, the live flag decides
  // (a user who verified on another device loses the banner).
  const verifyOn = process.env.NEXT_PUBLIC_EMAIL_VERIFY === "1" && !!s;
  const showVerify = verifyOn && !!s
    && (await verifyBannerNeeded(s, async (u, a) => (await import("@/lib/api")).getUserSecurity(u, a)));
  // Cookie says unverified, API says verified: re-issue the cookie once so the
  // next renders short-circuit instead of asking the API every tick.
  const syncVerified = verifyOn && !!s && !s.emailVerified && !showVerify;
  // Suspended (admin-ops, slice 3, Task 6): true when the ACTIVE account (the
  // one the session is scoped to, not just any membership) is frozen.
  const isSuspended = !!s && !!accts.find((a) => a.accountId === s.accountId)?.frozen;
  return (
    <>
      <GridTwinkle quiet />
      {/* Suspended wins when both fire: it's the more severe state (server
          starts are hard-blocked), and stacking two full-width banners reads
          as noise rather than urgency. */}
      <BlockByteStrip />
      {isSuspended ? <SuspendedBanner /> : showVerify && s && <VerifyBanner email={s.email} />}
      {/* Suspense: useSearchParams opts the subtree into client rendering. */}
      <Suspense fallback={null}>
        <VerifiedNotice />
      </Suspense>
      {syncVerified ? <VerifiedCookieSync /> : null}
      <DashboardNav
        adminHref={adminEntryHref(s?.role ?? "")}
        isOwner={isOwner}
        canEarn={canEarn}
        balance={balance}
        email={s?.email ?? ""}
        accounts={accts}
        activeAccountId={s?.accountId ?? null}
        logoutAction={logout}
      />
      <ConfirmRoot>
        <PromptRoot>{children}</PromptRoot>
      </ConfirmRoot>
      <SupportWidget action={submitSupport} defaultEmail={s?.email ?? ""} />
    </>
  );
}
