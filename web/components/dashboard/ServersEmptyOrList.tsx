import Link from "next/link";
import type { Server } from "@/lib/api";
import { ServerCard } from "@/components/ServerCard";
import { Empty } from "@/components/ui";
import { LivePoller } from "@/components/LivePoller";
import { ReviewAsk } from "@/components/ReviewAsk";
import { serversSummaryLine } from "@/lib/serversSummary";
import { walletBillingNote } from "@/lib/plan";
import { SwitchAccountButton } from "@/components/SwitchAccountButton";

// Extracted out of app/dashboard/page.tsx (ServersPage there is an async
// Server Component and can't be rendered in vitest — the same reason
// deriveMoveOffer/buildNetworkRegions were pulled out of the server-detail
// page, see web/lib/moveOffer.ts) so it can be unit-tested directly. It also
// can't just be a second export ON page.tsx: Next's route typegen
// (.next/types/app/dashboard/page.ts) rejects any App Router page file
// exporting anything besides its recognized special names (default,
// metadata, ...) — tsc fails the build on a stray named export there.
//
// canCreate is false only for a "limited" member (ADR-0077): CreateServer is
// member-gated, so the API refuses them every time — the empty state must
// not invite an action it will reject, and the honest reason ("nothing
// shared with you yet") replaces the generic "no servers" copy rather than
// sitting beside a dead button. The non-empty list's "New server" action is
// gated the same way.
//
// With no servers there is no plan to be specific about, so the empty state
// states both paid plans' rules (lib/plan.ts walletBillingNote(null)) — it used
// to promise "you only pay for the GB-hours it actually runs", metered's rule.
//
// First-run path (UI/UX audit 2026-09-23): a new account's first screen used
// to open with billing rules and nothing about how to get to playing. It now
// lists the three steps and names the wallet balance the account really has —
// `balance` is the page's own GetWallet read (owner-only; undefined when it
// couldn't be read or the caller isn't the owner), never a hard-coded welcome
// credit: signupCreditMicros is config and can be 0.
//
// otherAccounts: the other accounts this user belongs to. Named above the
// first-run steps with a one-click switch, because a member landing in their
// own empty account reads the screen as "I was removed" (cedarsmp,
// 2026-09-28) — the switcher in the account menu is one click deeper than
// they look.
export function ServersEmptyOrList({ servers, canCreate, balance, otherAccounts = [] }: { servers: Server[]; canCreate: boolean; balance?: string; otherAccounts?: { accountId: string; name: string }[] }) {
  if (servers.length === 0) {
    return (
      <main className="wrap" style={{ paddingTop: 40, paddingBottom: 70 }}>
        <h1 className="section-title" style={{ marginBottom: 22 }}>Servers</h1>
        {otherAccounts.length > 0 && (
          <div className="block" style={{ padding: "14px 18px", marginBottom: 22 }}>
            <p className="mono fs-sm" style={{ margin: "0 0 10px", color: "var(--text-dim)" }}>
              {/* A limited member sees only what was shared with them, so
                  "this account has no servers" would be false for them. */}
              {canCreate ? "This account has no servers." : "Nothing is shared with you in this account."} You also have access to:
            </p>
            <ul role="list" style={{ listStyle: "none", margin: 0, padding: 0, display: "grid", gap: 8 }}>
              {otherAccounts.map((a) => (
                <li key={a.accountId} style={{ display: "flex", alignItems: "center", gap: 12, flexWrap: "wrap" }}>
                  <span className="mono fs-md">{a.name || a.accountId.slice(0, 8)}</span>
                  <SwitchAccountButton accountId={a.accountId} />
                </li>
              ))}
            </ul>
          </div>
        )}
        <Empty
          title="No servers yet"
          body={canCreate ? undefined : "No servers shared with you yet. Ask the account owner to give you access."}
          actions={
            canCreate ? (
              <>
                <Link href="/dashboard/servers/new" className="btn btn-primary">
                  Create your first server
                </Link>
                <Link href="/dashboard/wallet" className="btn">
                  How billing works
                </Link>
              </>
            ) : undefined
          }
        >
          {canCreate ? (
            <>
              <ol className="empty-steps" role="list">
                <li>Create a server: pick the game, version, RAM and region.</li>
                <li>Press Start on its page.</li>
                <li>Join from Minecraft at the address shown next to Start.</li>
              </ol>
              {balance ? <p className="mono empty-balance">Wallet balance: {balance}</p> : null}
              {/* Billing rules after the steps: the first thing a new user
                  reads should be how to get to playing (live QA 2026-09-24). */}
              <p className="empty-note">{walletBillingNote(null)}</p>
            </>
          ) : null}
        </Empty>
        <LivePoller intervalMs={8000} />
      </main>
    );
  }

  return (
    <main className="wrap" style={{ paddingTop: 40, paddingBottom: 70 }}>
      <div
        style={{
          display: "flex",
          alignItems: "center",
          marginBottom: 22,
          flexWrap: "wrap",
          gap: 12,
        }}
      >
        <h1 className="section-title">Servers</h1>
        {canCreate && (
          <Link
            href="/dashboard/servers/new"
            className="btn btn-primary"
            style={{ marginLeft: "auto" }}
          >
            New server
          </Link>
        )}
      </div>
      <div
        className="mono"
        style={{
          fontSize: 12.5,
          color: "var(--text-mute)",
          marginBottom: 18,
        }}
      >
        {serversSummaryLine(servers)}
      </div>
      <div className="server-grid">
        {servers.map((sv) => (
          <ServerCard key={sv.id} s={sv} />
        ))}
      </div>
      {process.env.TRUSTPILOT_URL && <ReviewAsk url={process.env.TRUSTPILOT_URL} />}
      <LivePoller intervalMs={8000} />
    </main>
  );
}
