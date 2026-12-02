import { requireSession } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { notFound } from "next/navigation";
import { CliAuthPanel } from "@/components/CliAuthPanel";
import { AppConsentPanel } from "@/components/AppConsentPanel";
import { getDeviceGrant, ApiError, type DeviceGrant } from "@/lib/api";
import { rateLimit } from "@/lib/ratelimit";
import { normalizeUserCode } from "@/lib/user-code";
import { ActiveAccountNotice } from "@/components/ActiveAccountNotice";
import { myAccounts } from "@/lib/myAccounts";

export const metadata = { title: "Authorize CLI" };

// Fix round 1 item 8: identical wording to the shared appgrant/apptoken
// throttle message in web/app/actions.ts.
const THROTTLE_MESSAGE = "Too many attempts. Try again in a few minutes.";

// The owner-only manual-entry CLI form, unchanged since before ADR-0084
// (ruling #3). Factored out so it can be reused under an error banner (fix
// round 1 item 6: a malformed code must not dead-end an owner's flow) as well
// as its original standalone render.
//
// ApproveDeviceCode mints an account-wide key for the ACTIVE account, so a
// user in more than one account is told which one before approving.
function CliForm({ code, accounts, activeAccountId }: { code?: string; accounts: { accountId: string; name: string }[]; activeAccountId: string }) {
  return (
    <>
      <ActiveAccountNotice accounts={accounts} activeAccountId={activeAccountId} lead="The CLI will get a key for" />
      <h1 className="section-title" style={{ margin: "0 0 8px" }}>Authorize CLI Device</h1>
      <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginBottom: 28 }}>
        A terminal is requesting access to your TrueTick account. Confirm the code matches what your terminal shows, then authorize.
      </p>
      <CliAuthPanel code={code} />
    </>
  );
}

export default async function CliAuthPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const s = await requireSession({ revalidate: true });

  const sp = await searchParams;
  const rawCode = typeof sp.code === "string" ? sp.code : undefined;
  // undefined = no code in the URL at all (manual-entry CLI form below);
  // null = a code was given but doesn't survive normalization (controller
  // ruling #2 — normalize before ANY API call, including this lookup);
  // string = a normalized, well-formed code, either an app grant or a CLI one.
  const code = rawCode !== undefined ? normalizeUserCode(rawCode) : undefined;

  if (code === null) {
    return (
      <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60 }}>
        <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginBottom: 20 }}>
          That code doesn&apos;t look right.
        </p>
        {/* A malformed code is a format problem, not a permission problem —
            an owner still gets the manual-entry form instead of a dead end. */}
        {s.memberRole === "owner" && <CliForm accounts={await myAccounts(s.accountId, s.userId).catch(() => [])} activeAccountId={s.accountId} />}
      </main>
    );
  }

  if (code) {
    // App sign-in (ADR-0084): a code identifies an app device grant iff the
    // lookup returns a non-empty clientId — the CLI's own device-grants carry
    // clientId "" and fall through to the existing owner-only CLI branch
    // below. The lookup shares the approve/deny rate budget (controller
    // ruling #1): an over-budget page load renders an honest throttle
    // message instead of calling the API, rather than a lookup-only request
    // quietly bypassing it.
    if (!rateLimit(`appgrant:${s.userId}`, 20, 10 * 60 * 1000).ok) {
      return (
        <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60 }}>
          <p className="mono fs-sm" style={{ color: "var(--text-dim)" }}>
            {THROTTLE_MESSAGE}
          </p>
        </main>
      );
    }

    let grant: DeviceGrant | null = null;
    // Only a CONFIRMED 404 means the code doesn't exist at all (expired,
    // already used, or never valid) — a live CLI device-grant is a 200 with
    // clientId "", not a 404, so this never misclassifies the CLI's own
    // codes. Any OTHER failure (timeout, deploy blip) tells us nothing, so it
    // falls through to the pre-existing owner-gated CLI branch unchanged
    // (rule 5: never assert a state we haven't confirmed).
    let confirmedNotFound = false;
    try {
      grant = await getDeviceGrant(callerOf(s), code);
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) confirmedNotFound = true;
    }

    if (grant && grant.clientId) {
      return (
        <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60 }}>
          <AppConsentPanel code={code} grant={grant} email={s.email} />
        </main>
      );
    }

    // Fix round 1 item 7: a non-owner following a dead app-sign-in link used
    // to hit notFound() — indistinguishable from "you don't have access" when
    // the real story is "this code is gone". An owner keeps the existing CLI
    // fallthrough below (ruling #3) since a confirmed-gone code here might
    // still be their own valid, unrelated CLI flow rendering fresh.
    if (confirmedNotFound && s.memberRole !== "owner") {
      return (
        <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60 }}>
          <p className="mono fs-sm" style={{ color: "var(--text-dim)" }}>
            This code has expired or was already used. Start sign-in again from the app.
          </p>
        </main>
      );
    }
  }

  // Defense-in-depth: layout gates too, but pages render concurrently.
  if (s.memberRole !== "owner") notFound();

  return (
    <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60 }}>
      <CliForm code={code} accounts={await myAccounts(s.accountId, s.userId).catch(() => [])} activeAccountId={s.accountId} />
    </main>
  );
}
