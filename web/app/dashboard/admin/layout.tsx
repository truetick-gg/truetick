import type { ReactNode } from "react";
import { requireAdminShell, canSeeAdminArea } from "@/lib/session";
import { NavLink } from "@/components/NavLink";

export default async function AdminLayout({ children }: { children: ReactNode }) {
  // 404 for everyone below reviewer; the API key never reaches the browser
  // either way. A reviewer passes here and is refused by every page except
  // Contributions, which is why only that tab is rendered for them: a link to
  // a page that answers 404 is a UX bug, not a defence.
  const s = await requireAdminShell();
  const full = canSeeAdminArea(s.role);
  return (
    <main className="wrap" style={{ paddingTop: 40 }}>
      {/* Seven tabs do not fit a phone. .subnav scrolls horizontally rather
          than wrapping to a second row or clipping the tail (Analytics). */}
      <div className="subnav">
        {full && <NavLink href="/dashboard/admin" exact>Overview</NavLink>}
        {full && <NavLink href="/dashboard/admin/accounts">Accounts</NavLink>}
        {full && <NavLink href="/dashboard/admin/servers">Servers</NavLink>}
        {full && <NavLink href="/dashboard/admin/fleet">Fleet</NavLink>}
        {full && <NavLink href="/dashboard/admin/promos">Promos</NavLink>}
        <NavLink href="/dashboard/admin/contributions">Contributions</NavLink>
        {full && <NavLink href="/dashboard/admin/analytics">Analytics</NavLink>}
        {full && <NavLink href="/dashboard/admin/assistant">Assistant</NavLink>}
      </div>
      {children}
    </main>
  );
}
