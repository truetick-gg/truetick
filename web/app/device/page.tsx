import { redirect } from "next/navigation";
import { normalizeUserCode } from "@/lib/user-code";

// Short verification URI for device sign-in (RFC 8628 `verification_uri`,
// ADR-0084). The consent screen lives under /dashboard so the session gate and
// login return-to apply unchanged. The code is normalized here (controller
// ruling: normalize before any API call AND in the /device redirect) — a
// value that doesn't survive normalization is dropped rather than forwarded,
// which falls back to the plain "enter code manually" form instead of a
// confusing downstream lookup failure.
export default async function Device({ searchParams }: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const raw = (await searchParams).code;
  const normalized = typeof raw === "string" ? normalizeUserCode(raw) : null;
  const q = normalized ? `?code=${encodeURIComponent(normalized)}` : "";
  redirect(`/dashboard/cli-auth${q}`);
}
