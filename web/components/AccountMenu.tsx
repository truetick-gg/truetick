"use client";
import { useEffect, useRef, useState, useTransition } from "react";
import Link from "next/link";
import { switchAccountAction } from "@/app/actions";
import { IconCheck, IconChevronRight } from "@/components/icons";

type Acct = { accountId: string; name: string; role: string };

// Everything that isn't day-to-day navigation, collapsed behind one control.
//
// The nav used to carry all of this flat: Servers · Admin · Members · API keys ·
// Wallet · Earn · Profile · Help · Log out, plus a full-width <select> of the
// user's accounts. For an owner who is also a platform admin that overflowed the
// bar on a normal 1280px screen — .nav-right had no flex-shrink guard, so the
// squeeze landed on "Log out", which wrapped onto two lines on top of "Help".
// Widening the breakpoints only moves the cliff; the fix is to stop putting nine
// peers in a row that has to fit every role.
//
// Dismissal follows landing/MobileNav: Escape plus a pointerdown outside the
// wrapper. No portal (unlike files/FileRowMenu) — that one escapes an
// overflow:auto ancestor which would clip it, and the nav has no such ancestor.
// Staying inline keeps the menu inside the wrapper, which is what makes the
// "pointer press inside does not close it" containment check work.
export function AccountMenu({
  accounts,
  activeAccountId,
  email,
  adminHref,
  isOwner,
  canEarn,
  balance,
  logoutAction,
}: {
  accounts: Acct[];
  activeAccountId: string | null;
  email: string;
  adminHref: string | null;
  isOwner: boolean;
  canEarn: boolean;
  balance: string;
  logoutAction: () => void | Promise<void>;
}) {
  const [open, setOpen] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [pending, start] = useTransition();
  const wrapRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") setOpen(false); };
    const onPointer = (e: PointerEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("pointerdown", onPointer);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("pointerdown", onPointer);
    };
  }, [open]);

  const active = accounts.find((a) => a.accountId === activeAccountId);
  const label = active?.name || email || "Account";
  const close = () => { setOpen(false); setError(null); };

  function choose(id: string) {
    if (id === activeAccountId) return;
    setError(null);
    start(async () => {
      const r = await switchAccountAction(id);
      // On success switchAccountAction revalidates /dashboard, so the whole
      // layout re-renders with the new cookie — nothing to navigate manually.
      // On failure the menu stays open: closing it would hide the reason.
      if (r.error) setError(r.error);
      else setOpen(false);
    });
  }

  return (
    <div className="acct-wrap" ref={wrapRef} data-testid="account-menu">
      <button
        type="button"
        className="acct-trigger mono"
        aria-label={`Account menu (${label})`}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => (open ? close() : setOpen(true))}
      >
        <span className="acct-trigger-label">{label}</span>
        <IconChevronRight size={14} className={open ? "acct-caret acct-caret-up" : "acct-caret"} />
      </button>
      {open && (
        <div className="acct-menu mono" role="menu">
          {accounts.length > 1 && (
            <>
              <div className="acct-head" role="presentation">Switch account</div>
              {accounts.map((a) => (
                <button
                  key={a.accountId}
                  type="button"
                  role="menuitemradio"
                  aria-checked={a.accountId === activeAccountId}
                  disabled={pending}
                  className="acct-item acct-item-radio"
                  onClick={() => choose(a.accountId)}
                >
                  <span className="acct-tick" aria-hidden="true">
                    {a.accountId === activeAccountId && <IconCheck size={13} />}
                  </span>
                  <span className="acct-name">{a.name || a.accountId}</span>
                  <span className="acct-role">{a.role === "owner" ? "owner" : "member"}</span>
                </button>
              ))}
              {error && <div className="acct-error" role="alert">{error}</div>}
              <div className="acct-sep" role="separator" />
            </>
          )}

          {/* Wallet has a home in the bar, but the bar runs out of room around
              520px. Rather than truncate a balance into "$1…" — a mangled
              number reads as a wrong one — the chip hands the entry over to
              this row, which .acct-item-wallet reveals at exactly the width the
              chip hides itself. One of the two is visible at any width, never
              both, never neither. */}
          {isOwner && (
            <Link href="/dashboard/wallet" role="menuitem" className="acct-item acct-item-wallet" onClick={close}>
              <span>Wallet</span>
              {balance && <span className="acct-role">{balance}</span>}
            </Link>
          )}
          <Link href="/dashboard/profile" role="menuitem" className="acct-item" onClick={close}>Profile</Link>
          {/* Owner-gated to match the pages themselves: members 404 on both. */}
          {isOwner && <Link href="/dashboard/members" role="menuitem" className="acct-item" onClick={close}>Members</Link>}
          {isOwner && <Link href="/dashboard/api-keys" role="menuitem" className="acct-item" onClick={close}>API keys</Link>}
          {/* Not owner-gated, unlike its neighbours: the Earn RPCs are
              requireMemberOf(..., "member"), and the wallet page a member might
              otherwise navigate through 404s them, so a plain member needs this
              route. But "member" is no longer the only non-owner role —
              ADR-0077 added "limited", which those same RPCs refuse. canEarn is
              the gate's real predicate (owner OR member), computed in
              dashboard/layout.tsx; before it, this was the only entry besides
              Servers and Profile offered to a limited member, and it led
              straight into an error page. */}
          {canEarn && <Link href="/dashboard/earn" role="menuitem" className="acct-item" onClick={close}>Earn</Link>}

          {adminHref && (
            <>
              <div className="acct-sep" role="separator" />
              <Link href={adminHref} role="menuitem" className="acct-item" onClick={close}>Admin</Link>
            </>
          )}

          <div className="acct-sep" role="separator" />
          {/* Plain <a>, not Link: /help is a separate document outside the app
              shell, opened in its own tab. The umami event is the existing
              instrumentation for this entry point — keep the name stable. */}
          <a
            href="/help"
            role="menuitem"
            className="acct-item"
            target="_blank"
            rel="noopener"
            data-umami-event="help-nav"
            onClick={close}
          >
            Help
          </a>
          <form action={logoutAction}>
            <button type="submit" role="menuitem" className="acct-item acct-item-danger">Log out</button>
          </form>
        </div>
      )}
    </div>
  );
}
