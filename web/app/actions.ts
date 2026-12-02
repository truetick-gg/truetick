"use server";
import { cookies } from "next/headers";
import { redirect } from "next/navigation";
import { revalidatePath } from "next/cache";
import { createSession, COOKIE, SESSION_TTL_MS, requireSession, readSession, canSeeAdminArea, markSessionVerified, type Session } from "@/lib/session";
import { decodeSessionPayload } from "@/lib/session-edge";
import { callerOf, type CallerCtx } from "@/lib/caller";
import { trackServerEvent } from "@/lib/analytics";
import { parseLabel, serverHostname, isReservedLabel } from "@/lib/hostname";
import { rateLimit } from "@/lib/ratelimit";
import { clientIp } from "@/lib/clientip";
import { safeNext } from "@/lib/safe-next";
import { EMAIL_TAKEN, INVALID_EMAIL, PASSWORD_TOO_SHORT } from "@/lib/auth-errors";
import { normalizeUserCode } from "@/lib/user-code";
import { PLAN_PRICE_QUOTE_TIMEOUT_MS } from "@/lib/plan";
import {
  type Server,
  login as apiLogin,
  signup as apiSignup,
  redeemPromo,
  submitContribution,
  createCheckoutLink,
  resendVerification,
  requestPasswordReset,
  submitSupportRequest,
  resetPassword as apiResetPassword,
  changePassword as apiChangePassword,
  requestEmailChange as apiRequestEmailChange,
  confirmEmailChange as apiConfirmEmailChange,
  getUserSecurity,
  ApiError,
  startServer as apiStart,
  stopServer as apiStop,
  restartServer as apiRestart,
  moveToNodeWithRoom as apiMoveToNodeWithRoom,
  changeServerRegion as apiChangeServerRegion,
  renameServer as apiRenameServer,
  lookupServerName,
  getServer,
  createServer,
  resetServerWorld,
  deleteServer,
  setServerPlan,
  setServerAlertWebhook,
  setServerMotd,
  addServerPort,
  removeServerPort,
  addServerDomain,
  removeServerDomain,
  setBedrockCrossplay,
  setExternalBackend,
  setPublicStatus,
  setWakeOnJoin,
  resizeServerRam,
  getResizeQuote,
  enableSftp,
  rotateSftpPassword,
  disableSftp,
  setServerProperties,
  updateServerVersion,
  runCommand,
  topUp,
  listFiles,
  readFile,
  writeFile,
  createFile,
  deleteFile,
  statPath,
  renamePath,
  mkdir,
  copyPath,
  extractArchive,
  createBackup,
  restoreBackup,
  deleteBackup,
  setBackupKept,
  searchModpacks,
  getModpackVersions,
  searchProjects,
  browseProjects,
  listServerMods,
  addServerMod,
  listModVersions,
  removeServerMod,
  retryInstall,
  createDiscordLinkCode,
  unlinkDiscord,
  createGuildLinkCode,
  unbindGuildServer,
  adminAdjustWallet,
  adminSetAccountMaxRam,
  adminSetAccountMaxServers,
  adminSetAccountDiscount,
  adminSetServerDiskQuota,
  adminResizeServerRam,
  adminServerPower,
  adminSetServerPlan,
  adminSetServerVersion,
  adminSetAccountFrozen,
  adminReplyAssistantThread,
  adminCreatePromo,
  adminDisablePromo,
  adminDeletePromo,
  adminReviewContribution,
  adminListServers,
  adminGetServerLogs,
  listMyAccounts,
  createInvite,
  removeMember,
  setMemberRole,
  setMemberServers,
  revokeInvite,
  acceptInvite,
  createApiKey,
  revokeApiKey,
  approveDeviceCode,
  approveAppDeviceCode,
  denyDeviceCode,
  revokeAppToken,
  getServerPlayers,
  setWhitelistEntry,
  setOpEntry,
  setBanEntry,
  setIpBanEntry,
  setWhitelistEnforced,
  kickPlayer,
  listServerSchedules,
  createSchedule,
  deleteSchedule,
  setScheduleEnabled,
  runScheduleNow,
  getServerDatabase,
  createServerDatabase,
  rotateServerDatabasePassword,
  dropServerDatabase,
  listServerWorlds,
  setActiveWorld,
  deleteServerWorld,
  listServerAudit,
  getServerLogs,
  setAutoTopUp,
  setSpendCap,
  joinFreeWaitlist,
  getWaitlistStatus,
  leaveFreeWaitlist,
  getFreeAvailability,
  createNetwork,
  deleteNetwork,
  attachServerToNetwork,
  detachServerFromNetwork,
  attachProxyToNetwork,
  setNetworkAuthMode,
  type Network,
  type FileEntry,
  type PathStat,
  type ModpackHit,
  type PackVersion,
  type ProjectHit,
  type ServerMod,
  type ModVersion,
  type PlayerLists,
  type Schedule,
  type ServerDatabase,
  type ServerWorld,
  type ServerWorldList,
  type AuditEntry,
  type WaitlistStatus,
  type ResizeQuote,
} from "@/lib/api";
import { isPaddleConfigured } from "@/lib/paddle";
import { microsToUsd } from "@/lib/money";
import { validateMotd } from "@/lib/motd";
import { isValidServerName } from "@/lib/serverName";
import { revalidatedSessionOrError } from "@/lib/session-gate";

export async function setSession(accountId: string, email: string, role: string, emailVerified: boolean = false, sessionEpoch: number = 0, userId: string = "", memberRole: string = "member") {
  (await cookies()).set(COOKIE, createSession(accountId, email, role, emailVerified, sessionEpoch, userId, memberRole), {
    httpOnly: true,
    sameSite: "lax",
    path: "/",
    secure: process.env.NODE_ENV === "production",
    maxAge: SESSION_TTL_MS / 1000,
  });
}

// Last account the user chose (switcher or accepted invite), so the next login
// lands there instead of the home account. Without it a member of someone
// else's account logs in (sessions last 24h) to their own empty account and
// reads it as "I got kicked" — cedarsmp, 2026-09-28: nine re-invites for a
// member who mostly still had access.
//
// Not signed and needn't be: the value is only a hint. login() re-checks it
// against ListMyAccounts for the user who just proved their password, so a
// forged or stale value (removed since, another user on this browser) just
// falls back to the home account. Survives logout on purpose — it's a
// preference, like a remembered tab.
const LAST_ACCOUNT_COOKIE = "ttk_last_acct";
const LAST_ACCOUNT_TTL_S = 180 * 24 * 60 * 60;

async function rememberAccount(userId: string, accountId: string): Promise<void> {
  (await cookies()).set(LAST_ACCOUNT_COOKIE, `${userId}.${accountId}`, {
    httpOnly: true,
    sameSite: "lax",
    path: "/",
    secure: process.env.NODE_ENV === "production",
    maxAge: LAST_ACCOUNT_TTL_S,
  });
}

// The remembered account for this user, if it isn't the home one and the user
// is still a member there; null otherwise. Never throws: any failure means
// "land in the home account", which is what login always did.
async function rememberedAccount(userId: string, homeAccountId: string): Promise<{ accountId: string; role: string } | null> {
  const raw = (await cookies()).get(LAST_ACCOUNT_COOKIE)?.value ?? "";
  const dot = raw.indexOf(".");
  if (dot <= 0 || raw.slice(0, dot) !== userId) return null;
  const accountId = raw.slice(dot + 1);
  if (!accountId || accountId === homeAccountId) return null;
  try {
    const target = (await listMyAccounts({ account: homeAccountId, userId })).find((a) => a.accountId === accountId);
    return target && target.role ? { accountId: target.accountId, role: target.role } : null;
  } catch {
    return null;
  }
}

