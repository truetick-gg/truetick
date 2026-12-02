import Link from "next/link";
import { notFound } from "next/navigation";
import { getCapacity, listServers, getRegions, getMinecraftVersions, getAccountLimits, getFreeUsage } from "@/lib/api";
import { requireSession } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { CreateServerForm } from "@/components/CreateServerForm";
import { ActiveAccountNotice } from "@/components/ActiveAccountNotice";
import { myAccounts } from "@/lib/myAccounts";

export const metadata = { title: "New server" };

export default async function NewServer({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const sp = await searchParams;
  // Deep link from marketing modpack pages: /dashboard/servers/new?modpack=<slug>&platform=modrinth|curseforge.
  // Only modrinth/curseforge are accepted; anything else (or a missing/empty
  // slug) falls back to no prefill — default modrinth, never trust the raw param.
  const mp = typeof sp.modpack === "string" && sp.modpack ? {
    slug: sp.modpack,
    platform: sp.platform === "curseforge" ? "curseforge" : "modrinth",
  } : undefined;
  const initialPlan = sp.plan === "free" || sp.plan === "flat" ? sp.plan : undefined;
  const s = await requireSession();
  // A "limited" member cannot create servers: CreateServer is gated at
  // "member" (internal/api/service.go CreateServer). Task 10 removed every
  // LINK here for that role, but the route itself stayed open, and typing the
  // URL rendered the full cockpit — with getAccountLimits returning 403 and
  // the .catch below substituting an invented 16 GB ceiling into the RAM
  // picker, behind a button the API refuses anyway. Same notFound() idiom the
  // owner-only pages use (wallet, members, api-keys, cli-auth).
  if (s.memberRole === "limited") notFound();
  const [cap, servers, regions, mcv, limits, freeUsage] = await Promise.all([
    getCapacity(callerOf(s)),
    listServers(callerOf(s)),
    getRegions(),
    // Live version list — fall back to the form's static list on failure.
    getMinecraftVersions().catch(() => ({ versions: [] as string[], latest: "" })),
    getAccountLimits(callerOf(s)).catch(() => ({ maxRamMb: 16384, maxServers: 0, discountBps: 0 })),
    // Real free-tier grant hours for the Free chip — fetch failure -> null
    // (fail-soft, no invented number; the form hides the chip entirely).
    getFreeUsage(callerOf(s)).catch(() => null),
  ]);
  const grantHours = freeUsage ? Math.floor(freeUsage.grantSeconds / 3600) : null;
  const accounts = await myAccounts(s.accountId, s.userId).catch(() => []);
  return (
    <main className="wrap" style={{ maxWidth: 1040, padding: "44px 28px 80px" }}>
      <Link href="/dashboard" className="mono fs-sm" style={{ color: "var(--text-mute)"}}>← Servers</Link>
      <h1 className="section-title" style={{ margin: "10px 0 24px", fontSize: 46 }}>New server</h1>
      <ActiveAccountNotice accounts={accounts} activeAccountId={s.accountId} lead="The server will be created in, and billed to," />
      <CreateServerForm
        cap={cap}
        cfEnabled={process.env.NEXT_PUBLIC_CF_ENABLED === "1"}
        domain={process.env.DOMAIN}
        count={servers.length}
        accountCap={cap.maxServersPerAccount}
        regions={regions}
        versions={mcv.versions}
        latest={mcv.latest}
        maxRamMb={limits.maxRamMb}
        discountBps={limits.discountBps}
        initialModpack={mp}
        initialPlan={initialPlan}
        grantHours={grantHours}
      />
    </main>
  );
}
