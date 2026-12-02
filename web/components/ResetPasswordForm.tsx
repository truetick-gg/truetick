"use client";
import { useActionState } from "react";

const fieldLayout = { width: "100%", marginTop: 6, display: "block" } as const;

// useActionState convention shared with AuthForm/ChangePasswordForm: "" = no
// error yet, any other string is an error to show. On success the action
// itself redirects to /login (outside the try/catch), so there's no success
// state to render here.
export function ResetPasswordForm({ token, action: serverAction }: {
  token: string;
  action: (prev: unknown, form: FormData) => Promise<string>;
}) {
  const [err, action, pending] = useActionState(serverAction, "");
  return (
    <form action={action} style={{ display: "grid", gap: 14 }}>
      <input type="hidden" name="token" value={token} />
      <label htmlFor="reset-password" className="mono fs-sm">
        New password
        <input id="reset-password" name="password" type="password" placeholder="8+ characters"
          autoComplete="new-password" required minLength={8} className="field" style={fieldLayout} />
      </label>
      {err ? <p role="alert" style={{ color: "var(--bad)", margin: 0 }}>{err}</p> : null}
      <button className="btn btn-primary" type="submit" disabled={pending}>
        {pending ? "Resetting…" : "Reset password"}
      </button>
    </form>
  );
}
