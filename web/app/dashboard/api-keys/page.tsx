import { requireSession } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { notFound } from "next/navigation";
import { listApiKeys } from "@/lib/api";
import { ApiKeysPanel } from "@/components/ApiKeysPanel";
import { ActiveAccountNotice } from "@/components/ActiveAccountNotice";
import { myAccounts } from "@/lib/myAccounts";

export const metadata = { title: "API Keys" };

export default async function ApiKeysPage() {
  const s = await requireSession({ revalidate: true });
  // Defense-in-depth: layout gates too, but pages render concurrently.
  if (s.memberRole !== "owner") notFound();

  const keys = await listApiKeys(callerOf(s)).catch(() => []);
  const accounts = await myAccounts(s.accountId, s.userId).catch(() => []);

  return (
    <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60 }}>
      <ActiveAccountNotice accounts={accounts} activeAccountId={s.accountId} lead="Keys created here act for" />
      <h1 className="section-title" style={{ margin: "0 0 8px" }}>API Keys</h1>
      <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginBottom: 28 }}>
        Create long-lived keys to access the TrueTick API programmatically. Keys are shown once, so store them securely.
      </p>
      <ApiKeysPanel keys={keys} />
    </main>
  );
}