// Deep links that must open in the HOME account even when another one is
// remembered: they arrive from outside the panel (CLI, README/developers
// links, the free-slot email, modpack CTAs, notifications) and act on the
// active account — a CLI login (/device hands off to cli-auth) and API keys
// mint account-wide keys, the wallet takes a card payment, a new server
// spends the balance, Earn submits for the account. The pages also name the
// active account (ActiveAccountNotice); this keeps a fresh login from
// starting there in someone else's. Every other `next` is usually the page
// the session expired on — middleware sends /dashboard itself as
// next=/dashboard — so it belongs to the account the user was working in.
const HOME_ONLY_NEXT = ["/dashboard/cli-auth", "/dashboard/api-keys", "/dashboard/wallet", "/dashboard/servers/new", "/dashboard/earn"];
function homeOnlyNext(next: string | null): boolean {
  if (!next) return false;
  const path = next.split(/[?#]/, 1)[0];
  return HOME_ONLY_NEXT.some((p) => path === p || path.startsWith(p + "/"));
}

// syncVerifiedCookieAction: the dashboard layout hides "Verify your email" once
// UserSecurity says the user has verified (lib/verifyBanner.ts) — typically on
// another device — but the cookie still says v=false, so every LivePoller tick
// would re-ask the API for the rest of the cookie's life. The layout mounts
// VerifiedCookieSync, which calls this once: it re-checks with the API and, only
// on a definite "verified", re-issues the cookie through the same
// markSessionVerified the /verify link uses (issued-at kept: no extra lifetime).
// It can only ever flip v to true for the signed-in user's own cookie.
export async function syncVerifiedCookieAction(): Promise<void> {
  const jar = await cookies();
  const token = jar.get(COOKIE)?.value;
  const s = readSession(token);
  if (!s || s.emailVerified || !s.userId) return;
  try {
    if ((await getUserSecurity(s.userId, s.accountId)).emailVerified !== true) return;
  } catch {
    return;
  }
  const refreshed = markSessionVerified(token);
  if (!refreshed) return;
  const issuedAt = decodeSessionPayload(refreshed)!.t;
  jar.set(COOKIE, refreshed, {
    httpOnly: true,
    sameSite: "lax",
    path: "/",
    secure: process.env.NODE_ENV === "production",
    maxAge: Math.max(1, Math.floor((issuedAt + SESSION_TTL_MS - Date.now()) / 1000)),
  });
}

// Fetch the user's current session epoch to bake into a fresh cookie.
// Best-effort: a probe failure mints a 0-epoch cookie, which the first revalidated
// op will simply force a re-login on (fail-safe, never blocks login).
async function currentUserEpoch(userId: string, accountId: string): Promise<number> {
  try {
    return (await getUserSecurity(userId, accountId)).sessionEpoch;
  } catch {
    return 0;
  }
}

export async function login(_prev: unknown, form: FormData): Promise<string> {
  const email = String(form.get("email") || "").trim();
  const password = String(form.get("password") || "");
  const ip = await clientIp();
  // Per-IP pre-block: an attacker hurting their own IP is fine.
  if (!rateLimit(`login:${ip}`, 10, 10 * 60 * 1000).ok) {
    return "Too many attempts. Try again in a few minutes.";
  }
  // Cap the key length (RFC 5321 max local+domain) so a long-email attacker can't
  // bloat bucket keys.
  if (email.length > 254) return "Invalid email or password";
  const emailKey = `login:email:${email.toLowerCase()}`;
  let accountId: string;
  let role: string;
  let emailVerified: boolean;
  let userId: string;
  // The address as the BACKEND knows it (canonical lowercase), which is not
  // necessarily the case the user typed — the session must carry the identity,
  // not the typing, or the panel shows one address while the account is another.
  let canonicalEmail: string;
  try {
    // Verify credentials FIRST (M-6): a CORRECT password must never be blocked by
    // the per-email failure bucket, so an attacker filling it with wrong guesses
    // (from rotating IPs) can't lock the victim out. The per-IP limit above is the
    // primary throttle; CAPTCHA is the longer-term per-email control.
    ({ accountId, role, emailVerified, userId, email: canonicalEmail } = await apiLogin(email, password));
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) {
      // Count the failed attempt. Only SUSTAINED failures for this email surface
      // the throttle message — a correct password (above) is never affected.
      if (!rateLimit(emailKey, 10, 10 * 60 * 1000).ok) {
        return "Too many attempts. Try again in a few minutes.";
      }
      return "Invalid email or password";
    }
    return "Login failed";
  }
  // Refuse to mint a cookie the panel itself will reject. session-edge.ts's
  // decodeSessionPayload treats u === "" as a pre-subuser token shape and
  // rejects it — so an empty userId here would produce a cookie that bounces
  // straight back to /login on the very next requireSession() call, with the
  // form re-rendered and no error shown (final-fix item 8). This should never
  // happen (the API always returns user_id on success) but if it ever does,
  // fail with a message rather than a silent redirect loop.
  if (!userId) {
    console.error("login: API returned no user id — refusing to mint an unusable session cookie");
    return "Login failed";
  }
  // Carry the real verified status from the AuthResponse so a verified user never
  // sees the spurious "verify your email" banner on a normal login. Bake in the
  // current per-user epoch so a later password change invalidates this cookie.
  // Home account (memberRole "owner") unless the user last chose another
  // account they still belong to — see LAST_ACCOUNT_COOKIE.
  const next = safeNext(String(form.get("next") ?? ""));
  const landing = (homeOnlyNext(next) ? null : await rememberedAccount(userId, accountId)) ?? { accountId, role: "owner" };
  await setSession(landing.accountId, canonicalEmail || email, role, emailVerified, await currentUserEpoch(userId, accountId), userId, landing.role);
  redirect(next ?? "/dashboard"); // OUTSIDE the try/catch — redirect() throws NEXT_REDIRECT
}

export async function signup(_prev: unknown, form: FormData): Promise<string> {
  const email = String(form.get("email") || "").trim();
  const password = String(form.get("password") || "");
  const referral = String(form.get("referral") ?? "");
  const referralOther = String(form.get("referralOther") ?? "");
  const source = referral === "other" ? referralOther : referral;
  // Inbound referral CODE (from ?ref= on /signup, carried via a hidden field) —
  // distinct from the "how did you hear about us" marketing `source` above. The
  // backend silently no-ops on an invalid/unknown/self code, so no validation
  // needed here beyond a defensive length cap.
  const referralCode = String(form.get("referral_code") ?? "").trim().slice(0, 32) || undefined;
  // Carried from /free's CTAs via ?intent=free -> AuthForm's hidden "intent"
  // field (Task A4, free-tier public funnel spec) — funnel telemetry only,
  // never validated/rejected: an unrecognized value just skips the extra track.
  const intent = String(form.get("intent") ?? "");
  // Carried from /free's "Join the waitlist" CTAs via ?waitlist=1 -> AuthForm's
  // hidden "waitlist" field (FIX 1, free-funnel review). Only meaningful
  // alongside intent === "free"; any other value is simply not "1" and skips
  // the auto-join below — no validation needed beyond the exact-match check.
  const waitlist = String(form.get("waitlist") ?? "");
  // First-touch campaign tags (AuthForm hidden fields, lib/utm.ts). The API
  // normalizes them and drops anything too long — it is the single judge, so
  // an oversized value is sent as "" here rather than cut into a valid one.
  const utmField = (k: string) => { const v = String(form.get(k) ?? "").trim(); return v.length > 256 ? "" : v; };
  const utm = { source: utmField("utm_source"), medium: utmField("utm_medium"), campaign: utmField("utm_campaign") };
  const ip = await clientIp();
  if (!rateLimit(`signup:${ip}`, 5, 60 * 60 * 1000).ok) {
    return "Too many sign-up attempts. Try again later.";
  }
  let accountId: string;
  let role: string;
  let emailVerified: boolean;
  let userId: string;
  // Canonical (lowercased) address as stored by the backend — see login above.
  let canonicalEmail: string;
  try {
    ({ accountId, role, emailVerified, userId, email: canonicalEmail } = await apiSignup(email, password, source || undefined, referralCode, utm));
  } catch (e) {
    // Shutdown mode (internal/api/shutdown.go): show the API's own message.
    if (e instanceof ApiError && /shutting down/i.test(e.message ?? "")) return e.message;
    if (e instanceof ApiError && e.status === 409) return EMAIL_TAKEN;
    // Signup's InvalidArgument has two causes (internal/api/authrpc.go): a
    // malformed address and a short password. Every 400 used to read as the
    // password one, so a typo'd email told the user to fix their password.
    if (e instanceof ApiError && e.status === 400) return /invalid email/i.test(e.message) ? INVALID_EMAIL : PASSWORD_TOO_SHORT;
    return "Sign-up failed";
  }
  // Refuse to mint a cookie the panel itself will reject — same guard as
  // login() above (final-fix item 8): decodeSessionPayload rejects u === "".
  if (!userId) {
    console.error("signup: API returned no user id — refusing to mint an unusable session cookie");
    return "Sign-up failed";
  }
  // Fresh signup is unverified (emailVerified === false); the banner
  // (build-flag-gated) prompts them to verify, and the /verify link re-sets the
  // session with emailVerified=true. Signup is always to the home account —
  // memberRole is "owner".
  await setSession(accountId, canonicalEmail || email, role, emailVerified, await currentUserEpoch(userId, accountId), userId, "owner");
  await trackServerEvent("signup"); // awaited but failure-safe; never throws
  const isFreeWaitlistSignup = intent === "free" && waitlist === "1";
  if (intent === "free") await trackServerEvent("signup-from-free");
  // Auto-join the free waitlist so /free's "one tap → we'll email you the
  // moment a slot opens" promise is actually true (FIX 1, free-funnel
  // review) — previously ?waitlist=1 was read nowhere and the user landed on
  // NO waitlist. Best-effort: a failure here must never break a signup that
  // already succeeded (autoJoinFreeWaitlist itself never throws). Land on the
  // create-server page (not /dashboard) so CreateServerForm's on-mount
  // waitlist check (FIX 1.3) can show the confirmation immediately — this is
  // the redirect target for anyone who TOOK the waitlist path, regardless of
  // whether the join RPC itself happened to succeed.
  if (isFreeWaitlistSignup) await autoJoinFreeWaitlist(accountId, userId);
  // Where to land, most specific first: the waitlist path (above); a deep link
  // the visitor arrived with (a modpack CTA, an invite — validated by
  // safeNext, same as login); a /free visitor goes straight to the create form
  // with Free picked (UI/UX wave 1 — the intent used to be dropped here).
  const next = safeNext(String(form.get("next") ?? ""));
  const dest = isFreeWaitlistSignup
    ? "/dashboard/servers/new"
    : next ?? (intent === "free" ? "/dashboard/servers/new?plan=free" : "/dashboard");
  redirect(dest); // OUTSIDE the try/catch — redirect() throws NEXT_REDIRECT
}

// Resolves the free region SERVER-SIDE (never trusts a client-picked region)
// from live availability, mirroring /free's own resolveEu: the first region
// reporting any total free capacity (freeSlotsTotal > 0), falling back to
// "eu" — the only free region shipped today — if none report capacity yet.
// joinFreeWaitlist is the same idempotent-insert call joinFreeWaitlistAction
// uses; the account is always the OWNER of the account it was just created
// for, so the RPC's owner-gate is satisfied. Never throws: a failure here
// (network blip, RPC error) must not break the signup that already
// succeeded — it's logged and swallowed, matching trackServerEvent's
// failure-safe idiom elsewhere in this file.
async function autoJoinFreeWaitlist(accountId: string, userId: string): Promise<void> {
  try {
    const { regions } = await getFreeAvailability();
    const region = regions.find(r => r.freeSlotsTotal > 0)?.region || "eu";
    await joinFreeWaitlist({ account: accountId, userId }, region);
  } catch (e) {
    console.error("signup: auto-join free waitlist failed", e);
  }
}

export async function logout(): Promise<void> {
  (await cookies()).delete(COOKIE);
  redirect("/login");
}

// Resend the email-verification link for the logged-in account. Rate-limited
// per-IP (3 / 10 min) so the mailer can't be used as a relay. The backend never
// enumerates: an unknown/already-verified email is a silent no-op there.
export async function resendVerificationAction(): Promise<{ ok?: boolean; error?: string }> {
  const s = await revalidatedSessionOrError(); // called from the layout's verify banner: see the helper
  if ("error" in s) return s;
  if (!rateLimit(`resend:${await clientIp()}`, 3, 600000).ok) {
    return { error: "Please wait before requesting another link." };
  }
  try {
    await resendVerification(s.email);
    return { ok: true };
  } catch {
    return { error: "Could not send right now. Try again shortly." };
  }
}

// Anti-enumeration copy: identical whatever the outcome (unknown email,
// rate-limited, backend error, or a real reset actually queued) — an attacker
// must never be able to distinguish "that email exists" from "it doesn't" by
// watching this response.
const FORGOT_NEUTRAL = "If that email exists, we've sent a reset link.";

// Logged-out flow (no session yet). Rate-limited two ways: per-IP (blunt cap
// on request volume) AND per-email (stops hammering one victim's inbox from
// rotating IPs) — mirrors the login per-IP/per-email split above. Both gates
// are checked-and-consumed via rateLimit before the API call; on ANY outcome
// (blocked, malformed email, API failure, or success) the SAME neutral string
// is returned so the UI can never leak which branch ran.
export async function requestReset(_prev: unknown, form: FormData): Promise<string> {
  const email = String(form.get("email") || "").trim();
  const ip = await clientIp();
  if (!rateLimit(`forgot:${ip}`, 5, 60 * 60 * 1000).ok) return FORGOT_NEUTRAL;
  // Cap key length like login's emailKey guard (RFC 5321 max) before bucketing.
  if (email && email.length <= 254) {
    const emailKey = `forgot:email:${email.toLowerCase()}`;
    if (rateLimit(emailKey, 3, 60 * 60 * 1000).ok) {
      try {
        await requestPasswordReset(email);
      } catch {
        // Swallow — the backend is itself anti-enumeration, but even a
        // transport error must not change what the user sees here.
      }
    }
  }
  return FORGOT_NEUTRAL;
}

// useActionState-shaped: returns "" on success (never reached — success
// redirects), an error string otherwise. Named with the Action suffix to
// avoid colliding with the imported `resetPassword` API call.
export async function resetPasswordAction(_prev: unknown, form: FormData): Promise<string> {
  const token = String(form.get("token") || "").trim();
  const password = String(form.get("password") || "");
  if (!token) return "This reset link is invalid or has expired.";
  if (password.length < 8) return "New password must be at least 8 characters.";
  try {
    await apiResetPassword(token, password);
  } catch (e) {
    if (e instanceof ApiError && (e.status === 400 || e.status === 401 || e.status === 404)) {
      return "This reset link is invalid or has expired.";
    }
    return "Could not reset the password right now. Try again shortly.";
  }
  redirect("/login"); // OUTSIDE the try/catch — redirect() throws NEXT_REDIRECT
}

// useActionState-shaped: returns "" on success, an error string otherwise.
// The current password is re-verified by the API; the session only scopes
// WHICH account is being changed (trusted-gateway pattern).
export async function changePasswordAction(_prev: unknown, form: FormData): Promise<string> {
  const s = await requireSession({ revalidate: true });
  if (!rateLimit(`chpw:${await clientIp()}`, 5, 600000).ok) {
    return "Too many attempts. Wait a few minutes.";
  }
  const current = String(form.get("current") ?? "");
  const next = String(form.get("new") ?? "");
  if (next.length < 8) return "New password must be at least 8 characters.";
  try {
    await apiChangePassword(callerOf(s), current, next);
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return "Current password is incorrect.";
    return "Could not change the password right now. Try again shortly.";
  }
  // The password change advanced the server-side epoch, so THIS cookie is now stale
  // too. Clear it so this device re-authenticates (and picks up the new epoch);
  // other devices' cookies are rejected on their next revalidated op (the epoch
  // check in requireSession({revalidate:true})). The profile page surfaces the
  // re-login prompt via this empty-string success.
  (await cookies()).delete(COOKIE);
  return "";
}

// useActionState-shaped: returns "" on success, an error string otherwise.
// Mirrors changePasswordAction's auth exactly: the account_id comes from the
// session (trusted-gateway), the current password is re-verified server-side.
// Success does NOT change the session — the live email only flips once the
// user clicks the confirmation link (confirmEmailChangeAction below), which
// bumps the session epoch and forces re-login everywhere.
export async function requestEmailChangeAction(_prev: unknown, form: FormData): Promise<string> {
  const s = await requireSession({ revalidate: true });
  if (!rateLimit(`emailchange:${s.accountId}`, 5, 60 * 60 * 1000).ok) {
    return "Too many attempts. Wait a while before trying again.";
  }
  const newEmail = String(form.get("newEmail") ?? "").trim();
  const currentPassword = String(form.get("currentPassword") ?? "");
  if (!newEmail) return "Enter a new email address";
  try {
    await apiRequestEmailChange(callerOf(s), newEmail, currentPassword);
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return "Current password is incorrect";
    if (e instanceof ApiError && e.status === 400) return "Enter a valid email address";
    if (e instanceof ApiError && e.status === 409) return "That email is already in use";
    return "Could not start the email change. Try again shortly.";
  }
  return "";
}

// Unauth (the token IS the auth, like verifyEmail/resetPassword) — consumed
// from /verify-email-change. ConfirmEmailChange is idempotent server-side
// (double-click / email-scanner prefetch safe), so calling it directly from
// the page's render is safe. grpc-gateway maps BOTH InvalidArgument (bad/expired
// token) and FailedPrecondition (email taken by someone else since the link was
// sent) to HTTP 400 — apiMessage() distinguishes them by the backend's own text.
export async function confirmEmailChangeAction(token: string): Promise<{ error?: string }> {
  if (!token) return { error: "This confirmation link is invalid or has expired." };
  try {
    await apiConfirmEmailChange(token);
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 400) {
      const msg = apiMessage(e) ?? "";
      if (/registered/i.test(msg)) return { error: "That email is now in use by another account." };
      return { error: "This confirmation link is invalid or has expired." };
    }
    return { error: "Could not confirm the email change. Try again shortly." };
  }
}

// Ownership predicate shared by every id-keyed action: the resource belongs to
// this session's account, OR the session is an admin (admins may operate on any
// server via the admin area).
function ownsOrAdmin(s: Session, resourceAccountId: string | undefined): boolean {
  return resourceAccountId === s.accountId || s.role === "admin";
}

// Bootstrap fetch for a server-scoped flow. GetServer is itself server-scoped, so
// the API requires x-account-id == the OWNER. The panel doesn't know the owner
// before fetching, so:
//   1. try with the SESSION account (correct for a normal owner);
//   2. if that 404s AND the session is an admin, resolve the owner via the admin
//      listing (which carries accountId) and retry with the owner account — this
//      keeps admin override working without weakening the API.
// The returned server's accountId is then threaded as the OWNER account into every
// subsequent server-scoped op, so both owner and admin paths satisfy the API check.
async function getServerForSession(id: string, s: Session) {
  try {
    return await getServer(id, callerOf(s));
  } catch (e) {
    if (e instanceof ApiError && e.status === 404 && s.role === "admin") {
      const rows = await adminListServers(callerOf(s));
      const owner = rows.find((r) => r.server.id === id)?.server.accountId;
      if (owner) return await getServer(id, { account: owner, userId: s.userId });
    }
    throw e;
  }
}

// Server actions are public POST endpoints, so requireSession() is the real
// auth gate here (middleware only checks cookie presence). The API does NOT
// scope id-keyed ops by account, so the panel must enforce ownership: fetch the
// server and verify it belongs to this session before acting.
//
// Start/Stop/Restart share powerTarget(): they are clicked from the server page,
// which during a control-plane outage keeps showing the last good read
// (lib/serverViewCache.ts) — with the user's unsaved Settings / editor text on
// it. A throw from the session probe or the server read sent that whole page to
// app/dashboard/error.tsx and unmounted the work; now an outage is an inline
// error in ServerControls and nothing runs (still fail-closed). A 404/403 and a
// definitive session verdict (redirect) behave exactly as before.
const CONTROL_PLANE_UNREACHABLE = "Can't reach TrueTick right now. Try again in a moment.";
const SERVER_READ_FAILED = "Couldn't load this server. Try again in a moment.";

async function powerTarget(id: string): Promise<{ caller: CallerCtx } | { error: string }> {
  const s = await revalidatedSessionOrError();
  if ("error" in s) return s;
  let srv: Awaited<ReturnType<typeof getServerForSession>>;
  try {
    srv = await getServerForSession(id, s);
  } catch (e) {
    // Next's own control flow (redirect/notFound) must never be swallowed.
    const digest = (e as { digest?: unknown } | null)?.digest;
    if (typeof digest === "string" && digest.startsWith("NEXT_")) throw e;
    if (e instanceof ApiError && e.status < 500 && e.status !== 408) throw e;
    // Kept visible to the operator: this used to reach error.tsx (and Sentry).
    console.error("powerTarget: server read failed", e);
    const outage = e instanceof ApiError || e instanceof TypeError; // 5xx/408, or fetch itself failed
    return { error: outage ? CONTROL_PLANE_UNREACHABLE : SERVER_READ_FAILED };
  }
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" }; // not yours
  return { caller: { account: srv.accountId ?? "", userId: s.userId } };
}

