"use client";
import { useActionState } from "react";

const fieldLayout = { width: "100%", marginTop: 6, display: "block" } as const;

// The action ALWAYS resolves to the same neutral copy (anti-enumeration) —
// initial state is "" (falsy, form visible), any submit result is truthy, so
// there's no ambiguity between "not submitted yet" and "submitted".
export function ForgotForm({ action: serverAction }: {
  action: (prev: unknown, form: FormData) => Promise<string>;
}) {
  const [msg, action, pending] = useActionState(serverAction, "");

  if (msg) {
    return (
      <p role="status" className="mono" style={{ color: "var(--text-dim)" }}>
        {msg}
      </p>
    );
  }

  return (
    <form action={action} style={{ display: "grid", gap: 14 }}>
      <label htmlFor="forgot-email" className="mono fs-sm">
        Email
        <input id="forgot-email" name="email" type="email" placeholder="you@example.com"
          autoComplete="email" required className="field" style={fieldLayout} />
      </label>
      <button className="btn btn-primary" type="submit" disabled={pending}>
        {pending ? "Sending…" : "Send reset link"}
      </button>
    </form>
  );
}
