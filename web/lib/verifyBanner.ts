// Should the dashboard show "Verify your email"? The session cookie carries
// emailVerified from login time, so a user who clicked the verify link on
// another device (a phone, commonly) kept the banner until the cookie expired
// (UI/UX audit 2026-09-23, item F). When the cookie says unverified, the live
// flag from UserSecurity decides. Anything short of a definite "verified"
// (older API without the field, a failed read) keeps the banner: it is never
// hidden on a guess.
type Probe = (userId: string, accountId: string) => Promise<{ emailVerified?: boolean }>;

export async function verifyBannerNeeded(
  s: { userId: string; accountId: string; emailVerified: boolean },
  probe: Probe,
): Promise<boolean> {
  if (s.emailVerified) return false;
  try {
    return (await probe(s.userId, s.accountId)).emailVerified !== true;
  } catch {
    return true;
  }
}