export async function startServerAction(id: string): Promise<{ error?: string }> {
  const t = await powerTarget(id);
  if ("error" in t) return t;
  const { caller } = t;
  try {
    await apiStart(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    revalidatePath("/dashboard");
    return {};
  } catch (e) {
    // Node-at-capacity -> ResourceExhausted -> HTTP 429. Show the honesty-invariant
    // message instead of a raw {"code":8} blob if a race slips past the UI gate.
    if (e instanceof ApiError && e.status === 429) return { error: "At capacity — we don't oversell. Try again shortly." };
    // Balance gate -> FailedPrecondition -> grpc-gateway HTTP 400. Surface the API's
    // own message ("top up your wallet to start this server", ADR-0020).
    if (e instanceof ApiError && e.status === 400) {
      const m = apiMessage(e);
      if (m) return { error: m };
    }
    return { error: "Could not start. Try again in a moment." };
  }
}

// Owner-facing rescue move (ADR-0073) — this is the control a capacity
// refusal on Start now offers. Ownership pattern copied exactly from
// startServerAction above, the action this one rescues: the API does NOT
// scope id-keyed ops by account, so the panel enforces it via
// getServerForSession + ownsOrAdmin before ever calling the RPC.
//
// The RPC (internal/api/ownermove.go: ownerMoveResolve) re-derives the target
// itself and answers with a SPECIFIC reason per refusal — already moving, no
// longer hibernated, the source node freed up, the cooldown, a hard blocker,
// or no node in the region has room right now — spread across three
// different HTTP statuses (FailedPrecondition/400, ResourceExhausted/429,
// Internal/500 — the same grpc-gateway mapping startServerAction's 429
// already relies on). Unlike startServerAction's fixed 429 text (which is
// always the ONE "node at capacity" meaning), this RPC's 429 does not have a
// single meaning, so a hard-coded sentence would misname most of its reasons.
// Surface apiMessage(e) regardless of status instead (mirrors
// resizeServerAction below) — the API's own wording is correct for every one
// of them.
//
// Never key any optimistic "moving" UI off this call's return value: the
// pipeline runs in the background on a detached context, and the immediate
// response's `moving` field is timing-dependent (the goroutine may not have
// taken servermove.Inflight's latch yet). revalidatePath below is the same
// "let the next fetch pick it up" pattern every other transitional state
// here already uses — no local state is set from the response.
export async function moveToNodeWithRoomAction(id: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await apiMoveToNodeWithRoom(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    revalidatePath("/dashboard");
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not move it. Try again in a moment." };
  }
}

// Owner-facing region change (ADR-0079, task 11) — same ownership pattern as
// moveToNodeWithRoomAction above: the API does NOT scope id-keyed ops by
// account, so the panel enforces it via getServerForSession + ownsOrAdmin
// before ever calling the RPC. ChangeServerRegion is additionally
// owner-RANKED on the API side (requireMemberOf(..., "owner")), so a member
// or limited caller reaches the RPC and gets its own refusal back here.
//
// Every refusal on this path names a specific, actionable reason (already
// there, still moving, cooldown, no room in the target region, a hard
// blocker) — same reasoning as moveToNodeWithRoomAction: surface the API's
// own sentence via apiMessage(e) rather than inventing a fallback per status.
export async function changeServerRegionAction(id: string, region: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await apiChangeServerRegion(id, region, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    revalidatePath("/dashboard");
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not change the region. Try again in a moment." };
  }
}

// Owner-facing rename (ADR-0083) — same ownership pattern as
// changeServerRegionAction above: the API does NOT scope id-keyed ops by
// account, so the panel enforces it via getServerForSession + ownsOrAdmin
// before ever calling the RPC. RenameServer is additionally owner-gated on
// the API side (canOwnerRename — platform admin, or owner-member with
// serverRenameOwnerEnabled on), so any other caller reaches the RPC and gets
// its own refusal back here. On success the id changes, so the caller
// navigates to the NEW id — revalidatePath is called for both.
export async function renameServerAction(id: string, newName: string): Promise<{ error?: string; newId?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  const name = newName.trim();
  if (!isValidServerName(name)) return { error: "Use 1–63 lower-case letters, digits and hyphens, not starting or ending with a hyphen." };
  try {
    const renamed = await apiRenameServer(id, name, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    revalidatePath(`/dashboard/servers/${renamed.id}`);
    revalidatePath("/dashboard");
    return { newId: renamed.id };
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not rename the server. Try again in a moment." };
  }
}

// Live availability for the rename field. The server's own former name is
// available TO IT (a return into its own hold), which only the redirect id
// reveals — and the API sets that only for a caller who can see the server.
// requireSession() WITHOUT revalidate (web/lib/session.ts:95) is right for
// this read: it mutates nothing.
//
// fix round 1, I1: LookupServerName is account-scoped on the API side, and it
// must be scoped to the SERVER's account (getServerForSession + ownsOrAdmin,
// same pattern renameServerAction uses) — not the caller's own session
// account. An admin's session.accountId is the admin's own account, not the
// customer's; calling lookupServerName with it made "own hold" checks (and
// therefore the "return to my own former name" case) silently wrong for
// every admin, the only people who see this card while the owner flag is off
// (the default).
//
// fix round 2, N1: getServerForSession itself can throw (a 404, a network
// blip) — this is a background availability check fired on every keystroke,
// not a page load, so a thrown error must not surface as a rejected server
// action. Both it and the ownership check now live INSIDE the try, so any
// failure of either — including the id simply not existing — answers
// {available:false, reason:"unknown"} exactly like a failed lookupServerName
// call already did, instead of throwing.
export async function checkServerNameAction(id: string, name: string): Promise<{ available: boolean; reason: string }> {
  const s = await requireSession();
  const n = name.trim();
  if (!isValidServerName(n)) return { available: false, reason: "invalid" };
  // M8: the field is for a NEW name — the server's own current name is never
  // a valid answer to type into it.
  if (n === id) return { available: false, reason: "same" };
  try {
    const srv = await getServerForSession(id, s);
    if (!ownsOrAdmin(s, srv.accountId)) return { available: false, reason: "unknown" };
    const r = await lookupServerName(n, { account: srv.accountId ?? "", userId: s.userId });
    if (!r.available && r.reason === "held" && r.redirectId === id) return { available: true, reason: "" };
    return { available: r.available, reason: r.reason };
  } catch {
    return { available: false, reason: "unknown" };
  }
}

export async function stopServerAction(id: string): Promise<{ error?: string }> {
  const t = await powerTarget(id);
  if ("error" in t) return t;
  const { caller } = t;
  try {
    await apiStop(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    revalidatePath("/dashboard");
    return {};
  } catch {
    // transitional state or control-plane hiccup — show a message, never crash the page
    return { error: "Could not stop. Try again in a moment." };
  }
}

export async function restartServerAction(id: string): Promise<{ error?: string }> {
  const t = await powerTarget(id);
  if ("error" in t) return t;
  const { caller } = t;
  try {
    await apiRestart(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    revalidatePath("/dashboard");
    return {};
  } catch (e) {
    // Node-at-capacity -> ResourceExhausted -> HTTP 429 (mirrors startServerAction).
    if (e instanceof ApiError && e.status === 429) return { error: "At capacity — we don't oversell. Try again shortly." };
    // FailedPrecondition -> grpc-gateway HTTP 400 covers several distinct
    // gates (not-running, frozen, moving, ...) — surface the API's OWN
    // message (mirrors startServerAction) instead of hard-coding one of
    // them: a hard-coded "needs a running server" text was wrong for every
    // OTHER 400 case, e.g. lying to the client during a node move (task 5
    // review finding 3).
    if (e instanceof ApiError && e.status === 400) {
      const m = apiMessage(e);
      if (m) return { error: m };
    }
    return { error: "Could not restart. Try again in a moment." };
  }
}

// Guided create mode's rules slot (spec 2026-09-22 §4.4). Allow-listed here so
// a tampered form can't smuggle other values; the API validates again
// (internal/serverprops). No pvp on purpose: on 26.x the property no longer
// turns PvP off (spec §11), so the panel never sends it.
const CREATE_GAMEMODES = new Set(["survival", "creative", "adventure"]);
const CREATE_DIFFICULTIES = new Set(["peaceful", "easy", "normal", "hard"]);

export async function createServerAction(_prev: unknown, form: FormData): Promise<string> {
  const s = await requireSession({ revalidate: true });
  const ramMb = Number(form.get("ramMb") || 0);
  const type = String(form.get("type") || "PAPER");
  const version = String(form.get("version") || "1.20.6");
  const planRaw = String(form.get("plan") || "metered");
  // Three-way whitelist — "free" must pass through as-is (NOT collapse to
  // metered); anything else falls back to metered (honest default).
  const plan: "metered" | "flat" | "free" =
    planRaw === "free" ? "free" : planRaw === "flat" ? "flat" : "metered";
  const modpackPlatform = String(form.get("modpackPlatform") || "");
  const modpackRef = String(form.get("modpackRef") || "");
  const modpackVersion = String(form.get("modpackVersion") || "");
  const motd = String(form.get("motd") || "").trim();
  const levelType = String(form.get("levelType") || "").trim();
  const levelSeed = String(form.get("levelSeed") || "").trim();
  const generatorSettings = String(form.get("generatorSettings") || "").trim();
  const region = String(form.get("region") || "na");
  const properties: Record<string, string> = {};
  if (levelType) properties["level-type"] = levelType;
  if (levelSeed) properties["level-seed"] = levelSeed;
  if (generatorSettings) properties["generator-settings"] = generatorSettings;
  const gamemode = String(form.get("gamemode") || "");
  if (CREATE_GAMEMODES.has(gamemode)) properties["gamemode"] = gamemode;
  const difficulty = String(form.get("difficulty") || "");
  if (CREATE_DIFFICULTIES.has(difficulty)) properties["difficulty"] = difficulty;
  if (String(form.get("hardcore") || "") === "true") properties["hardcore"] = "true";
  const modded = modpackPlatform !== "" || ["FORGE", "NEOFORGE", "FABRIC"].includes(type);
  if (modpackPlatform && (!modpackRef || !modpackVersion)) return "Pick a modpack and its version";
  // Free-tier shape gates — mirrors internal/api/service.go's CreateServer
  // checks (errFreeType/errFreeRAM), run BEFORE the API call so an invalid
  // free+modded or free+wrong-RAM combo never reaches the backend.
  if (plan === "free") {
    if (modded) return "Free plan supports Paper, Purpur or Vanilla. Switch to metered for mods or modpacks.";
    if (ramMb !== 2048) return "Free plan is fixed at 2048 MB RAM.";
  }
  if (modded && ramMb < 4096) return "Modded servers need at least 4096 MB RAM";
  if (!(ramMb > 0)) return "RAM must be > 0";
  const motdErr = validateMotd(motd); if (motdErr) return motdErr;
  const label = parseLabel(String(form.get("hostname") || ""));
  if (!label) return "Hostname must contain letters or numbers";
  if (isReservedLabel(label)) return "That name is reserved. Pick another.";
  const id = label;
  // Full public name (e.g. <label>.truetick.gg) — the wake-proxy matches the MC
  // handshake against this exact string. DOMAIN unset (dev) -> bare label.
  const hostname = serverHostname(label, process.env.DOMAIN);
  try {
    await createServer({ id, hostname, container: `mc_${id}`, addr: "", ramMb, accountId: s.accountId, type, version, plan, modpackPlatform, modpackRef, modpackVersion, motd, properties, region }, callerOf(s));
  } catch (e) {
    // the id is derived from the hostname and is the server PK — a collision (or any
    // backend error) must show a friendly message, not crash with a raw 500 overlay.
    // AlreadyExists -> 409: the backend sends this ONLY for an actual id collision.
    // Shutdown mode (internal/api/shutdown.go): show the API's own message.
    if (e instanceof ApiError && /shutting down/i.test(e.message ?? "")) return e.message;
    if (e instanceof ApiError && e.status === 409) return "That name is taken. Try another hostname.";
    if (e instanceof ApiError && e.status === 400) {
      // FailedPrecondition from backend maps to HTTP 400; "modpack hosting …" (a
      // node without the CF rail), "verify your email" (errFreeEmailUnverified),
      // "free plan is not available" (errFreeRegionUnavailable), and generic
      // "region unavailable" all arrive this way. Order matters: the free-specific
      // checks run BEFORE the generic region/modpack fallbacks below because their
      // messages also contain the generic words ("region", "unavailable").
      const msg = (e.message ?? "").toLowerCase();
      if (msg.includes("modpack")) {
        return "Modpack hosting is not available in this region yet. Pick another region.";
      }
      if (msg.includes("verify your email")) {
        return "Verify your email to create a free server. Check your inbox.";
      }
      if (msg.includes("free plan is not available")) {
        return "Free isn't available in this region yet. Pick another region.";
      }
      if (msg.includes("region") || msg.includes("unavailable")) {
        return "That region is unavailable. Pick another.";
      }
      return "That name is invalid. Try another hostname.";
    }
    // ResourceExhausted -> 429: per-account server cap, node low on disk (ADR-0020),
    // OR one of two free-tier gates — errFreeOneServer (one free server per
    // account) or errFreePoolFull (Task B2 create-time existence cap on the
    // region's free_pool_cores budget, internal/api/service.go) — each needs
    // its own honest copy, not "top up".
    if (e instanceof ApiError && e.status === 429) {
      const msg = (e.message ?? "").toLowerCase();
      if (msg.includes("one free server")) {
        return "You already have a free server. Delete it or switch it to a paid plan to create another.";
      }
      // Matched on a short, stable substring — see errFreePoolFull const in
      // internal/api/service.go. The friendly copy returned here deliberately
      // keeps the "free pool is full" fragment: CreateServerForm re-matches
      // this same substring to render the "Join the waitlist" CTA (Task B6)
      // instead of this plain string. Known fragile FE↔BE coupling (free-tier
      // spec §16) — if this text changes, keep the FE's match in sync.
      if (msg.includes("free pool is full")) {
        return "The free pool is full right now. Join the waitlist and we'll email you when a slot opens.";
      }
      return "Server limit reached or node low on disk. Delete a server or top up.";
    }
    return "Something failed on our side, so the server wasn't created. Try again in a moment.";
  }
  // Outcome event, free plan only (funnel: view -> signup -> free-create -> convert-to-paid,
  // Task A4). Awaited but failure-safe like the signup track above; never blocks the redirect.
  if (plan === "free") await trackServerEvent("free-create-success", "/dashboard/servers/new");
  redirect(`/dashboard/servers/${id}`); // OUTSIDE the try — redirect throws NEXT_REDIRECT
}

// Plan switch blocks running/starting/stopping: the guard here mirrors the API's FailedPrecondition
// (a server in a transitional state or running must settle its current plan's charges before switching).
export async function setServerPlanAction(id: string, plan: "metered" | "flat"): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  if (["running", "starting", "stopping"].includes(srv.state)) return { error: "Stop the server first" };
  const wasFree = srv.plan === "free"; // capture BEFORE the call — setServerPlan mutates it
  try {
    await setServerPlan(id, plan, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    // Outcome event: free -> paid conversion (funnel: view -> signup -> free-create ->
    // convert-to-paid, Task A4). Only fires when the source plan was free; a metered<->flat
    // switch is never a free-tier conversion. Awaited but failure-safe, never blocks the response.
    if (wasFree) await trackServerEvent("free-to-paid-conversion", `/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    // grpc-gateway maps FailedPrecondition -> 400; surface the API's own wording
    // (ADR-0055's "turn off Bedrock crossplay..." / "remove the external backend
    // port..." guards) instead of swallowing it into a generic message — mirrors
    // updateServerVersionAction below (branch-review Finding 2, 2026-07-28: both
    // strings were unreachable before this fix).
    if (e instanceof ApiError && e.status === 400) return { error: apiMessage(e) ?? "Could not change plan" };
    return { error: "Could not change plan" };
  }
}

// grpc-gateway error bodies are JSON: {"code":N,"message":"...",...}. Pull the
// human-readable message out so the UI can surface the API's own wording (e.g.
// the modded-RAM floor) instead of a generic fallback.
function apiMessage(e: ApiError): string | undefined {
  try {
    const m = JSON.parse(e.message)?.message;
    return typeof m === "string" && m !== "" ? m : undefined;
  } catch {
    return undefined;
  }
}

// Version/core change mirrors setServerPlanAction: same ownership + transitional
// gate (the API enforces both again under its per-server lock — these checks just
// produce friendly messages). Modpack-managed servers are refused: the modpack
// manifest pins their loader+version.
export async function updateServerVersionAction(id: string, type: string, version: string): Promise<{ error?: string; pending?: true }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  if (["running", "starting", "stopping"].includes(srv.state)) return { error: "Stop the server first" };
  if (srv.modpackPlatform) return { error: "Version is managed by the modpack" };
  try {
    await updateServerVersion(id, type, version, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    // grpc-gateway maps InvalidArgument AND FailedPrecondition -> 400; surface the
    // API's message (e.g. "modded servers need at least 4096 MB RAM") when present.
    if (e instanceof ApiError && e.status === 400) return { error: apiMessage(e) ?? "Could not change version" };
    // The change snapshots the server's files first (R-N4 B8) and, on a large
    // server, outlives the request: the API answers 504 and finishes on its
    // own, as a restore does. Its outcome is in the server's activity log.
    if (e instanceof ApiError && e.status === 504) {
      revalidatePath(`/dashboard/servers/${id}`);
      return { pending: true };
    }
    if (e instanceof ApiError && e.status === 408) return { error: WORLD_CHANGE_NO_ANSWER };
    return { error: "Could not change version" };
  }
}

// Alert webhook: pre-validate the Discord prefix here (same rule as the API's
// InvalidArgument check) so the user gets a friendly message, not a raw 400.
// We only ever POST alerts to Discord — SSRF containment, mirrored server-side.
export async function setServerAlertWebhookAction(id: string, url: string): Promise<{ error?: string }> {
  const s = await revalidatedSessionOrError(); // ServerSettings.handleSave can't absorb a throw: see the helper
  if ("error" in s) return s;
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  const u = url.trim();
  if (
    u !== "" &&
    !u.startsWith("https://discord.com/api/webhooks/") &&
    !u.startsWith("https://discordapp.com/api/webhooks/")
  ) {
    return { error: "Must be a Discord webhook URL (https://discord.com/api/webhooks/…)" };
  }
  try {
    await setServerAlertWebhook(id, u, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch {
    return { error: "Could not save webhook" };
  }
}

// In-game description (MOTD). Pre-validate with the shared rule so the user
// gets a friendly message, not a raw 400; the API enforces the same rule.
export async function setServerMotdAction(id: string, motd: string): Promise<{ error?: string }> {
  const s = await revalidatedSessionOrError(); // ServerSettings.handleSave can't absorb a throw: see the helper
  if ("error" in s) return s;
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  const m = motd.trim();
  const invalid = validateMotd(m);
  if (invalid) return { error: invalid };
  try {
    await setServerMotd(id, m, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 400) {
      const msg = apiMessage(e);
      if (msg) return { error: msg };
    }
    return { error: "Could not save description" };
  }
}

// Extra ports — add a port binding (metered or flat; free is refused server-side).
export async function addServerPortAction(id: string, proto: "tcp" | "udp", containerPort: number, label: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  if (proto !== "tcp" && proto !== "udp") return { error: "Protocol must be TCP or UDP" };
  if (!Number.isInteger(containerPort) || containerPort < 1 || containerPort > 65535) return { error: "Container port must be 1..65535" };
  try {
    await addServerPort(id, proto, containerPort, label.trim(), caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && (e.status === 400 || e.status === 412)) {
      const msg = apiMessage(e);
      if (msg) return { error: msg };
    }
    return { error: "Could not add port" };
  }
}

// Extra ports — remove a port binding (metered or flat).
export async function removeServerPortAction(id: string, slot: number): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await removeServerPort(id, slot, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch {
    return { error: "Could not remove port" };
  }
}

// Custom domains (2026-09-08-custom-domains) — owner-only server-side
// (requireMemberOf(..., "owner"), internal/api/domains.go — a STRICTER gate
// than extra ports/bedrock above, which only require ownServer's per-server
// "limited" membership): claiming or releasing a domain changes the server's
// PUBLIC ADDRESS, which the design reserves to the account owner. The 403
// branch (mirrors resetServerWorldAction/setNetworkAuthModeAction below) is
// therefore load-bearing here, not copy-paste boilerplate: a "limited"
// member's ownServer check passes, so a 403 for this pair specifically means
// the ROLE gate refused them, and the honest message says so instead of a
// vague "could not add domain". The 400/409/412 branch surfaces the
// backend's own wording for the other refusals ("that domain is already
// claimed", "custom domains need a paid plan", "verify your email to add a
// custom domain").
export async function addServerDomainAction(id: string, domain: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await addServerDomain(id, domain.trim(), caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 403) return { error: apiMessage(e) ?? "Owner only" };
    if (e instanceof ApiError && (e.status === 400 || e.status === 409 || e.status === 412)) {
      const msg = apiMessage(e);
      if (msg) return { error: msg };
    }
    return { error: "Could not add domain" };
  }
}

export async function removeServerDomainAction(id: string, domain: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await removeServerDomain(id, domain, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 403) return { error: apiMessage(e) ?? "Owner only" };
    if (e instanceof ApiError && (e.status === 400 || e.status === 409 || e.status === 412)) {
      const msg = apiMessage(e);
      if (msg) return { error: msg };
    }
    return { error: "Could not remove domain" };
  }
}

// Bedrock crossplay one-click — flips the bedrock_crossplay flag (itzg
// PLUGINS install of Geyser + Floodgate) + 19132/udp port atomically
// (flat-only on enable; disable always allowed, mirrors RemoveServerPort).
// Same ownership gate as the other server-scoped actions above.
export async function setBedrockCrossplayAction(id: string, enabled: boolean): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await setBedrockCrossplay(caller, id, enabled);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && (e.status === 400 || e.status === 412)) {
      const msg = apiMessage(e);
      if (msg) return { error: msg };
    }
    return { error: enabled ? "Could not enable Bedrock crossplay" : "Could not disable Bedrock crossplay" };
  }
}

// External backend one-click — flips the external_backend_port flag (a
// deterministic PUBLIC port an external Velocity/BungeeCord proxy on another
// host dials to reach this server directly, internal/api/externalbackend_rpc.go)
// (flat-only + Paper-family on enable; disable always allowed). Same ownership
// gate as the other server-scoped actions above.
export async function setExternalBackendAction(id: string, enabled: boolean): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await setExternalBackend(caller, id, enabled);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && (e.status === 400 || e.status === 412)) {
      const msg = apiMessage(e);
      if (msg) return { error: msg };
    }
    if (e instanceof ApiError && e.status === 429) {
      return { error: "No free external backend port on this node. Contact support." };
    }
    return { error: enabled ? "Could not enable external backend" : "Could not disable external backend" };
  }
}

// Public status page opt-in (+ optional connect-address exposure).
export async function setPublicStatusAction(id: string, enabled: boolean, showAddress: boolean): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await setPublicStatus(id, enabled, showAddress, caller);
    return {};
  } catch {
    return { error: "Could not update public status" };
  }
}

// Disables join-triggered wake without affecting manual starts or idle sleep.
export async function setWakeOnJoinAction(id: string, enabled: boolean): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await setWakeOnJoin(id, enabled, caller);
    return {};
  } catch {
    return { error: "Could not update wake-on-join" };
  }
}

// Self-service RAM resize (ADR-0045). Backend refusals (balance, capacity,
// account ceiling) carry honest text — surface it verbatim.
export async function resizeServerAction(id: string, ramMb: number, expectedProrationMicros?: number): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await resizeServerRam(id, ramMb, caller, expectedProrationMicros);
    revalidatePath(`/dashboard/servers/${id}`);
    revalidatePath("/dashboard");
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not resize. Try again in a moment." };
  }
}

export async function getResizeQuoteAction(id: string, ramMb: number): Promise<{ quote?: ResizeQuote; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    return { quote: await getResizeQuote(id, ramMb, caller) };
  } catch {
    return { error: "Could not load a quote" };
  }
}

// This server's price on each paid plan, for PlanSwitch's confirm dialog: the
// same config-backed, discount-applied quote the Resources pane renders, asked
// at the size the server already has. GetResizeQuote refuses that as a resize
// (allowed=false) but prices it anyway — its documented contract
// (internal/api/resize.go). Owner-only, like the switch it prices; returns only
// the four numbers the dialog needs. The quote is bounded by
// PLAN_PRICE_QUOTE_TIMEOUT_MS (lib/plan.ts says why): a quote stuck on a
// node's capacity has to end this action, not hold the tab's queue behind it.
export async function getPlanPriceAction(id: string): Promise<{ price?: { ramMb: number; hourlyMicros: number; dailyMicros: number; discountBps: number }; error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  if (!srv.ramMb) return { error: "Could not load the price" };
  try {
    const q = await getResizeQuote(id, srv.ramMb, caller, PLAN_PRICE_QUOTE_TIMEOUT_MS);
    return { price: { ramMb: srv.ramMb, hourlyMicros: q.hourlyMicros, dailyMicros: q.dailyMicros, discountBps: q.discountBps } };
  } catch {
    return { error: "Could not load the price" };
  }
}

// properties is a patch (SetServerProperties merges it; "" clears a key).
// idleTimeoutMinutes null = unchanged: the value stored right now is carried
// through rather than the page's copy. The timer is always sent: a control
// plane from before the 2026-09-23 fix (B08 review, I3) writes it on every
// call, so leaving it out there would reset it to the default.
export async function setServerPropertiesAction(
  id: string,
  properties: Record<string, string>,
  idleTimeoutMinutes: number | null,
): Promise<{ error?: string }> {
  const s = await revalidatedSessionOrError(); // ServerSettings.handleSave can't absorb a throw: see the helper
  if ("error" in s) return s;
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  const idle = idleTimeoutMinutes ?? srv.idleTimeoutMinutes ?? 0;
  if (idle < 0 || idle > 1440) return { error: "Idle timeout must be 0–1440 minutes" };
  try {
    await setServerProperties(id, properties, idle, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 400) return { error: apiMessage(e) ?? "Invalid settings" };
    return { error: "Could not save settings" };
  }
}

export async function resetServerWorldAction(id: string): Promise<{ error?: string; pending?: true }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await resetServerWorld(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 403) return { error: apiMessage(e) ?? "Owner only" };
    if (e instanceof ApiError && (e.status === 400 || e.status === 412)) return { error: apiMessage(e) ?? "Stop the server before resetting its world" };
    // The reset snapshots the server's files first (R-N4 B7) and, on a large
    // world, outlives the request: the API answers 504 and finishes on its
    // own, as a restore does. Its outcome is in the server's activity log.
    if (e instanceof ApiError && e.status === 504) {
      revalidatePath(`/dashboard/servers/${id}`);
      return { pending: true };
    }
    if (e instanceof ApiError && e.status === 408) return { error: WORLD_CHANGE_NO_ANSWER };
    return { error: "Could not reset world" };
  }
}

export async function deleteServerAction(id: string): Promise<{ error?: string }> {
  // Destructive: revalidate so a stale cookie (e.g. after a password change on
  // another device) can't delete a server until the user re-authenticates.
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await deleteServer(id, caller);
  } catch (e) {
    // A refusal (a proxy anchoring a network, a server mid-move, owner-only)
    // never succeeds on retry — show the API's reason, not "try again".
    if (e instanceof ApiError && (e.status === 400 || e.status === 403 || e.status === 409 || e.status === 412)) {
      return { error: apiMessage(e) ?? "Could not delete" };
    }
    return { error: "Could not delete. Try again in a moment." };
  }
  revalidatePath("/dashboard");
  redirect("/dashboard"); // OUTSIDE the try — redirect() throws NEXT_REDIRECT
}

export async function runCommandAction(id: string, command: string): Promise<{ output?: string; delivery?: string; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const r = await runCommand(id, command, caller);
    return { output: r.output, delivery: r.delivery };
  } catch (e) {
    // grpc-gateway maps BOTH InvalidArgument and FailedPrecondition -> 400, so we
    // can't distinguish by status. The UI disables the console unless running, so a
    // 400 here is practically a blocked/empty command.
    if (e instanceof ApiError && e.status === 400) return { error: "Command not allowed (use the Stop/Restart buttons)" };
    return { error: "Command failed" };
  }
}

// Ownership gate for file ops: the API does NOT scope file RPCs by account, so
// the panel must verify the server belongs to this session before touching its
// files — a user must never reach another account's data dir.
async function ownedServer(id: string): Promise<{ srv: Server; caller: CallerCtx }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) throw new Error("not yours");
  return { srv, caller };
}
export async function listFilesAction(id: string, path: string): Promise<{ entries?: FileEntry[]; error?: string }> {
  try { const { srv, caller } = await ownedServer(id); return { entries: await listFiles(id, path, caller) }; }
  catch { return { error: "Could not list files" }; }
}
export async function readFileAction(id: string, path: string): Promise<{ content?: string; truncated?: boolean; error?: string }> {
  try { const { srv, caller } = await ownedServer(id); return await readFile(id, path, caller); }
  catch { return { error: "Could not read file" }; }
}
export async function getServerLogsAction(id: string, cursor = "", tail = 500): Promise<{ lines?: string[]; cursor?: string; containerMissing?: boolean; error?: string }> {
  try {
    const { srv, caller } = await ownedServer(id);
    return await getServerLogs(id, caller, cursor, tail);
  } catch {
    return { error: "Could not load logs" };
  }
}

// Admin forensics log poller: requireSession(revalidate) + explicit role check (server
// actions are public POST endpoints — never trust the page that rendered the form).
// Revalidating re-reads the live role+epoch, so a demoted admin/staff or a stale
// cookie is rejected here even though the page was rendered earlier from a valid
// cookie. READ-ONLY (AdminGetServerLogs, gated on requireStaff on the backend) —
// this is the one admin action gated on canSeeAdminArea instead of the
// `s.role !== "admin"` literal every mutating admin action below carries: a staff
// viewer of admin/servers/[id] renders AdminLogTail (design keeps Logs visible for
// staff), and gating this action to admin-only left that pane polling forever with
// no signal (AdminLogTail swallows { error } by design — see its own comment).
// Scopes to the admin's own session account_id; the API does the actual
// role/ownership check against the target server (admins/staff may read any
// account's). Wrapped in try/catch (like getServerLogsAction) so a transient
// backend error degrades to { error } instead of throwing and crashing the 3s poller.
export async function adminServerLogsAction(serverId: string, cursor: string): Promise<{ lines?: string[]; cursor?: string; containerMissing?: boolean; error?: string }> {
  const s = await revalidatedSessionOrError();
  if ("error" in s) return s;
  if (!canSeeAdminArea(s.role)) return { error: "Not allowed" };
  try {
    return await adminGetServerLogs(serverId, cursor, callerOf(s));
  } catch {
    return { error: "Could not load logs" };
  }
}
// C1 (whole-branch review): grpc-gateway maps FailedPrecondition -> HTTP 400,
// same as InvalidArgument — internal/api/files.go's fileErr returns
// FailedPrecondition/nodeUpdatingText for an old agent's Unimplemented
// (control-plane ships before agents, docs/ops/deploy.md) and
// FailedPrecondition/ErrServerMovingBusyText during a node move, alongside
// the actually-oversized/invalid-path InvalidArgument cases. Every 400 this
// call can produce already carries canonical, tenant-safe text — surface it
// via apiMessage (same helper setServerPlanAction/updateServerVersionAction
// already use for their own FailedPrecondition->400 cases) instead of
// bucketing every 400 into "File too large or invalid path": before this,
// an owner hitting either mid-deploy was told their edit was rejected for
// SIZE, which had nothing to do with what actually happened.
export async function writeFileAction(id: string, path: string, content: string): Promise<{ ok?: boolean; error?: string }> {
  try { const { srv, caller } = await ownedServer(id); await writeFile(id, path, content, caller); return { ok: true }; }
  catch (e) {
    if (e instanceof ApiError && e.status === 400) return { error: apiMessage(e) ?? "File too large or invalid path" };
    return { error: "Could not save" };
  }
}
// CreateFile's own action (S2b-2c Task 3) — the "New File" flow's exclusive-
// create call, NOT a copy-paste of writeFileAction. writeFileAction stays
// exactly what it is: Save's overwrite (FileEditor.tsx), which is its whole
// job. This one is 409 = files.ErrDestinationExists (CreateFile's own
// AlreadyExists — internal/api/files.go), the server-side backstop for
// whatever the panel's own live nameTakenError refusal (lib/useFileMutations.ts,
// reading a listing snapshot) cannot see: a race, a stale listing, a filter,
// or a caller that reaches this RPC directly. Mirrors renameFileAction/
// copyFileAction's own 409 mapping just below — surfacing the API's own
// destinationExistsText instead of collapsing to writeFileAction's flat
// "Could not save", which would say nothing about what actually happened.
//
// 400 shares writeFileAction's C1 fix just above, for the same reason
// (FailedPrecondition -> 400 too) — apiMessage first, the bucket text only
// as a fallback when the body carries no parseable message.
export async function createFileAction(id: string, path: string, content: string): Promise<{ ok?: boolean; error?: string }> {
  try { const { srv, caller } = await ownedServer(id); await createFile(id, path, content, caller); return { ok: true }; }
  catch (e) {
    if (e instanceof ApiError && (e.status === 409 || e.status === 400)) {
      return {
        error: apiMessage(e) ?? (e.status === 409
          ? "Could not create: the destination can't be replaced this way"
          : "File too large or invalid path"),
      };
    }
    return { error: "Could not create" };
  }
}
export async function deleteFileAction(id: string, path: string): Promise<{ ok?: boolean; error?: string }> {
  try { const { srv, caller } = await ownedServer(id); await deleteFile(id, path, caller); return { ok: true }; }
  catch { return { error: "Could not delete" }; }
}
// Measures what a recursive delete would destroy. A failure returns { error }
// and the caller must NOT fall back to a guess: the dialog says it could not
// measure and demands the folder name instead.
export async function statPathAction(id: string, path: string): Promise<{ stat?: PathStat; error?: string }> {
  try { const { srv, caller } = await ownedServer(id); return { stat: await statPath(id, path, caller) }; }
  catch { return { error: "Could not measure this folder" }; }
}
// 409 here means files.ErrDestinationExists (internal/api/files.go's fileErr
// maps it to AlreadyExists -> 409). TWO distinct triggers share this code
// (see destinationExistsText, internal/api/files.go) — a type mismatch on
// either side of a pre-existing collision (the common case; for Rename this
// no longer includes dir onto an existing EMPTY dir, which is POSIX-legal
// and now succeeds — whole-branch review, Important 4), or (Copy only) a
// plain file racing into a destination its own Stat believed absent. The
// message text is deliberately cause-neutral (destinationExistsText, not "a
// folder is on one side" — that would be false for the race trigger and, as
// of the narrowing above, imprecise for Rename's own type-mismatch case
// too), matching web/test/file-mutation-actions.test.ts's own assertion
// verbatim. lib/useFileMutations.ts's dirCollisionError refuses the first
// trigger live, before the dialog can even be confirmed — but only the
// STRICTER shape (it refuses dir-onto-empty-dir too, since it cannot tell
// empty from non-empty off a listing snapshot; see that file's own comment
// on the asymmetry), and that live guard reads a listing snapshot besides —
// a filter, a stale reload, or the tenant's own server process changing the
// folder between renders can all let a value through that collides by the
// time this call actually runs, and it cannot see the second trigger (a
// race) at all. Before this, every failure here collapsed to the same
// generic "Could not rename" / "Could not copy", so the one time the
// backend had something honest and specific to say (apiMessage(e)), the
// owner never saw it — same class as writeFileAction's 400 handling above,
// applied to the collision this case is actually about.
export async function renameFileAction(id: string, from: string, to: string): Promise<{ ok?: boolean; error?: string }> {
  try { const { srv, caller } = await ownedServer(id); await renamePath(id, from, to, caller); return { ok: true }; }
  catch (e) {
    if (e instanceof ApiError && e.status === 409) return { error: apiMessage(e) ?? "Could not rename: the destination can't be replaced this way" };
    return { error: "Could not rename" };
  }
}
// 409 = files.ErrDestinationExists (internal/api/files.go's fileErr maps it
// to AlreadyExists -> 409) — whole-branch review I1: Mkdir now refuses a
// taken final path exactly like Create does (previously a silent no-op),
// so this needs the same surfacing renameFileAction/copyFileAction/
// createFileAction already do for their own 409s.
export async function mkdirAction(id: string, path: string): Promise<{ ok?: boolean; error?: string }> {
  try { const { srv, caller } = await ownedServer(id); await mkdir(id, path, caller); return { ok: true }; }
  catch (e) {
    if (e instanceof ApiError && e.status === 409) return { error: apiMessage(e) ?? "Could not create folder: the destination can't be replaced this way" };
    return { error: "Could not create folder" };
  }
}
export async function copyFileAction(id: string, from: string, to: string): Promise<{ ok?: boolean; error?: string }> {
  try { const { srv, caller } = await ownedServer(id); await copyPath(id, from, to, caller); return { ok: true }; }
  catch (e) {
    if (e instanceof ApiError && e.status === 409) return { error: apiMessage(e) ?? "Could not copy: the destination can't be replaced this way" };
    return { error: "Could not copy" };
  }
}
// ExtractArchive's own action (2026-09-07-extract-archive, Task 6) — a
// discriminated union, not the `{ ok?: boolean; error?: string }` shape the
// other file actions above share, because the panel's report line ("Extracted
// 128 files (412 MB)") needs the RPC's own counts, not just a boolean.
//
// Every failure path classifyExtractArchiveErr (internal/api/files.go)
// produces already carries customer-facing text of its own — a corrupt
// archive, either ceiling (2 GiB decompressed / 200,000 entries), the disk
// quota, one of the two "already running" limiter texts (per-account vs.
// fleet-wide), or the node being unavailable — spread across two HTTP
// statuses (400 for InvalidArgument/FailedPrecondition, 503 for Unavailable),
// the same shape moveToNodeWithRoomAction's own comment above describes for
// its RPC. Surfacing apiMessage(e) regardless of status is correct here for
// the identical reason: a hard-coded fallback per status would misname most
// of these. This must NOT invent its own wording for any of them (project
// rule, honesty-invariant) — including the partial-write sentence
// extractArchiveErr appends server-side on a mid-way failure ("N file(s) …
// were already written … and were NOT rolled back"): Manager.ExtractArchive
// writes in place with no rollback, so that fact has to reach the owner
// unedited, not collapse into a generic "Could not extract".
export async function extractArchiveAction(id: string, path: string, dest: string): Promise<
  { ok: true; files: number; dirs: number; bytes: number } | { ok: false; error: string; timedOut?: true }
> {
  try {
    const { srv, caller } = await ownedServer(id);
    const r = await extractArchive(id, path, dest, caller);
    return { ok: true, files: r.files, dirs: r.dirs, bytes: r.bytes };
  } catch (e) {
    // 408 is the panel's OWN abort, not the control plane's: lib/api.ts turns
    // its LONG_OP_TIMEOUT_MS (120s) AbortSignal into ApiError(408, "Request
    // timed out — the operation may still be running"). That message is plain
    // text, not a JSON body, so apiMessage() cannot see it and every timeout
    // used to collapse into "Could not extract" — a flat false statement for
    // an operation that has no rollback and whose node-side budget
    // (extractTimeout, 10 min) is five times the panel's, so the extraction is
    // very likely still running and may well finish (whole-branch review,
    // 2026-09-07). e.message is the constant lib/api.ts wrote; nothing from
    // the archive or the node reaches it.
    //
    // `timedOut: true` (2026-09-07, review fallout): a caller that composes
    // ITS OWN prefix around `error` — the upload chain's "Extract after
    // upload" (lib/useFileUpload.ts), which otherwise built "Extract failed:
    // Request timed out — the operation may still be running" — needs a way
    // to tell this outcome apart from a real failure without pattern-matching
    // the message text. extractHere (lib/useFileMutations.ts) shows `error`
    // bare, with no prefix of its own, so this flag changes nothing for it;
    // it exists for callers that DO wrap the text.
    if (e instanceof ApiError && e.status === 408) return { ok: false, error: e.message, timedOut: true };
    return { ok: false, error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not extract" };
  }
}

// Backups. Every action ownership-checks via ownedServer(id) before touching the
// API. The download route (its own handler) repeats the check for the proxy path.
//
// A snapshot/restore that outlives the request is not a failure: the
// control-plane hands it off to a detached context after backupHandoffWait
// (100s, internal/api/backups.go) and keeps running it. The gateway maps that
// handoff to HTTP 504 and — deliberately — 504 means ONLY that; a genuine
// timeout is mapped to a different status so the panel can trust it. Reporting
// the handoff as "Backup failed" is exactly what told a customer with an 18 GB
// world their world was lost while a complete archive sat on disk
// (ashsmp, 2026-08-04). `pending: true` tells the UI to say "started", not
// "done" and not "failed".
export async function createBackupAction(id: string): Promise<{ error?: string; pending?: true }> {
  try {
    const { srv, caller } = await ownedServer(id);
    await createBackup(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 504) {
      revalidatePath(`/dashboard/servers/${id}`);
      return { pending: true };
    }
    // FailedPrecondition (a backup, restore, rename or world change is
    // already running for this server) also maps to 400 — surface the API's
    // own wording instead of
    // "Backup failed": nothing failed, another op just holds the per-server
    // lock (same apiMessage fallback pattern as setServerPlanAction above).
    if (e instanceof ApiError && e.status === 400) return { error: apiMessage(e) ?? "Backup failed" };
    return { error: "Backup failed" };
  }
}
export async function restoreBackupAction(id: string, backupId: string): Promise<{ error?: string; pending?: true }> {
  try {
    const { srv, caller } = await ownedServer(id);
    await restoreBackup(id, backupId, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    // Existing genuine-user-error branch stays first: the server must be
    // stopped before a restore. The API's op-guard rejection ("a backup,
    // restore, rename or world change is already running for this server")
    // also maps to 400, so fall
    // back to the API's own message rather than always claiming the server
    // needs stopping when it may already be stopped.
    if (e instanceof ApiError && e.status === 400) return { error: apiMessage(e) ?? "Stop the server first" };
    if (e instanceof ApiError && e.status === 504) {
      revalidatePath(`/dashboard/servers/${id}`);
      return { pending: true };
    }
    return { error: "Restore failed" };
  }
}
export async function deleteBackupAction(id: string, backupId: string): Promise<{ error?: string }> {
  try { const { srv, caller } = await ownedServer(id); await deleteBackup(id, backupId, caller); revalidatePath(`/dashboard/servers/${id}`); return {}; }
  catch (e) {
    // A kept backup is refused until it is unkept (400), a busy moment is
    // "try again in a moment" (503) and a gone backup is "not found" (404)
    // (R-N4 B9): the API says which, and "Delete failed" would hide why.
    if (e instanceof ApiError && [400, 404, 503].includes(e.status)) return { error: apiMessage(e) ?? "Delete failed" };
    return { error: "Delete failed" };
  }
}
// Keep / Unkeep (R-N4 B9). The API decides who may: the account's owner only
// (a member hears "owner only"), up to 3 a server, and a daily backup only if
// it fits the backup space — each refusal in its own words.
export async function setBackupKeptAction(id: string, backupId: string, kept: boolean): Promise<{ error?: string }> {
  const failed = kept ? "Could not keep the backup" : "Could not unkeep the backup";
  try {
    const { caller } = await ownedServer(id);
    await setBackupKept(id, backupId, kept, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    if (e instanceof ApiError && [400, 403, 404, 503].includes(e.status)) return { error: apiMessage(e) ?? failed };
    return { error: failed };
  }
}

export async function devTopUpAction(_prev: unknown, form: FormData): Promise<string> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return "Owner only";
  // Server-side gate: a server action is a POST endpoint reachable regardless of which
  // component is rendered — never let it mint free credit in production or when the real
  // rail (Paddle) is live.
  if (isPaddleConfigured() || process.env.NODE_ENV === "production") {
    return "Dev top-up is disabled";
  }
  const usd = Number(form.get("usd") || 0);
  if (!(usd >= 5)) return "Minimum top-up is $5";
  await topUp(callerOf(s), Math.round(usd * 1_000_000));
  revalidatePath("/dashboard/wallet");
  return "";
}

// Direct-call variant for confirm-dialog run(): takes a USD amount, throws on error.
// Only available in dev / no-Paddle environments (same gate as devTopUpAction).
export async function devTopUpDirectAction(usd: number): Promise<void> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") throw new Error("Owner only");
  if (isPaddleConfigured() || process.env.NODE_ENV === "production") {
    throw new Error("Dev top-up is disabled in production");
  }
  if (!(usd > 0 && usd <= 100)) throw new Error("Invalid amount");
  if (!(usd >= 5)) throw new Error("Minimum top-up is $5");
  await topUp(callerOf(s), Math.round(usd * 1_000_000));
  revalidatePath("/dashboard/wallet");
}

// Paddle checkout for a custom amount: creates the transaction server-side and
// returns its id for the Paddle.js overlay. Amount re-validated here AND by the
// control-plane (authority). Modest per-account throttle against txn spam.
export async function createCheckoutAction(usd: number): Promise<{ transactionId?: string; error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  if (!Number.isInteger(usd) || usd < 5 || usd > 100) {
    return { error: "Enter a whole dollar amount between $5 and $100." };
  }
  if (!rateLimit(`checkout:${s.accountId}`, 10, 10 * 60 * 1000).ok) {
    return { error: "Too many attempts. Try again in a few minutes." };
  }
  try {
    const { transactionId } = await createCheckoutLink(callerOf(s), usd);
    if (!transactionId) return { error: "Could not start checkout. Try again or contact support." };
    return { transactionId };
  } catch (e) {
    // Surface the control-plane's own refusal wording when present (e.g. the
    // FailedPrecondition "top-up by link is unavailable" when Paddle is unset).
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not start checkout. Try again or contact support." };
  }
}

// Promo code redemption. Returns a string for useActionState: success starts with
// "+" (e.g. "+$5.00 credited") so the UI can colour it green; errors are plain strings.
export async function redeemPromoAction(_prev: string, formData: FormData): Promise<string> {
  const s = await requireSession({ revalidate: true });
  // Per-IP throttle so low-entropy/shared promo codes can't be brute-forced or
  // farmed across sybil accounts unbounded (L-9). Mirrors the signup/login limit.
  if (!rateLimit(`promo:${await clientIp()}`, 10, 10 * 60 * 1000).ok) {
    return "Too many attempts. Try again in a few minutes.";
  }
  const code = String(formData.get("code") ?? "").trim();
  if (!code) return "Enter a code";
  try {
    const { creditedMicros } = await redeemPromo(callerOf(s), code);
    revalidatePath("/dashboard/wallet");
    // A discount code (EMERALD, internal/api/emerald.go) credits nothing: it
    // sets the account's discount, which the wallet already captions.
    if (creditedMicros === 0) return "Discount applied: 30% off everything through December 7, 2026.";
    return `+${microsToUsd(creditedMicros)} credited`;
  } catch (e) {
    if (e instanceof ApiError) {
      if (e.status === 404) return "Invalid or expired code";
      if (e.status === 409) return "You already used this code";
      // EMERALD refusals carry their own reason (new accounts only, a bigger discount already).
      if (e.status === 400 && /new accounts|bigger discount/i.test(e.message ?? "")) return apiMessage(e) ?? "Code is no longer available";
      if (e.status === 400) return "Code is no longer available";
    }
    return "Could not redeem code";
  }
}

// Credits-for-contributions submission (earn-credits, 2026-08-28). Returns a
// plain string for useActionState — success is the literal "Submitted for
// review", everything else is an honest refusal reason; SubmitForm compares
// against that literal to color the message.
//
// No client-side rate limiter here, unlike redeemPromoAction's per-IP
// throttle: a contribution link has no low-entropy secret to brute-force,
// and the control-plane already bounds submission volume with a REAL budget
// — CountContributionsThisMonth (monthly count) and the account/program money caps
// (internal/api/contribution_rpc.go, SubmitContribution). A second limiter on
// top of a budget the server already enforces would just be one more number
// to keep in sync with the real one.
const CONTRIB_KINDS = new Set(["post", "video", "modpack"]);

export async function submitContributionAction(_prev: string, formData: FormData): Promise<string> {
  const s = await requireSession({ revalidate: true });
  const kind = String(formData.get("kind") ?? "");
  if (!CONTRIB_KINDS.has(kind)) return "Pick a submission type";
  const url = String(formData.get("url") ?? "").trim();
  const note = String(formData.get("note") ?? "").trim();
  // The checkbox is the user's own statement that the disclosure is already
  // in the content (FTC: hosting credit is "anything of value"). Unchecked =
  // we do not send the request at all — SubmitContribution would refuse an
  // unconfirmed disclosure anyway (InvalidArgument), but refusing here saves
  // a round trip and never risks sending a false disclosure claim.
  const disclosure = formData.get("disclosure") === "on";
  if (!disclosure) return "Confirm the disclosure is in your content";
  if (!url) return "Paste the link";
  if (!/^https?:\/\//i.test(url)) return "Link must start with http:// or https://";
  try {
    await submitContribution(callerOf(s), kind, url, note, disclosure);
    revalidatePath("/dashboard/earn");
    return "Submitted for review";
  } catch (e) {
    if (e instanceof ApiError) {
      // gRPC code -> HTTP status is grpc-gateway's default mapping
      // (runtime.DefaultHTTPErrorHandler), the same one every other 40x/409
      // branch in this file already relies on (e.g. the 429 "at capacity"
      // branches above): AlreadyExists -> 409, InvalidArgument -> 400,
      // ResourceExhausted -> 429, PermissionDenied -> 403.
      if (e.status === 409) return "This link was already submitted";
      // 400/429 both come from SubmitContribution with a specific, honest
      // cause already in the body ("monthly submission limit reached", "not
      // enough of your monthly cap left for this reward", "unknown
      // contribution kind", ...) — surface it instead of a generic line, same
      // as apiMessage() is used elsewhere in this file (createCheckoutAction).
      if (e.status === 400 || e.status === 429) {
        return apiMessage(e) ?? "Check the link and the type, then try again";
      }
      if (e.status === 403) return "Not allowed for this account";
    }
    return "Could not submit";
  }
}

// Admin review of one contribution (Task 9). Field shapes:
//  - id: the contribution row id (required).
//  - decision: "approve" | anything else means reject.
//  - amountUsd: OPTIONAL dollar override for approve, converted to micros
//    here (mirrors adminCreatePromoAction's own USD->micros conversion just
//    below). A genuinely BLANK field -> rewardMicros 0, which
//    AdminReviewContribution (internal/api/contribution_admin.go) reads as
//    "credit the amount this submission RESERVED at accept time" — never
//    the live tariff, and never something this action re-derives; the row's
//    own reward_micros is the bound the API enforces, so the form only ever
//    needs to send an override when the reviewer wants to pay LESS than
//    that. Anything the reviewer actually TYPED must parse to a real,
//    positive dollar figure — see the validation below for why a truthy-
//    string check on the raw input is not enough here.
//  - reason: required when decision is "reject" (both here and on the API).
//
// requireSession() + an explicit role check (admin or reviewer, ADR-0082):
// server actions are public POST endpoints (see the comment on
// startServerAction above) — the admin layout gate alone does not protect
// this endpoint.
export async function reviewContributionAction(_prev: string, formData: FormData): Promise<string> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin" && s.role !== "reviewer") return "Admin only";
  const id = String(formData.get("id") ?? "").trim();
  const approve = String(formData.get("decision") ?? "") === "approve";
  const reason = String(formData.get("reason") ?? "").trim();
  if (!id) return "Missing contribution id";
  if (!approve && !reason) return "Reject needs a reason";
  // A literal empty string is the ONLY input that reaches the API as the
  // rewardMicros=0 sentinel ("use the reserved amount"). Anything the
  // reviewer actually typed is validated as a real amount BEFORE it can
  // become that sentinel — a naive `amountUsdRaw ? Math.round(...) : 0`
  // truthy-checks the STRING, so a literal "0" (non-empty) survived the
  // check, converted to micros 0, and the API read that 0 as "pay the FULL
  // reserved amount" — the opposite of what was typed. Garbage input
  // (Number("abc") = NaN, Number("1e400") = Infinity) hit the same hole one
  // layer downstream: JSON.stringify(NaN/Infinity) serializes to `null`,
  // which protojson also reads as the field's unset/zero value. min="0.01"
  // on the input is a browser-only hint — this is a public POST endpoint,
  // same reasoning as the admin-role check above. Fix-round-1/5, Important 2.
  const amountUsdRaw = String(formData.get("amountUsd") ?? "").trim();
  let rewardMicros = 0;
  if (amountUsdRaw !== "") {
    const usd = Number(amountUsdRaw);
    if (!Number.isFinite(usd) || usd <= 0) return "Enter a valid amount";
    rewardMicros = Math.round(usd * 1_000_000);
  }
  try {
    await adminReviewContribution(callerOf(s), id, approve, rewardMicros, reason);
    revalidatePath("/dashboard/admin/contributions");
    return approve ? "Approved and credited" : "Rejected";
  } catch (e) {
    // 403 for a reviewer has two indistinguishable causes from here: the row
    // belongs to an account they are a member of (refuseSelfReview,
    // internal/api/contribution_admin.go), or their role was revoked between
    // the render and this POST. The message names neither rather than
    // asserting a reason we did not observe.
    if (e instanceof ApiError && e.status === 403) {
      return s.role === "reviewer" ? "You can't review this submission" : "Admin only";
    }
    if (e instanceof ApiError && e.status === 404) return "Contribution not found";
    // grpc-gateway maps BOTH InvalidArgument (bad id/reason/reward, e.g. a
    // reward above the row's reserved bound) and FailedPrecondition
    // (already reviewed, or the row carries no reserved reward) -> HTTP 400
    // — same convention documented at setServerPlanAction/
    // updateServerVersionAction above. Checked live against
    // internal/api/contribution_admin.go: there is no 412 anywhere in this
    // stack (an earlier plan draft assumed FailedPrecondition -> 412 for the
    // "not pending" case; that status is never produced). Surface the
    // backend's own message either way rather than guessing which code fired.
    if (e instanceof ApiError && e.status === 400) return apiMessage(e) ?? "Could not review";
    return "Could not review";
  }
}

// Auto top-up settings. Owner-gated (mirrors the API's requireAccountRole(owner)
// check — this is a friendly early return, not the enforcement boundary) and
// input-validated server-side since the client's values are never trusted:
// threshold must fall within (0, $10], amount must be one of auto-topup's own
// fixed packages (no arbitrary top-up amounts for THIS rail — manual top-up is
// a separate $5–$100 custom flow, see createCheckoutAction), and the monthly
// cap must cover at least one top-up. USD -> micros conversion happens here so
// the API only ever sees the canonical integer unit.
const AUTO_TOPUP_AMOUNTS_USD = [5, 10, 20]; // mirrors the server-side AutoTopUpAllowedAmounts

export async function setAutoTopUpAction(input: {
  enabled: boolean; thresholdUsd: number; amountUsd: number; capUsd: number;
}): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  const { enabled, thresholdUsd, amountUsd, capUsd } = input;
  if (!Number.isFinite(thresholdUsd) || thresholdUsd <= 0 || thresholdUsd > 10) {
    return { error: "Threshold must be between $0 and $10" };
  }
  if (!AUTO_TOPUP_AMOUNTS_USD.includes(amountUsd)) {
    return { error: "Pick one of the available top-up amounts" };
  }
  if (!Number.isFinite(capUsd) || capUsd < amountUsd) {
    return { error: "Monthly cap must be at least the top-up amount" };
  }
  try {
    await setAutoTopUp(callerOf(s), {
      enabled,
      thresholdMicros: Math.round(thresholdUsd * 1_000_000),
      amountMicros: Math.round(amountUsd * 1_000_000),
      monthlyCapMicros: Math.round(capUsd * 1_000_000),
    });
    revalidatePath("/dashboard/wallet");
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not save auto top-up settings" };
  }
}

// Monthly spend cap (spend-cap spec, Task 6). Owner-gated (mirrors
// setAutoTopUpAction's early-return check — this is a friendly early return,
// not the enforcement boundary, which lives in the API's requireMemberOf(owner)).
// A cap is a ceiling on METERED spend only — disabling it (capUsd sent as 0)
// never touches the wallet balance, and raising it is not a top-up. USD ->
// micros conversion happens here so the API only ever sees the canonical
// integer unit; the server re-validates the same $1..$1000 range since the
// client's values are never trusted.
export async function setSpendCapAction(input: {
  enabled: boolean; capUsd: number;
}): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  const { enabled, capUsd } = input;
  if (enabled && (!Number.isFinite(capUsd) || capUsd < 1 || capUsd > 1000)) {
    return { error: "Spend cap must be between $1 and $1000" };
  }
  try {
    await setSpendCap(callerOf(s), enabled ? Math.round(capUsd * 1_000_000) : 0);
    revalidatePath("/dashboard/wallet");
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not save spend cap" };
  }
}

// Free waitlist (free-tier public funnel spec, Task B3). account_id always
// comes from the signed session (requireSession), never a client-supplied
// field — the region a caller wants to wait for is the only client input.
// Owner-gated server-side too (requireMemberOf(owner) in the RPC); the
// memberRole check here is a friendly early return, not the enforcement
// boundary (mirrors setSpendCapAction).
export async function joinFreeWaitlistAction(region: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  if (!region.trim()) return { error: "Region required" };
  try {
    await joinFreeWaitlist(callerOf(s), region);
    revalidatePath("/dashboard");
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not join the waitlist" };
  }
}

export async function waitlistStatusAction(): Promise<WaitlistStatus | { error: string }> {
  const s = await requireSession();
  try {
    return await getWaitlistStatus(callerOf(s));
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not load waitlist status" };
  }
}

export async function leaveFreeWaitlistAction(): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  try {
    await leaveFreeWaitlist(callerOf(s));
    revalidatePath("/dashboard");
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not leave the waitlist" };
  }
}

// Catalog search runs server-side (x-api-key never reaches the browser).
export async function searchModpacksAction(query: string, platform: string): Promise<{ hits?: ModpackHit[]; error?: string }> {
  await requireSession();
  if (query.trim().length < 2) return { hits: [] };
  try { return { hits: await searchModpacks(query.trim(), platform) }; }
  catch (e) {
    if (e instanceof ApiError && e.status === 400) return { error: "CurseForge isn't available yet" };
    return { error: "Catalog search failed. Try again." };
  }
}
export async function getModpackVersionsAction(platform: string, project: string): Promise<{ versions?: PackVersion[]; error?: string }> {
  await requireSession();
  try { return { versions: await getModpackVersions(platform, project) }; }
  catch { return { error: "Could not load pack versions" }; }
}
export async function searchProjectsAction(serverId: string, query: string, platform: string): Promise<{ hits?: ProjectHit[]; degraded?: boolean; error?: string }> {
  try {
    const { srv, caller } = await ownedServer(serverId);
    if (query.trim().length < 2) return { hits: [] };
    return await searchProjects(query.trim(), platform, srv.type ?? "PAPER", srv.version ?? "");
  } catch {
    // Name the catalog that didn't answer instead of a blanket "search failed":
    // when one rail is out, the other one and the .jar upload still work, and
    // the user can check the upstream's own status page.
    return {
      error: platform === "CURSEFORGE"
        ? "CurseForge search didn't answer. Try again in a minute."
        : "Modrinth search didn't answer. Try again in a minute. If it keeps failing, status.modrinth.com shows their outages.",
    };
  }
}
export async function browseProjectsAction(serverId: string, category: string, platform: string): Promise<{ hits?: ProjectHit[]; error?: string }> {
  try {
    const { srv, caller } = await ownedServer(serverId);
    return await browseProjects(category, platform, srv.type ?? "PAPER", srv.version ?? "");
  } catch {
    return { error: "Modrinth didn't answer. Try again in a minute. If it keeps failing, status.modrinth.com shows their outages." };
  }
}
export async function listModVersionsAction(serverId: string, source: string, projectId: string): Promise<{ versions?: ModVersion[]; partial?: boolean; error?: string }> {
  try { const { caller } = await ownedServer(serverId); return await listModVersions(serverId, source, projectId, caller); }
  catch (e) {
    // 400/404/503 carry the API's own sentence ("versions can't be listed for
    // a server on Fabric LATEST", "could not load versions right now").
    if (e instanceof ApiError && (e.status === 400 || e.status === 404 || e.status === 503)) {
      return { error: apiMessage(e) ?? "Could not load versions" };
    }
    return { error: "Could not load versions" };
  }
}
export async function listServerModsAction(serverId: string): Promise<{ mods?: ServerMod[]; error?: string }> {
  try { const { srv, caller } = await ownedServer(serverId); return { mods: await listServerMods(serverId, caller) }; }
  catch { return { error: "Could not load mods" }; }
}
// versionSpec pins one build (an id from listModVersionsAction); "" on an
// installed project clears its pin. The API checks the pin is one of this
// server's builds, so nothing here needs to.
export async function addServerModAction(serverId: string, mod: { source: string; projectId: string; name?: string; versionSpec?: string }): Promise<{ error?: string }> {
  try { const { srv, caller } = await ownedServer(serverId); await addServerMod(serverId, mod, caller); revalidatePath(`/dashboard/servers/${serverId}`); return {}; }
  catch (e) {
    // The compatibility gate (ADR-0062) writes the whole reason into the API's
    // error message — "spark has no build for PAPER 1.21.11", "…is not a plugin
    // on curseforge", "could not check compatibility right now". grpc-gateway
    // maps FailedPrecondition -> 400, NotFound -> 404 and Unavailable -> 503, so
    // discarding those bodies here (as a flat "This server type can't take
    // that" did) threw away every sentence the gate carefully wrote AND made a
    // false claim about which thing failed: the server type is fine when the
    // upstream simply has no build. Surface the API's own wording, same pattern
    // as setServerPlanAction / updateServerVersionAction above.
    if (e instanceof ApiError && (e.status === 400 || e.status === 404 || e.status === 503)) {
      return { error: apiMessage(e) ?? "Could not add" };
    }
    return { error: "Could not add" };
  }
}
export async function removeServerModAction(serverId: string, source: string, projectId: string): Promise<{ error?: string }> {
  try { const { srv, caller } = await ownedServer(serverId); await removeServerMod(serverId, source, projectId, caller); revalidatePath(`/dashboard/servers/${serverId}`); return {}; }
  catch { return { error: "Could not remove" }; }
}
export async function retryInstallAction(serverId: string): Promise<{ error?: string }> {
  try { const { srv, caller } = await ownedServer(serverId); await retryInstall(serverId, caller); revalidatePath(`/dashboard/servers/${serverId}`); return {}; }
  catch { return { error: "Retry failed" }; }
}

// Discord linking. The code is account-scoped (from the session). Rate-limit
// generation per-IP so the endpoint can't be hammered into minting codes.
export async function createDiscordLinkCodeAction(): Promise<{ code?: string; expiresInSeconds?: number; error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (!rateLimit(`dclink:${await clientIp()}`, 5, 600000).ok) {
    return { error: "Please wait a moment before requesting another code." };
  }
  try {
    return await createDiscordLinkCode(callerOf(s));
  } catch (e) {
    // A "limited" member (ADR-0077) gets a permanent PermissionDenied here,
    // not a transient failure — "try again shortly" would be false for them.
    // Same apiMessage(e) pass-through the member actions use (e.g.
    // setMemberServersAction) so the API's own refusal text reaches the
    // caller; only a genuine non-ApiError failure (network blip) keeps the
    // "try again" fallback, where it is actually true.
    return { error: e instanceof ApiError ? (apiMessage(e) ?? e.message) : "Could not create a link code. Try again shortly." };
  }
}

export async function unlinkDiscordAction(): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  try {
    await unlinkDiscord(callerOf(s));
    revalidatePath("/dashboard/profile");
    return {};
  } catch (e) {
    // Same reasoning as createDiscordLinkCodeAction above.
    return { error: e instanceof ApiError ? (apiMessage(e) ?? e.message) : "Could not unlink. Try again shortly." };
  }
}

// Discord community bot (guild binding) — server-scoped, same ownership gate
// as the other server-scoped actions above (ownedServer: session + fetch +
// ownsOrAdmin, so an admin acting on another tenant's server still resolves
// to the SERVER OWNER's accountId, matching the API's x-account-id check).
export async function createGuildLinkCodeAction(serverId: string): Promise<{ code?: string; expiresInSeconds?: number; error?: string }> {
  try {
    const { srv, caller } = await ownedServer(serverId);
    return await createGuildLinkCode(caller, serverId);
  } catch {
    return { error: "Could not create a link code. Try again shortly." };
  }
}

export async function unbindGuildServerAction(serverId: string): Promise<{ error?: string }> {
  try {
    const { srv, caller } = await ownedServer(serverId);
    await unbindGuildServer(caller, serverId);
    revalidatePath(`/dashboard/servers/${serverId}`);
    return {};
  } catch {
    return { error: "Could not unbind. Try again shortly." };
  }
}

// Server networks (ADR-0050, phase 1d task 2). Fix wave 1 (Important review
// finding, admin-support parity): createNetworkAction/attachServerAction/
// detachServerAction now pre-fetch via getServerForSession (same helper
// resizeServerAction/unbindGuildServerAction use) and send the RESOLVED
// SERVER'S accountId — never session.accountId directly. The backend's
// requireMemberOf (internal/api/caller.go) has no admin bypass: the caller's
// x-account-id must equal the target account exactly. Sending the session's
// own account for an admin acting on a client's server page would make every
// one of these calls 404 for that admin — getServerForSession's
// 404-then-adminListServers fallback is what lets an admin resolve the
// server's real owner and act on their behalf (the support workflow the
// server detail page already allows: `s.accountId !== session.accountId &&
// session.role !== "admin"`). The backend's own ownServer/ownNetwork checks
// remain the actual enforcement boundary — this pre-fetch only decides WHICH
// account id the panel sends, exactly like every other id-carrying action
// above.
export async function createNetworkAction(proxyServerId: string): Promise<{ network?: Network; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(proxyServerId, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const network = await createNetwork(caller, proxyServerId);
    revalidatePath(`/dashboard/servers/${proxyServerId}`);
    return { network };
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not create network" };
  }
}

// No serverId is available here (only the network id) — the network may have
// anchored multiple backend servers besides its proxy — so this revalidates
// broadly rather than a single server page, mirroring deleteServerAction.
//
// Self-service only: unlike the other three network actions, there is no
// server id to resolve an owner through (a network can anchor zero or many
// backends besides its proxy, and none is guaranteed cheap/available here),
// so this keeps sending session.accountId — an admin acting on a stranger's
// network will 404 against the backend's ownNetwork check. If an
// admin-delete workflow is ever needed, resolve the owner via
// ListNetworks-by-account (mirrors ownNetwork's own scoping) rather than
// bypassing the account check.
export async function deleteNetworkAction(networkId: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  try {
    await deleteNetwork(callerOf(s), networkId);
    revalidatePath("/dashboard");
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not delete network" };
  }
}

export async function attachServerAction(networkId: string, serverId: string, isPrivate: boolean): Promise<{ server?: import("@/lib/api").Server; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(serverId, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const server = await attachServerToNetwork(caller, networkId, serverId, isPrivate);
    revalidatePath(`/dashboard/servers/${serverId}`);
    return { server };
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not attach server to network" };
  }
}

// Multi-region networks (task 12): AttachProxy adds an owned VELOCITY server
// as networkId's proxy for its own node, growing the network into a new
// region. Mirrors attachServerAction's ownership-resolution shape exactly —
// the server being attached IS the proxy, so getServerForSession/ownsOrAdmin
// resolve against serverId the same way (admin-support parity intact).
export async function attachProxyAction(networkId: string, serverId: string): Promise<{ network?: Network; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(serverId, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const network = await attachProxyToNetwork(caller, networkId, serverId);
    revalidatePath(`/dashboard/servers/${serverId}`);
    return { network };
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not attach proxy to network" };
  }
}

// SetNetworkAuthMode (task 8): premium/offline is a property of the whole
// network (design spec §5), but the panel has no network-owner id to resolve
// against directly — only the proxy the caller is viewing. Mirrors
// attachProxyAction's ownership-resolution shape exactly: resolve the OWNER
// through the proxy server, same admin-support parity as every other network
// action above. The backend's own requireMemberOf(ctx, caller, "owner") is
// the actual enforcement (only account owners may flip this) — a member's
// attempt surfaces the API's own PermissionDenied message via apiMessage,
// not a client-side role guess.
export async function setNetworkAuthModeAction(networkId: string, proxyServerId: string, mode: string): Promise<{ network?: Network; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(proxyServerId, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const network = await setNetworkAuthMode(caller, networkId, mode);
    revalidatePath(`/dashboard/servers/${proxyServerId}`);
    return { network };
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not change authentication mode" };
  }
}

export async function detachServerAction(networkId: string, serverId: string): Promise<{ server?: import("@/lib/api").Server; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(serverId, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const server = await detachServerFromNetwork(caller, networkId, serverId);
    revalidatePath(`/dashboard/servers/${serverId}`);
    return { server };
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not detach server from network" };
  }
}

// Admin wallet adjust: requireSession(revalidate) + explicit role check (server
// actions are public POST endpoints — never trust the page that rendered the form).
// Revalidating re-reads the live role+epoch, so a demoted admin or a stale cookie
// is rejected here even though the page was rendered earlier from a valid cookie.
export async function adminAdjustWalletAction(accountId: string, usd: string, reason: string): Promise<{ error?: string; balance?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  if (!/^[+-]?\d+(\.\d{1,2})?$/.test(usd.trim())) return { error: "Amount must be a USD value like 5.00 or -2.50" };
  const amount = Math.round(parseFloat(usd.trim()) * 1_000_000);
  if (amount === 0) return { error: "Amount must be a non-zero USD value" };
  if (!reason.trim()) return { error: "Reason is required" };
  try {
    const w = await adminAdjustWallet(accountId, amount, reason.trim(), s.email, callerOf(s));
    revalidatePath(`/dashboard/admin/accounts/${accountId}`);
    return { balance: microsToUsd(w.balanceMicros) };
  } catch {
    return { error: "Adjust failed" };
  }
}

// Admin: raise an account's RAM ceiling. gb is GB (2..56, even; 56 = a whole node,
// the API's hard ceiling maxServerRamMB). 16 = reset to public default.
export async function adminSetAccountMaxRamAction(accountId: string, gb: string): Promise<{ error?: string; maxRamMb?: number }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  const n = Number(gb.trim());
  if (!Number.isInteger(n) || n < 2 || n > 56 || n % 2 !== 0) return { error: "RAM must be an even number of GB, 2–56" };
  try {
    const r = await adminSetAccountMaxRam(accountId, n * 1024, callerOf(s));
    revalidatePath(`/dashboard/admin/accounts/${accountId}`);
    return { maxRamMb: r.maxRamMb };
  } catch {
    return { error: "Set RAM ceiling failed" };
  }
}

// Admin: raise an account's server-count cap (final review #3, 2026-08-16 —
// mirrors adminSetAccountMaxRamAction above). n is a non-negative integer;
// 0 clears the override, falling back to the config default.
export async function adminSetAccountMaxServersAction(accountId: string, n: string): Promise<{ error?: string; maxServers?: number }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  const parsed = Number(n.trim());
  if (!Number.isInteger(parsed) || parsed < 0) return { error: "Max servers must be a non-negative integer (0 = default)" };
  try {
    const r = await adminSetAccountMaxServers(accountId, parsed, callerOf(s));
    revalidatePath(`/dashboard/admin/accounts/${accountId}`);
    return { maxServers: r.maxServers };
  } catch {
    return { error: "Set server cap failed" };
  }
}

// Admin: set or clear an account's partner discount (ADR-0076). percent is
// "0".."100" (0 clears); untilDate is YYYY-MM-DD and required when percent > 0
// — the API refuses open-ended discounts, and the ceiling (maxDiscountBps,
// default 50 %) is enforced server-side, so a refused value surfaces as the
// API's error, not a silent clamp.
export async function adminSetAccountDiscountAction(accountId: string, percent: string, untilDate: string, note: string): Promise<{ error?: string; discountBps?: number; discountUntil?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  const p = Number(percent.trim());
  if (!Number.isFinite(p) || p < 0 || p > 100) return { error: "Percent must be 0–100 (0 clears the discount)" };
  const bps = Math.round(p * 100);
  let until: string | undefined;
  if (bps > 0) {
    if (!/^\d{4}-\d{2}-\d{2}$/.test(untilDate.trim())) return { error: "End date is required (YYYY-MM-DD) — discounts always have an end date" };
    until = `${untilDate.trim()}T23:59:59Z`;
  }
  try {
    const r = await adminSetAccountDiscount(accountId, bps, until, note.trim(), callerOf(s));
    revalidatePath(`/dashboard/admin/accounts/${accountId}`);
    return { discountBps: r.discountBps, discountUntil: r.discountUntil };
  } catch (e) {
    return { error: e instanceof ApiError ? `Set discount failed (${e.status}) — check the ceiling and the date` : "Set discount failed" };
  }
}

// Admin disk-quota override. gb is GB ("" or "0" resets to the per-tier default).
export async function adminSetServerDiskQuotaAction(serverId: string, gb: string): Promise<{ error?: string; quotaMb?: number }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  const trimmed = gb.trim();
  if (trimmed !== "" && !/^\d+(\.\d{1,2})?$/.test(trimmed)) return { error: "GB must be a non-negative number like 25 or 12.5" };
  const quotaMb = trimmed === "" ? 0 : Math.round(parseFloat(trimmed) * 1024);
  try {
    const srv = await adminSetServerDiskQuota(serverId, quotaMb, callerOf(s));
    revalidatePath(`/dashboard/admin/servers`);
    return { quotaMb: srv.diskQuotaOverrideMb ?? quotaMb };
  } catch {
    return { error: "Set disk quota failed" };
  }
}

// Admin ops (slice 3, Task 7): server power/resize/plan/version overrides +
// account freeze. Unlike the older admin actions above (adjust wallet/max-ram/
// disk-quota), these surface the API's own FailedPrecondition/ResourceExhausted
// message via apiMessage() when present — the backend's honest refusal reasons
// (capacity numbers, "account is frozen — unfreeze first", the free-tier RAM
// floor) must reach the admin console verbatim, not collapse to a generic
// string. apiMessage() only returns a string when the body actually parses as
// {"message": "..."} — anything else (network error, non-JSON 5xx body) falls
// through to the generic fallback.
export async function adminResizeRamAction(serverId: string, ramMb: number): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  try {
    await adminResizeServerRam(serverId, ramMb, callerOf(s));
    revalidatePath(`/dashboard/admin/servers`);
    revalidatePath(`/dashboard/admin/servers/${serverId}`);
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not resize RAM" };
  }
}

export async function adminPowerAction(serverId: string, action: "start" | "stop" | "restart"): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  try {
    await adminServerPower(serverId, action, callerOf(s));
    revalidatePath(`/dashboard/admin/servers`);
    revalidatePath(`/dashboard/admin/servers/${serverId}`);
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not change power state" };
  }
}

export async function adminSetPlanAction(serverId: string, plan: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  try {
    await adminSetServerPlan(serverId, plan, callerOf(s));
    revalidatePath(`/dashboard/admin/servers`);
    revalidatePath(`/dashboard/admin/servers/${serverId}`);
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not change plan" };
  }
}

export async function adminSetVersionAction(serverId: string, type: string, version: string): Promise<{ error?: string; pending?: true }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  try {
    await adminSetServerVersion(serverId, type, version, callerOf(s));
    revalidatePath(`/dashboard/admin/servers`);
    revalidatePath(`/dashboard/admin/servers/${serverId}`);
    return {};
  } catch (e) {
    // Still saving the server's files (R-N4 B8): running, not failed — as on
    // the owner's panel (updateServerVersionAction).
    if (e instanceof ApiError && e.status === 504) {
      revalidatePath(`/dashboard/admin/servers/${serverId}`);
      return { pending: true };
    }
    if (e instanceof ApiError && e.status === 408) return { error: WORLD_CHANGE_NO_ANSWER };
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not change version" };
  }
}

export async function adminSetFrozenAction(accountId: string, frozen: boolean, reason: string): Promise<{ error?: string; frozen?: boolean; serversStopped?: number }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  try {
    const r = await adminSetAccountFrozen(accountId, frozen, reason, callerOf(s));
    revalidatePath(`/dashboard/admin/accounts/${accountId}`);
    revalidatePath(`/dashboard/admin/accounts`);
    return r;
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not update account status" };
  }
}

