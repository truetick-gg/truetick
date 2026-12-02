import Link from "next/link";
import { BrandMark } from "@/components/BrandMark";
import { NavLink } from "@/components/NavLink";
import { AccountMenu } from "@/components/AccountMenu";

type Acct = { accountId: string; name: string; role: string };

// Dashboard top nav. Two halves with different jobs:
//
//   left  — the routes people are actually in all day. Two of them, for every
//           role, at every width. No burger, no dropdown, nothing to unfold.
//   right — AccountMenu: account switching, org settings, admin, help, log out.
//
// It used to be one flat row of up to nine links plus a full-width account
// <select>, which overflowed for an owner+admin at ordinary desktop widths (the
// squeeze fell on "Log out" and wrapped it over "Help"). The old ≤600px burger
// collapsed the row on phones but left 600px–~1300px broken, and adding
// breakpoints only moves that cliff around. Capping the row at two entries
// removes it: the bar's width no longer depends on the viewer's role.
//
// No "use client" here any more — the burger state was the only thing that
// needed it. AccountMenu owns the one piece of interactivity that remains.
export function DashboardNav({
  adminHref,
  isOwner,
  canEarn,
  balance,
  email,
  accounts,
  activeAccountId,
  logoutAction,
}: {
  adminHref: string | null;
  isOwner: boolean;
  canEarn: boolean;
  balance: string;
  email: string;
  accounts: Acct[];
  activeAccountId: string | null;
  logoutAction: () => void | Promise<void>;
}) {
  return (
    <nav className="nav">
      <div className="wrap nav-in">
        {/* .app-brand scopes the ≤400px wordmark drop to this nav: .brand and
            .nav-in are shared with the landing header, which keeps its wordmark.
            The name is a <span> rather than a bare text node so CSS can reach
            it at all. */}
        <Link href="/dashboard" className="brand app-brand">
          <BrandMark size={28} />
          <span className="brand-name">TrueTick</span>
        </Link>
        <div className="nav-links-app">
          <NavLink href="/dashboard" exact>Servers</NavLink>
          {/* Owner-only, like the page it leads to. Members never see a balance:
              the layout skips the wallet fetch for them entirely.
              Hidden below 520px, where AccountMenu's Wallet row takes over —
              see the comment there. */}
          {isOwner && (
            <NavLink href="/dashboard/wallet" className="chip">
              {balance ? `Wallet · ${balance}` : "Wallet"}
            </NavLink>
          )}
        </div>
        <div className="nav-right">
          <AccountMenu
            accounts={accounts}
            activeAccountId={activeAccountId}
            email={email}
            adminHref={adminHref}
            isOwner={isOwner}
            canEarn={canEarn}
            balance={balance}
            logoutAction={logoutAction}
          />
        </div>
      </div>
    </nav>
  );
}
