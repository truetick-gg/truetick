import Link from "next/link";
import { ForgotForm } from "@/components/ForgotForm";
import { AuthShell } from "@/components/AuthShell";
import { requestReset } from "@/app/actions";
import { redirectIfSession } from "@/lib/session";

export const metadata = { title: "Forgot password", robots: { index: false, follow: false } };

export default async function ForgotPage() {
  await redirectIfSession("/dashboard");
  return (
    <AuthShell>
      <h1 className="section-title">Forgot your password?</h1>
      <p className="mono fs-sm" style={{ color: "var(--text-mute)", marginTop: 8 }}>
        Enter your account email and, if it matches an account, we&apos;ll send a link to reset your password.
      </p>
      <div style={{ marginTop: 24 }}>
        <ForgotForm action={requestReset} />
      </div>
      <p className="mono" style={{ marginTop: 18, color: "var(--text-mute)" }}>
        <Link href="/login" style={{ color: "var(--grass-bright)" }}>Back to log in</Link>
      </p>
    </AuthShell>
  );
}