// Support reply to an escalated assistant conversation: saved into the thread
// (the owner's drawer shows it) and emailed with Reply-To support@. The API
// re-checks the platform-admin role and that the thread was escalated.
export async function adminReplyAssistantAction(threadId: string, text: string): Promise<{ error?: string; emailed?: boolean; emailError?: string; visibleToOwner?: boolean }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  if (!text.trim()) return { error: "Write a reply first" };
  try {
    const r = await adminReplyAssistantThread(threadId, text, callerOf(s));
    revalidatePath(`/dashboard/admin/assistant/${threadId}`);
    return r;
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not send the reply" };
  }
}

// Member / invite management (ADR-0025). All owner-gated actions check the session
// memberRole as a UX defense — the API is the source of truth and enforces ownership
// via x-user-id. acceptInvite has no owner-gate: any verified user may accept their
// own invite (backend enforces email-match and email-verified).
// serverIds is the initial per-server scope for a "limited" invite (ADR-0077);
// defaults to [] so existing owner/member call sites keep compiling unchanged.
// The API itself refuses server_ids alongside any role other than "limited" —
// the length check below just gives the caller a friendly reason instead of
// a round trip to learn it.
export async function createInviteAction(email: string, role: string, serverIds: string[] = []): Promise<{ error?: string; token?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  if (!email.trim()) return { error: "Email is required" };
  if (role === "limited" && serverIds.length === 0) return { error: "Pick at least one server for a limited invite" };
  try {
    const r = await createInvite(callerOf(s), email.trim(), role, serverIds);
    revalidatePath("/dashboard/members");
    return { token: r.token };
  } catch (e) {
    return { error: e instanceof ApiError ? (apiMessage(e) ?? e.message) : "Could not create invite" };
  }
}

