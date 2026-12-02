import Link from "next/link";
import type { ReactNode } from "react";
import { BrandMark } from "@/components/BrandMark";

// The one centered card for every page that has no dashboard nav around it:
// /login, /signup, /forgot, /reset, /invite, /verify-email-change, 404 and the
// root error boundary. Each of them used to render a bare form or paragraph on
// the body grid — /invite without a token and 404 had no brand link at all, a
// dead end. Brand link on top, Help · Status underneath, so every one of them
// has a way out. No "use client": error.tsx (a client component) imports it,
// and it must stay free of server-only imports for that to work.
export function AuthShell({ children }: { children: ReactNode }) {
  return (
    <main className="wrap auth-wrap">
      <div className="block auth-card">
        <Link href="/" className="brand auth-brand">
          <BrandMark size={28} />
          TrueTick
        </Link>
        {children}
      </div>
      <p className="auth-foot mono">
        <Link href="/help">Help</Link> · <Link href="/status">Status</Link>
      </p>
    </main>
  );
}
