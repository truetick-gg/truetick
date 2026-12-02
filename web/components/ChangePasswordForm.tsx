"use client";
import { useActionState, useRef, useEffect, useState } from "react";

const fieldLayout = { width: "100%", marginTop: 6, display: "block" } as const;

// useActionState convention shared with AuthForm: "" = success, else error text.
// The server action comes in as a prop (same pattern as AuthForm) so tests
// don't have to import the "use server" module.
export function ChangePasswordForm({ action: serverAction }: {
  action: (prev: unknown, form: FormData) => Promise<string>;
}) {
  const [err, action, pending] = useActionState(serverAction, null as string | null);
  const formRef = useRef<HTMLFormElement>(null);
  const [saved, setSaved] = useState(false);
  // err === "" means the action ran and succeeded — clear the fields.
  useEffect(() => {
    if (err === "") {
      formRef.current?.reset();
      setSaved(true);
    } else if (err) {
      setSaved(false);
    }
  }, [err]);
  return (
    <form ref={formRef} action={action} style={{ display: "grid", gap: 12, maxWidth: 420 }}>
      <label htmlFor="pw-current" className="mono fs-sm">
        Current password
        <input id="pw-current" name="current" type="password" autoComplete="current-password"
          required className="field" style={fieldLayout} />
      </label>
      <label htmlFor="pw-new" className="mono fs-sm">
        New password
        <input id="pw-new" name="new" type="password" autoComplete="new-password"
          placeholder="8+ characters" required minLength={8} className="field" style={fieldLayout} />
      </label>
      {err ? <p role="alert" style={{ color: "var(--bad)", margin: 0 }}>{err}</p> : null}
      {saved && !err ? <p role="status" style={{ color: "var(--good)", margin: 0 }}>Password changed.</p> : null}
      <button className="btn btn-primary" type="submit" disabled={pending} style={{ justifySelf: "start" }}>
        {pending ? "Changing…" : "Change password"}
      </button>
    </form>
  );
}