// Full replacement of a "limited" member's per-server scope (ADR-0077).
// Owner-only server-side (FailedPrecondition if the target isn't "limited");
// the panel's own gate below is defense in depth, not the real enforcement.
export async function setMemberServersAction(targetUserId: string, serverIds: string[]): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  try {
    await setMemberServers(callerOf(s), targetUserId, serverIds);
    revalidatePath("/dashboard/members");
    return {};
  } catch (e) {
    return { error: e instanceof ApiError ? (apiMessage(e) ?? e.message) : "Could not update server access" };
  }
}

export async function removeMemberAction(targetUserId: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  try {
    await removeMember(callerOf(s), targetUserId);
    revalidatePath("/dashboard/members");
    return {};
  } catch (e) {
    return { error: e instanceof ApiError ? (apiMessage(e) ?? e.message) : "Could not remove member" };
  }
}

export async function setMemberRoleAction(targetUserId: string, role: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  try {
    await setMemberRole(callerOf(s), targetUserId, role);
    revalidatePath("/dashboard/members");
    return {};
  } catch (e) {
    return { error: e instanceof ApiError ? (apiMessage(e) ?? e.message) : "Could not update role" };
  }
}

export async function revokeInviteAction(token: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.memberRole !== "owner") return { error: "Owner only" };
  try {
    await revokeInvite(callerOf(s), token);
    revalidatePath("/dashboard/members");
    return {};
  } catch (e) {
    return { error: e instanceof ApiError ? (apiMessage(e) ?? e.message) : "Could not revoke invite" };
  }
}

