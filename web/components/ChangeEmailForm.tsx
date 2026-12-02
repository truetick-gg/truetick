"use client";
import { useActionState, useRef, useEffect, useState } from "react";

const fieldLayout = { width: "100%", marginTop: 6, display: "block" } as const;

// Mirrors ChangePasswordForm exactly: useActionState convention shared with
// AuthForm/ChangePasswordForm — "" = success, else error text. The server
// action comes in as a prop so tests don't have to import the "use server"
// module. Success shows "We sent a confirmation to <newEmail>." using the
// LAST SUBMITTED value (captured via onChange, not the action's return value —
// RequestEmailChangeResponse carries no fields) before the form is reset.
export function ChangeEmailForm({ action: serverAction }: {
  action: (prev: unknown, form: FormData) => Promise<string>;
}) {
  const [err, action, pending] = useActionState(serverAction, null as string | null);
  const formRef = useRef<HTMLFormElement>(null);
  const lastEmailRef = useRef("");
  const [sentTo, setSentTo] = useState("");
  // err === "" means the action ran and succeeded — clear the fields.
  useEffect(() => {
    if (err === "") {
      setSentTo(lastEmailRef.current);
      formRef.current?.reset();
    } else if (err) {
      setSentTo("");
    }
  }, [err]);
  return (
    <form ref={formRef} action={action} style={{ display: "grid", gap: 12, maxWidth: 420 }}>
      <label htmlFor="email-new" className="mono fs-sm">
        New email
        <input id="email-new" name="newEmail" type="email" autoComplete="email"
          required className="field" style={fieldLayout}
          onChange={(e) => { lastEmailRef.current = e.target.value; }} />
      </label>
      <label htmlFor="email-current-password" className="mono fs-sm">
        Current password
        <input id="email-current-password" name="currentPassword" type="password" autoComplete="current-password"
          required className="field" style={fieldLayout} />
      </label>
      {err ? <p role="alert" style={{ color: "var(--bad)", margin: 0 }}>{err}</p> : null}
      {sentTo && !err ? (
        <p role="status" style={{ color: "var(--good)", margin: 0 }}>
          We sent a confirmation to {sentTo}.
        </p>
      ) : null}
      <button className="btn btn-primary" type="submit" disabled={pending} style={{ justifySelf: "start" }}>
        {pending ? "Sending…" : "Change email"}
      </button>
    </form>
  );
}
