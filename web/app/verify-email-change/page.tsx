import Link from "next/link";
import { confirmEmailChangeAction } from "@/app/actions";
import { AuthShell } from "@/components/AuthShell";

// Tokenized, per-recipient page — kept out of the index like /reset and
// /invite (the URL carries a single-use secret that shouldn't be crawled).
export const metadata = { title: "Confirm email change", robots: { index: false, follow: false } };

export default async function VerifyEmailChangePage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const sp = await searchParams;
  const token = typeof sp.token === "string" ? sp.token : "";
  // Unauth: the token itself is the credential (mirrors /verify). Consuming it
  // here on load is safe — the backend applies the change idempotently, so a
  // double-hit (refresh, email-scanner prefetch) never double-applies or errors.
  const result = await confirmEmailChangeAction(token);

  return (
    <AuthShell>
      {result.error ? (
        <>
          <h1 className="section-title">Confirmation failed</h1>
          <p className="mono fs-md" style={{ color: "var(--text-dim)", marginTop: 12 }}>{result.error}</p>
          <p className="mono fs-sm" style={{ color: "var(--text-mute)", marginTop: 16 }}>
            You can start a new email change from{" "}
            <Link href="/dashboard/profile" style={{ color: "var(--grass-bright)" }}>your profile</Link>.
          </p>
        </>
      ) : (
        <>
          <h1 className="section-title">Email updated</h1>
          <p className="mono fs-md" style={{ color: "var(--text-dim)", marginTop: 12 }}>
            Your email has been updated. Please sign in again.
          </p>
          <Link href="/login" className="btn btn-primary" style={{ marginTop: 16, display: "inline-flex" }}>
            Go to login
          </Link>
        </>
      )}
    </AuthShell>
  );
}