// Switch the active account to a different account the user is a member of.
// Re-mints the cookie with the target account's role (owner|member) so that
// owner/member UI gating is correct immediately after switching.
export async function switchAccountAction(targetAccountId: string): Promise<{ error?: string }> {
  const s = await revalidatedSessionOrError(); // called from the navbar's AccountMenu: see the helper
  if ("error" in s) return s;
  let accts;
  try {
    accts = await listMyAccounts(callerOf(s));
  } catch {
    return { error: "Could not load accounts" };
  }
  const target = accts.find((a) => a.accountId === targetAccountId);
  if (!target) return { error: "Not a member of that account" };
  // Platform role + email + emailVerified + epoch stay the same (same user).
  // memberRole comes from the target account entry so the UI gates are correct.
  await setSession(targetAccountId, s.email, s.role, s.emailVerified, s.sessionEpoch, s.userId, target.role);
  await rememberAccount(s.userId, targetAccountId);
  revalidatePath("/dashboard");
  return {};
}

export async function acceptInviteAction(token: string): Promise<{ error?: string; accountId?: string }> {
  const s = await revalidatedSessionOrError(); // called from /invite, outside the dashboard: see the helper
  if ("error" in s) return s;
  try {
    const accepted = await acceptInvite(callerOf(s), token);
    // Re-mint the cookie pointing to the joined account so the user lands in it
    // immediately after accept, without a manual switch. The accepted role is
    // "member" by default; the API returns the actual role in accepted.role.
    await setSession(accepted.accountId, s.email, s.role, s.emailVerified, s.sessionEpoch, s.userId, accepted.role || "member");
    await rememberAccount(s.userId, accepted.accountId);
    revalidatePath("/dashboard");
    return { accountId: accepted.accountId };
  } catch (e) {
    return { error: e instanceof ApiError ? (apiMessage(e) ?? e.message) : "Could not accept invite" };
  }
}

