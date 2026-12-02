import { AuthForm } from "@/components/AuthForm";
import { login } from "@/app/actions";
import { redirectIfSession } from "@/lib/session";
import { verifyNotice } from "@/lib/verify-notice";
import { safeNext } from "@/lib/safe-next";

// /verify bounces here with ?verified=1 / ?verify=failed for anyone without a
// live session in this browser. Surfacing the flag is the whole reason it exists
// — the form used to render identically either way.
// ?next=<path> carries the pre-login destination (set by middleware's
// /dashboard gate, or a direct link like /device -> /dashboard/cli-auth) —
// validated by safeNext so it can never become an open redirect.
export default async function Login({ searchParams }: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const sp = await searchParams;
  const next = safeNext(typeof sp.next === "string" ? sp.next : null);
  await redirectIfSession(next ?? "/dashboard");
  const notice = verifyNotice(sp);
  return <AuthForm mode="login" action={login} notice={notice ?? undefined} next={next ?? undefined} />;
}
