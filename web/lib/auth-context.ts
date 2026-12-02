// One line under the login/sign-up heading that says WHY the visitor is being
// asked to authenticate, when the return path is a flow they came to finish.
// Without it, /device (which bounces through /dashboard/cli-auth) and an
// invite's "Log in" landed on a bare card with no sign of that flow.
//
// The device line must NOT say the visitor started the sign-in: a device code
// can be started by anyone and sent as a link (device-code phishing), so the
// line tells them to check instead — the same stance as AppConsentPanel.
// Nor may it promise what the next screen shows (a bad or expired code lands
// on the manual-entry form or a "this code is gone" message).
export function authContextLine(next: string | undefined, mode: "login" | "signup" = "login"): string | null {
  if (!next) return null;
  const verb = mode === "login" ? "Log in" : "Create an account";
  if (next === "/dashboard/cli-auth" || next.startsWith("/dashboard/cli-auth?")) {
    return `${verb} to continue a device sign-in. Only approve it if you started it yourself.`;
  }
  if (next.startsWith("/invite?")) return `${verb} to accept your invite.`;
  return null;
}