// SFTP subsystem. Enable and rotate return one-time credentials (password only
// lives in the response; it is never persisted client-side beyond display).
// Disable returns nothing beyond an optional error.
export async function enableSftpAction(id: string): Promise<{ password?: string; host?: string; port?: number; username?: string; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const c = await enableSftp(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return c;
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not enable SFTP" };
  }
}

export async function rotateSftpPasswordAction(id: string): Promise<{ password?: string; host?: string; port?: number; username?: string; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const c = await rotateSftpPassword(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return c;
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not rotate password" };
  }
}

export async function disableSftpAction(id: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    await disableSftp(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return {};
  } catch (e) {
    return { error: (e instanceof ApiError ? apiMessage(e) : undefined) ?? "Could not disable SFTP" };
  }
}

// Admin promo issuance. requireSession(revalidate) + explicit role check (server
// actions are public POST endpoints — never trust the page that rendered the form).
export async function adminCreatePromoAction(code: string, amountUsd: string, source: string, maxUses: number, expiresAtUnix: number): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  if (!/^\d+(\.\d{1,2})?$/.test(amountUsd) || Number(amountUsd) <= 0) return { error: "Amount must be a positive dollar value" };
  if (!code.trim() || !source.trim() || maxUses <= 0) return { error: "Code, source and max uses are required" };
  const micros = Math.round(Number(amountUsd) * 1_000_000);
  try {
    await adminCreatePromo(code.trim().toUpperCase(), micros, source.trim(), maxUses, expiresAtUnix, callerOf(s));
    revalidatePath("/dashboard/admin/promos");
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) return { error: "Code already exists" };
    return { error: "Could not create code" };
  }
}

export async function adminDisablePromoAction(code: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  if (!code.trim()) return { error: "Code is required" };
  try {
    await adminDisablePromo(code.trim().toUpperCase(), callerOf(s));
    revalidatePath("/dashboard/admin/promos");
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return { error: "Code not found" };
    return { error: "Could not disable code" };
  }
}

export async function adminDeletePromoAction(code: string): Promise<{ error?: string }> {
  const s = await requireSession({ revalidate: true });
  if (s.role !== "admin") return { error: "Not allowed" };
  if (!code.trim()) return { error: "Code is required" };
  try {
    await adminDeletePromo(code.trim().toUpperCase(), callerOf(s));
    revalidatePath("/dashboard/admin/promos");
    return {};
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return { error: "Code not found" };
    // grpc-gateway maps FailedPrecondition (has redemptions) → HTTP 400; empty code
    // is already guarded above, so a 400 here means the code has redemptions.
    if (e instanceof ApiError && e.status === 400) return { error: "Code has redemptions — disable it instead" };
    return { error: "Could not delete code" };
  }
}

// API key management actions. Owner-only: only the account owner may create or
// revoke API keys (members manage servers but cannot issue credentials).
const API_KEY_SCOPES = ["servers:read", "servers:write", "console", "files:read", "files:write", "backups", "billing:read"];

export async function createApiKeyAction(name: string, scopes: string[]): Promise<{ secret?: string; prefix?: string; error?: string }> {
  // Revalidated (sec-04): a key outlives the cookie that minted it, so a cookie
  // a password change already revoked must not mint one, and the owner gate
  // below must read the LIVE memberRole, not the one baked in at login.
  const s = await revalidatedSessionOrError();
  if ("error" in s) return s;
  if (s.memberRole !== "owner") return { error: "Owner only" };
  if (!name.trim()) return { error: "Name is required" };
  const bad = scopes.filter((x) => !API_KEY_SCOPES.includes(x));
  if (scopes.length === 0 || bad.length) return { error: "Pick at least one valid scope" };
  try {
    const { secret, key } = await createApiKey(callerOf(s), name.trim(), scopes);
    revalidatePath("/dashboard/api-keys");
    return { secret, prefix: key.prefix };
  } catch {
    return { error: "Could not create key" };
  }
}

