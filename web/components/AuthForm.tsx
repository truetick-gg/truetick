"use client";
import { useActionState, useEffect, useState } from "react";
import Link from "next/link";

import type { VerifyNotice } from "@/lib/verify-notice";
import { authContextLine } from "@/lib/auth-context";
import { AuthShell } from "@/components/AuthShell";
import { EMAIL_TAKEN } from "@/lib/auth-errors";
import { captureUtm, type Utm } from "@/lib/utm";

const REFERRAL_OPTIONS = [
  { value: "", label: "How did you hear about us? (optional)" },
  { value: "reddit", label: "Reddit" },
  { value: "youtube", label: "YouTube" },
  { value: "friend", label: "A friend" },
  { value: "google", label: "Google / search" },
  { value: "discord", label: "Discord" },
  { value: "x", label: "X / Twitter" },
  { value: "other", label: "Other" },
];

const fieldLayout = { width: "100%", marginTop: 6, display: "block" } as const;

// Shared login/signup form: pending state (no double submit), real <label>s,
// client-side required/minLength so errors don't need a server round-trip,
// show-password toggle, role=alert on errors, and a way back to the landing.
export function AuthForm({ mode, action: serverAction, referralCode, intent, waitlist, notice, next }: {
  mode: "login" | "signup";
  action: (prev: unknown, form: FormData) => Promise<string>;
  referralCode?: string;
  intent?: string;
  waitlist?: string;
  // Outcome of an email-verification click that landed here (?verified=1 /
  // ?verify=failed). Without it a user who verified from a logged-out browser
  // got an unchanged login form and no sign anything had happened.
  notice?: VerifyNotice;
  // Post-auth return path (already validated by safeNext). Posted by both
  // forms and carried by the login <-> signup switch link, so a deep link
  // (a modpack CTA, an invite) survives whichever path the visitor takes.
  next?: string;
}) {
  const [err, action, pending] = useActionState(serverAction, "");
  const [show, setShow] = useState(false);
  const [referral, setReferral] = useState("");
  // Controlled on purpose: React 19 resets an uncontrolled <form action> after
  // every submission, so a wrong password or "already registered" used to
  // empty the email the user had just typed (UI/UX audit 2026-09-23). The
  // password is left uncontrolled — clearing it after a failure is expected.
  const [email, setEmail] = useState("");
  // Campaign tags from this tab's landing (lib/utm.ts). Read here too, not only
  // in the root layout's UtmCapture: child effects run first, so a visitor who
  // lands straight on /signup?utm_... would otherwise post empty fields.
  const [utm, setUtm] = useState<Utm | null>(null);
  useEffect(() => {
    if (mode === "signup") setUtm(captureUtm(window.location.search));
  }, [mode]);
  const switchHref = (path: string) => (next ? `${path}?next=${encodeURIComponent(next)}` : path);
  const isLogin = mode === "login";
  const context = authContextLine(next, mode);
  return (
    <AuthShell>
      <h1 className="section-title">
        {isLogin ? "Log in" : "Sign up"}
      </h1>
      {context ? (
        <p className="mono fs-sm" style={{ marginTop: 12, color: "var(--text-dim)" }}>{context}</p>
      ) : null}
      {/* Lives inside the card with the form it explains — signup/page.tsx
          used to print it above the old bare layout. */}
      {!isLogin && referralCode ? (
        <p className="mono fs-sm" style={{ marginTop: 12, color: "var(--text-mute)"}}>
          You were invited. Verify your email to get $1 extra.
        </p>
      ) : null}
      {notice ? (
        <p
          role="status"
          className="mono"
          style={{
            margin: "16px 0 0",
            padding: "10px 12px",
            fontSize: 13,
            border: `2px solid var(--${notice.kind === "good" ? "good" : "bad"})`,
            background: `color-mix(in srgb, var(--${notice.kind === "good" ? "good" : "bad"}) 10%, transparent)`,
          }}
        >
          {notice.text}
        </p>
      ) : null}
      <form action={action} style={{ display: "grid", gap: 14, marginTop: 24 }}>
        {next && <input type="hidden" name="next" value={next} />}
        <label htmlFor="auth-email" className="mono fs-sm">
          Email
          <input id="auth-email" name="email" type="email" placeholder="you@example.com"
            autoComplete="email" required className="field" style={fieldLayout}
            value={email} onChange={e => setEmail(e.target.value)} />
        </label>
        <div>
          <label htmlFor="auth-password" className="mono fs-sm">
            Password
          </label>
          <span style={{ position: "relative", display: "block" }}>
            <input id="auth-password" name="password" type={show ? "text" : "password"}
              placeholder={isLogin ? "Password" : "8+ characters"}
              autoComplete={isLogin ? "current-password" : "new-password"}
              required minLength={isLogin ? undefined : 8}
              aria-describedby={isLogin ? undefined : "auth-password-hint"}
              className="field" style={{ ...fieldLayout, paddingRight: 64 }} />
            <button type="button" className="mono fs-xs"
              onClick={() => setShow(s => !s)}
              style={{ position: "absolute", right: 12, top: "50%", transform: "translateY(-50%)", color: "var(--text-mute)"}}>
              <span aria-hidden="true">{show ? "hide" : "show"}</span>
              <span style={{ position: "absolute", width: 1, height: 1, padding: 0, margin: -1, overflow: "hidden", clip: "rect(0,0,0,0)", whiteSpace: "nowrap", border: 0 }}>
                {show ? "Hide password" : "Show password"}
              </span>
            </button>
          </span>
          {!isLogin && (
            // The rule used to live only in the placeholder, which disappears
            // the moment you start typing.
            <p id="auth-password-hint" className="mono fs-xs" style={{ margin: "6px 0 0", color: "var(--text-mute)" }}>
              At least 8 characters.
            </p>
          )}
        </div>
        {!isLogin && (
          <>
            <input type="hidden" name="referral_code" value={referralCode ?? ""} />
            {/* Carries ?intent=free from the /free CTAs (/signup?intent=free) so
                signup() can emit signup-from-free — funnel analytics only, never
                shown to the user (Task A4, free-tier public funnel spec). */}
            <input type="hidden" name="intent" value={intent ?? ""} />
            {/* Carries ?waitlist=1 from /free's "Join the waitlist" CTAs
                (/signup?intent=free&waitlist=1) so signup() can actually enroll
                the fresh account on the free waitlist (FIX 1, free-funnel
                review) — previously dead, the promise on /free was untrue. */}
            <input type="hidden" name="waitlist" value={waitlist ?? ""} />
            <input type="hidden" name="utm_source" value={utm?.source ?? ""} />
            <input type="hidden" name="utm_medium" value={utm?.medium ?? ""} />
            <input type="hidden" name="utm_campaign" value={utm?.campaign ?? ""} />
            <select
              name="referral"
              aria-label="How did you hear about us? (optional)"
              value={referral}
              onChange={e => setReferral(e.target.value)} className="field mono fs-sm"
              style={{ width: "100%", marginTop: 6}}>
              {REFERRAL_OPTIONS.map(o => (
                <option key={o.value} value={o.value}>{o.label}</option>
              ))}
            </select>
            {referral === "other" && (
              <input
                name="referralOther"
                placeholder="Tell us more (optional)"
                maxLength={100}
                className="field"
                style={{ width: "100%", marginTop: 6, display: "block" }}
              />
            )}
          </>
        )}
        {err ? (
          <p role="alert" style={{ color: "var(--bad)", margin: 0 }}>
            {err}
            {err === EMAIL_TAKEN ? (
              <>
                {" — "}
                <Link href={switchHref("/login")} style={{ color: "var(--grass-bright)" }}>Log in</Link>
                {" or "}
                <Link href="/forgot" style={{ color: "var(--grass-bright)" }}>Forgot password?</Link>
              </>
            ) : null}
          </p>
        ) : null}
        <button className="btn btn-primary" type="submit" disabled={pending}>
          {pending ? (isLogin ? "Logging in…" : "Signing up…") : (isLogin ? "Log in" : "Sign up")}
        </button>
        {!isLogin && (
          <p className="mono fs-xs" style={{ margin: 0, color: "var(--text-mute)" }}>
            By signing up you agree to the{" "}
            <Link href="/terms" style={{ color: "var(--grass-bright)" }}>Terms</Link> and{" "}
            <Link href="/privacy" style={{ color: "var(--grass-bright)" }}>Privacy Policy</Link>.
          </p>
        )}
      </form>
      <p className="mono" style={{ marginTop: 18, color: "var(--text-mute)" }}>
        {isLogin
          ? <><span>Need an account? </span><Link href={switchHref("/signup")} style={{ color: "var(--grass-bright)" }}>Sign up</Link></>
          : <><span>Already have an account? </span><Link href={switchHref("/login")} style={{ color: "var(--grass-bright)" }}>Log in</Link></>}
      </p>
      {isLogin ? (
        <p className="mono fs-sm" style={{ marginTop: 8, color: "var(--text-mute)"}}>
          <Link href="/forgot" style={{ color: "var(--grass-bright)" }}>Forgot your password?</Link>
        </p>
      ) : null}
    </AuthShell>
  );
}
