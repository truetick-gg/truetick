// The /verify route has always redirected with ?verified=1 or ?verify=failed —
// and nothing on the landing pages read either flag, so a successful click
// showed a bare login form and looked like it had done nothing at all. This maps
// the flag to the one line the user sees; kept pure so it is testable without a
// router and shared by the login page and the dashboard.
export type VerifyNotice = { kind: "good" | "bad"; text: string };

type Param = string | string[] | undefined;
const first = (p: Param): string | undefined => (Array.isArray(p) ? p[0] : p);

// The failure branch fires on ANY verifyEmail() rejection — a used or expired
// token, but equally a control-plane hiccup. So the copy states what we know
// (the link didn't go through) and hedges the cause instead of asserting the
// link was invalid, which we cannot see from here.
export function verifyNotice(params: Record<string, Param>): VerifyNotice | null {
  if (first(params.verified) === "1") return { kind: "good", text: "Email verified." };
  if (first(params.verify) === "failed") {
    return { kind: "bad", text: "That verification link didn't go through. It may have expired. Log in and send a fresh one." };
  }
  return null;
}
