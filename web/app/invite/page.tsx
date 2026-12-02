import { cookies } from "next/headers";
import Link from "next/link";
import { COOKIE, readSession } from "@/lib/session";
import { AcceptInvite } from "@/components/AcceptInvite";
import { AuthShell } from "@/components/AuthShell";

// Tokenized, per-recipient page — keep it out of the index (thin + the URL
// carries an invite token that shouldn't be crawled or surfaced in results).
export const metadata = { title: "Accept Invite", robots: { index: false, follow: false } };

export default async function InvitePage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const sp = await searchParams;
  const token = typeof sp.token === "string" ? sp.token : undefined;

  if (!token) {
    return (
      <AuthShell>
        <h1 className="section-title" style={{ marginBottom: 16 }}>Invalid invite link</h1>
        <p className="mono fs-md" style={{ color: "var(--text-dim)" }}>
          This invite link is missing its token. Ask the account owner to send you a fresh invite.
        </p>
      </AuthShell>
    );
  }

  const s = readSession((await cookies()).get(COOKIE)?.value);

  if (!s) {
    // Not logged in — prompt to log in or sign up. Both carry this invite as
    // ?next= (lib/safe-next allows /invite) so the visitor comes back to the
    // accept button instead of landing on /dashboard with the token lost.
    const back = encodeURIComponent(`/invite?token=${encodeURIComponent(token)}`);
    return (
      <AuthShell>
        <h1 className="section-title" style={{ marginBottom: 16 }}>You&apos;ve been invited</h1>
        <p className="mono fs-md" style={{ color: "var(--text-dim)", marginBottom: 28 }}>
          Log in or create an account to accept this invite.
        </p>
        <div style={{ display: "flex", gap: 12, flexWrap: "wrap" }}>
          <Link href={`/login?next=${back}`} className="btn btn-primary">Log in</Link>
          <Link href={`/signup?next=${back}`} className="btn">Sign up</Link>
        </div>
      </AuthShell>
    );
  }

  // Logged in — render the client-side accept button.
  return (
    <AuthShell>
      <h1 className="section-title" style={{ marginBottom: 16 }}>You&apos;ve been invited</h1>
      <p className="mono fs-md" style={{ color: "var(--text-dim)", marginBottom: 28 }}>
        You&apos;ve been invited to join a server account on TrueTick.
      </p>
      <AcceptInvite token={token} />
    </AuthShell>
  );
}
