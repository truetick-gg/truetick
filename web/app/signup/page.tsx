import { AuthForm } from "@/components/AuthForm";
import { BlockByteStrip } from "@/components/BlockByteStrip";
import { signup } from "@/app/actions";
import { UmamiScript } from "@/lib/analytics-script";
import { redirectIfSession } from "@/lib/session";
import { safeNext } from "@/lib/safe-next";

export default async function Signup({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const sp = await searchParams;
  // ?next= from a deep link (modpack CTA, invite, the login page's switch
  // link): validated here and again by signup() before it is redirected to.
  const next = safeNext(typeof sp.next === "string" ? sp.next : null) ?? undefined;
  await redirectIfSession(next ?? "/dashboard");
  const refRaw = sp.ref;
  const referralCode = typeof refRaw === "string" ? refRaw : undefined;
  // /free's CTAs link here with ?intent=free (see FreeAvailability.tsx /
  // free/page.tsx) — threaded through as a hidden field so signup() can
  // emit signup-from-free on a successful submission (Task A4).
  const intentRaw = sp.intent;
  const intent = typeof intentRaw === "string" ? intentRaw : undefined;
  // /free's "Join the waitlist" CTAs link here with ?intent=free&waitlist=1 —
  // threaded through the same way as intent (Task A4) so signup() can
  // actually enroll the account on the free waitlist on success (FIX 1,
  // free-funnel review) instead of the param being dead.
  const waitlistRaw = sp.waitlist;
  const waitlist = typeof waitlistRaw === "string" ? waitlistRaw : undefined;
  return (
    <>
      <BlockByteStrip />
      <AuthForm mode="signup" action={signup} referralCode={referralCode} intent={intent} waitlist={waitlist} next={next} />
      {/* No page-view tracker when the return path carries an invite token:
          it would record the token (and, once loaded, the client-side redirect
          to /invite?token=…). Signup itself is counted server-side. */}
      {next?.startsWith("/invite") ? null : <UmamiScript />}
    </>
  );
}
