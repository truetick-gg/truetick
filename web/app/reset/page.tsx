import Link from "next/link";
import { ResetPasswordForm } from "@/components/ResetPasswordForm";
import { AuthShell } from "@/components/AuthShell";
import { resetPasswordAction } from "@/app/actions";

// Tokenized, per-recipient page — keep it out of the index, like /invite and
// /verify (the URL carries a single-use secret that shouldn't be crawled).
export const metadata = { title: "Reset password", robots: { index: false, follow: false } };

export default async function ResetPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const sp = await searchParams;
  const token = typeof sp.token === "string" ? sp.token : "";

  if (!token) {
    return (
      <AuthShell>
        <h1 className="section-title" style={{ marginBottom: 16 }}>Invalid reset link</h1>
        <p className="mono fs-md" style={{ color: "var(--text-dim)" }}>
          This password reset link is missing its token. Request a new one from{" "}
          <Link href="/forgot" style={{ color: "var(--grass-bright)" }}>the forgot-password page</Link>.
        </p>
      </AuthShell>
    );
  }

  return (
    <AuthShell>
      <h1 className="section-title">Reset your password</h1>
      <div style={{ marginTop: 24 }}>
        <ResetPasswordForm token={token} action={resetPasswordAction} />
      </div>
    </AuthShell>
  );
}
