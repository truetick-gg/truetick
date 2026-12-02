// web/app/not-found.tsx
import Link from "next/link";
import { AuthShell } from "@/components/AuthShell";

export const metadata = { title: "Page not found", robots: { index: false, follow: false } };

export default function NotFound() {
  return (
    <AuthShell>
      <h1 className="section-title">404: nothing here</h1>
      <p style={{ color: "var(--text-dim)", margin: "16px 0 24px" }}>
        This page doesn&apos;t exist (or isn&apos;t yours to see).
      </p>
      <div style={{ display: "flex", gap: 12, flexWrap: "wrap" }}>
        <Link href="/" className="btn">Home</Link>
        <Link href="/dashboard" className="btn btn-primary">Dashboard</Link>
      </div>
    </AuthShell>
  );
}
