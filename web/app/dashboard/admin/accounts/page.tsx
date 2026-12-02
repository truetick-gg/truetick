import { adminListAccounts } from "@/lib/api";
import { callerOf } from "@/lib/caller";
import { requireStaff } from "@/lib/session";
import { SectionCard } from "@/components/ui";
import { AccountsTable } from "@/components/admin/AccountsTable";

export const metadata = { title: "Admin · Accounts" };

export default async function AdminAccounts() {
  // Layout gates too, but pages render concurrently with layouts — keep auth next to the data.
  const s = await requireStaff();
  const accounts = await adminListAccounts(callerOf(s));
  return (
    <>
      <h1 className="section-title" style={{ marginBottom: 20 }}>Admin · Accounts</h1>
      {/* Same .block surface as Overview's tiles — the table used to sit on the body grid. */}
      <SectionCard>
        <AccountsTable accounts={accounts} />
      </SectionCard>
    </>
  );
}