export async function revokeApiKeyAction(id: string): Promise<{ error?: string }> {
  const s = await revalidatedSessionOrError(); // live owner check, as in createApiKeyAction
  if ("error" in s) return s;
  if (s.memberRole !== "owner") return { error: "Owner only" };
  try {
    await revokeApiKey(callerOf(s), id);
    revalidatePath("/dashboard/api-keys");
    return {};
  } catch {
    return { error: "Could not revoke key" };
  }
}

// Device-flow approval action. Owner-only: approves a CLI device login identified
// by a user_code. Trims the code before forwarding to the control plane.
export async function approveDeviceCodeAction(userCode: string): Promise<{ error?: string }> {
  const s = await requireSession();
  if (s.memberRole !== "owner") return { error: "Owner only" };
  // Per-account throttle (RFC 8628 §5.2): cap approvals so a compromised/abused
  // session can't grind through user_codes minting full-scope keys.
  if (!rateLimit(`approve:${s.accountId}`, 20, 10 * 60 * 1000).ok) {
    return { error: "Too many attempts. Try again in a few minutes." };
  }
  const trimmed = userCode.trim();
  if (!trimmed) return { error: "Code is required" };
  try {
    await approveDeviceCode(callerOf(s), trimmed);
    return {};
  } catch {
    return { error: "Could not authorize the device. The code may be invalid or expired." };
  }
}

// App sign-in consent (ADR-0084). Session-only — unlike approveDeviceCodeAction
// above, NOT owner-gated: any signed-in member consents for themself, and the
// resulting app token is bound to their own user id, not the account. Approve
// and deny share one per-user rate budget so a script can't grind either verb.
export async function approveAppDeviceAction(code: string): Promise<{ error?: string }> {
  // revalidate: true (fix round 1) — this mints a durable app token, so a
  // stale/stolen cookie must be rejected the same way any other sensitive,
  // state-changing op does (e.g. changePasswordAction below): re-check the
  // account's current epoch before minting anything a plain read-only render
  // wouldn't need to.
  const s = await requireSession({ revalidate: true });
  if (!rateLimit(`appgrant:${s.userId}`, 20, 10 * 60 * 1000).ok) {
    return { error: "Too many attempts. Try again in a few minutes." };
  }
  // Normalize AFTER the rate-limit check (so a flood of garbage codes still
  // consumes budget) but BEFORE the code ever reaches the API — controller
  // ruling #2, same helper /dashboard/cli-auth's page-level lookup uses.
  const c = normalizeUserCode(code);
  if (!c) return { error: "That code doesn't look right" };
  try {
    await approveAppDeviceCode(callerOf(s), c);
    return {};
  } catch {
    return { error: "Could not sign in. The code may be invalid or expired." };
  }
}

export async function denyAppDeviceAction(code: string): Promise<{ error?: string }> {
  const s = await requireSession();
  if (!rateLimit(`appgrant:${s.userId}`, 20, 10 * 60 * 1000).ok) {
    return { error: "Too many attempts. Try again in a few minutes." };
  }
  const c = normalizeUserCode(code);
  if (!c) return { error: "That code doesn't look right" };
  try {
    await denyDeviceCode(callerOf(s), c);
    return {};
  } catch {
    return { error: "Could not deny. The code may be invalid or expired." };
  }
}

// Revoke a connected app's token (ADR-0084, Profile -> Integrations). Session-only:
// the API 404s a foreign/missing token id, so a forged id from another account
// simply fails rather than revoking someone else's token.
export async function revokeAppTokenAction(id: string): Promise<{ error?: string }> {
  const s = await requireSession();
  if (!rateLimit(`apptoken:${s.userId}`, 30, 10 * 60 * 1000).ok) {
    return { error: "Too many attempts. Try again in a few minutes." };
  }
  try {
    await revokeAppToken(callerOf(s), id);
    revalidatePath("/dashboard/profile");
    return {};
  } catch {
    return { error: "Could not revoke access" };
  }
}
// ─── Player management ────────────────────────────────────────────────────────
// All actions share the same gate: requireSession → getServerForSession →
// ownsOrAdmin check. Mutations return the refreshed PlayerLists on success so
// the UI can update without a separate fetch. Errors are mapped to friendly
// messages ("unknown Minecraft account", "start the server first", generic).

function friendlyPlayerError(e: unknown): string {
  const msg = e instanceof Error ? e.message : String(e);
  if (/unknown minecraft account/i.test(msg)) return "Unknown Minecraft account. Check the player name and try again.";
  if (/start the server first/i.test(msg)) return "Start the server first";
  return "Could not update players";
}

export async function getServerPlayersAction(id: string): Promise<{ lists?: PlayerLists; error?: string }> {
  // Polled every 5 s while the Players tab is visible (PlayerManager): every
  // failure answers { error } so the poller keeps its last lists. The session
  // and server lookups used to sit outside the try and reject its tick()
  // instead (pnl-02).
  const s = await revalidatedSessionOrError();
  if ("error" in s) return s;
  try {
    const srv = await getServerForSession(id, s);
    const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
    if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
    const lists = await getServerPlayers(id, caller);
    return { lists };
  } catch {
    return { error: "Could not load player lists" };
  }
}

export async function setWhitelistEntryAction(id: string, name: string, allowed: boolean): Promise<{ lists?: PlayerLists; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const lists = await setWhitelistEntry(id, name, allowed, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { lists };
  } catch (e) {
    return { error: friendlyPlayerError(e) };
  }
}

export async function setOpEntryAction(id: string, name: string, op: boolean): Promise<{ lists?: PlayerLists; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const lists = await setOpEntry(id, name, op, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { lists };
  } catch (e) {
    return { error: friendlyPlayerError(e) };
  }
}

export async function setBanEntryAction(id: string, name: string, banned: boolean, reason: string): Promise<{ lists?: PlayerLists; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const lists = await setBanEntry(id, name, banned, reason, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { lists };
  } catch (e) {
    return { error: friendlyPlayerError(e) };
  }
}

export async function setIpBanEntryAction(id: string, ip: string, banned: boolean, reason: string): Promise<{ lists?: PlayerLists; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const lists = await setIpBanEntry(id, ip, banned, reason, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { lists };
  } catch (e) {
    return { error: friendlyPlayerError(e) };
  }
}

export async function setWhitelistEnforcedAction(id: string, enforced: boolean): Promise<{ lists?: PlayerLists; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const lists = await setWhitelistEnforced(id, enforced, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { lists };
  } catch (e) {
    return { error: friendlyPlayerError(e) };
  }
}

export async function kickPlayerAction(id: string, name: string, reason: string): Promise<{ lists?: PlayerLists; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const lists = await kickPlayer(id, name, reason, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { lists };
  } catch (e) {
    return { error: friendlyPlayerError(e) };
  }
}

// ─── Scheduled tasks ──────────────────────────────────────────────────────────
// All actions share the same gate: requireSession → getServerForSession →
// ownsOrAdmin check. List/delete return {schedules}; create/setEnabled/runNow
// return {schedule}. Cron-invalid errors are mapped to a friendly message.

function friendlyScheduleError(e: unknown): string {
  const msg = e instanceof Error ? e.message : String(e);
  if (/invalid cron/i.test(msg)) return "Invalid cron expression";
  return "Could not update schedule";
}

export async function listSchedulesAction(id: string): Promise<{ schedules?: Schedule[]; error?: string }> {
  const s = await revalidatedSessionOrError(); // Schedules' first load is a bare .then: see the helper
  if ("error" in s) return s;
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const schedules = await listServerSchedules(id, caller);
    return { schedules };
  } catch {
    return { error: "Could not load schedules" };
  }
}

export async function createScheduleAction(id: string, kind: string, cronExpr: string, command: string): Promise<{ schedule?: Schedule; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const schedule = await createSchedule(id, kind, cronExpr, command, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { schedule };
  } catch (e) {
    return { error: friendlyScheduleError(e) };
  }
}

export async function deleteScheduleAction(id: string, scheduleId: string): Promise<{ schedules?: Schedule[]; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const schedules = await deleteSchedule(id, scheduleId, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { schedules };
  } catch (e) {
    return { error: friendlyScheduleError(e) };
  }
}

export async function setScheduleEnabledAction(id: string, scheduleId: string, enabled: boolean): Promise<{ schedule?: Schedule; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const schedule = await setScheduleEnabled(id, scheduleId, enabled, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { schedule };
  } catch (e) {
    return { error: friendlyScheduleError(e) };
  }
}

export async function runScheduleNowAction(id: string, scheduleId: string): Promise<{ schedule?: Schedule; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const schedule = await runScheduleNow(id, scheduleId, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { schedule };
  } catch (e) {
    return { error: friendlyScheduleError(e) };
  }
}

// ─── Per-server MySQL database ────────────────────────────────────────────────
// All actions share the same gate: requireSession → getServerForSession →
// ownsOrAdmin check. Every action returns {database?, error?}. "Already exists"
// is mapped to a friendly message so the UI can surface it without raw API text.

function friendlyDatabaseError(e: unknown): string {
  const msg = e instanceof Error ? e.message : String(e);
  if (/already exists/i.test(msg)) return "A database already exists for this server";
  // Feature isn't deployed on this server's node (no MariaDB) — honest, not a user error.
  if (/not available/i.test(msg)) return "Databases aren't available on this server's node yet.";
  return "Could not update database";
}

export async function getServerDatabaseAction(id: string): Promise<{ database?: ServerDatabase; error?: string }> {
  const s = await revalidatedSessionOrError(); // Databases' first load is a bare .then: see the helper
  if ("error" in s) return s;
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const database = await getServerDatabase(id, caller);
    return { database };
  } catch {
    return { error: "Could not load database info" };
  }
}

export async function createServerDatabaseAction(id: string): Promise<{ database?: ServerDatabase; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const database = await createServerDatabase(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { database };
  } catch (e) {
    return { error: friendlyDatabaseError(e) };
  }
}

export async function rotateServerDatabasePasswordAction(id: string): Promise<{ database?: ServerDatabase; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const database = await rotateServerDatabasePassword(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { database };
  } catch (e) {
    return { error: friendlyDatabaseError(e) };
  }
}

export async function dropServerDatabaseAction(id: string): Promise<{ database?: ServerDatabase; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const database = await dropServerDatabase(id, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { database };
  } catch (e) {
    return { error: friendlyDatabaseError(e) };
  }
}

// ─── World management ─────────────────────────────────────────────────────────
// All actions share the same gate: requireSession → getServerForSession →
// ownsOrAdmin check. Returns {worlds?, server?, error?}. Error messages:
//   "no such world"             → "World not found"
//   "cannot delete the active world" → preserved as-is (clear enough)
//   "stop the server first"     → preserved as-is (clear instruction)
//   any other FailedPrecondition → the API's text as-is (e.g. the op-guard's
//                                  "… already running for this server …")

// grpcCode is the gRPC status code grpc-gateway puts in an error body.
function grpcCode(e: ApiError): number | undefined {
  try {
    const c = JSON.parse(e.message)?.code;
    return typeof c === "number" ? c : undefined;
  } catch {
    return undefined;
  }
}

const GRPC_FAILED_PRECONDITION = 9;
const GRPC_UNAVAILABLE = 14;

// WORLD_CHANGE_NO_ANSWER is a world reset's, deletion's or version change's
// answer when the panel's own wait ran out (cp()'s 408): the change may well be
// running — saying it failed would be a guess, and the activity log knows.
const WORLD_CHANGE_NO_ANSWER = "No answer in time. It may still be running; the Audit tab shows how it ended.";

function friendlyWorldError(e: unknown): string {
  if (e instanceof ApiError && e.status === 403) return apiMessage(e) ?? "Owner only";
  const msg = e instanceof Error ? e.message : String(e);
  if (/no such world/i.test(msg)) return "World not found";
  if (/cannot delete the active world/i.test(msg)) return "Cannot delete the active world";
  if (/stop the server/i.test(msg)) return "Stop the server first before changing worlds";
  // Any other refusal by the server's state says what is going on in its own
  // words — above all the op-guard's (R-N4 B2): a backup, restore, rename or
  // another world change holds the server. Matched by code, not by text, so a
  // rewording on the API side cannot silently turn it back into the generic
  // fallback, which gives no reason.
  if (e instanceof ApiError && grpcCode(e) === GRPC_FAILED_PRECONDITION) {
    const apiText = apiMessage(e);
    if (apiText) return apiText;
  }
  // A deletion that finished but whose list could not be loaded after (R-N4
  // B7): the API says so — "Could not update world" would call it a failure.
  if (e instanceof ApiError && grpcCode(e) === GRPC_UNAVAILABLE) {
    const apiText = apiMessage(e);
    if (apiText) return apiText;
  }
  return "Could not update world";
}

export async function listServerWorldsAction(id: string): Promise<{ list?: ServerWorldList; error?: string }> {
  const s = await revalidatedSessionOrError(); // Worlds' first load is a bare .then: see the helper
  if ("error" in s) return s;
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const list = await listServerWorlds(id, caller);
    return { list };
  } catch {
    return { error: "Could not load worlds" };
  }
}

export async function setActiveWorldAction(id: string, name: string): Promise<{ server?: import("@/lib/api").Server; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const server = await setActiveWorld(id, name, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { server };
  } catch (e) {
    return { error: friendlyWorldError(e) };
  }
}

export async function deleteServerWorldAction(id: string, name: string): Promise<{ list?: ServerWorldList; error?: string; pending?: true }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const list = await deleteServerWorld(id, name, caller);
    revalidatePath(`/dashboard/servers/${id}`);
    return { list };
  } catch (e) {
    // Snapshotted first (R-N4 B7), a deletion on a large server outlives the
    // request: 504, and it finishes on its own — with no list to return.
    if (e instanceof ApiError && e.status === 504) {
      revalidatePath(`/dashboard/servers/${id}`);
      return { pending: true };
    }
    if (e instanceof ApiError && e.status === 408) return { error: WORLD_CHANGE_NO_ANSWER };
    return { error: friendlyWorldError(e) };
  }
}

// Per-server audit log. Owner-gated — reads activity entries for this server.
export async function listServerAuditAction(id: string, limit?: number): Promise<{ entries?: AuditEntry[]; error?: string }> {
  const s = await requireSession({ revalidate: true });
  const srv = await getServerForSession(id, s);
  const caller: CallerCtx = { account: srv.accountId ?? "", userId: s.userId };
  if (!ownsOrAdmin(s, srv.accountId)) return { error: "Not your server" };
  try {
    const entries = await listServerAudit(id, caller, limit);
    return { entries };
  } catch {
    return { error: "Could not load audit log" };
  }
}

// Support widget: honeypot-dropped, per-IP rate-limited relay to the
// control-plane (which enforces its own 5/hr cap and sends the mail with
// Reply-To). Session is OPTIONAL — the widget also serves anonymous
// marketing-page visitors.
export async function submitSupport(form: FormData): Promise<{ ok?: boolean; error?: string }> {
  // Honeypot: a filled hidden field means a bot. Pretend success — no signal.
  if (String(form.get("website") || "") !== "") return { ok: true };
  const email = String(form.get("email") || "").trim();
  const message = String(form.get("message") || "").trim();
  const page = String(form.get("page") || "").slice(0, 200);
  if (!email || email.length > 254 || !email.includes("@")) {
    return { error: "Enter a valid email address." };
  }
  if (!message) return { error: "Write a message first." };
  if (message.length > 5000) return { error: "Message is too long (5000 characters max)." };
  const ip = await clientIp();
  if (!rateLimit(`support:${ip}`, 5, 60 * 60 * 1000).ok) {
    return { error: "Too many messages. Try again later." };
  }
  const s = readSession((await cookies()).get(COOKIE)?.value);
  try {
    await submitSupportRequest({ email, message, page, accountId: s?.accountId ?? "", clientIp: ip }, s?.userId ?? "");
    return { ok: true };
  } catch (e) {
    if (e instanceof ApiError && e.status === 429) {
      return { error: "Too many messages. Try again later." };
    }
    if (e instanceof ApiError && e.message.includes("not configured")) {
      return { error: "Email isn't available right now. Ping us on Discord instead." };
    }
    return { error: "Could not send right now. Try again shortly." };
  }
}
