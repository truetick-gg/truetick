import { requireSession } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import { notFound } from "next/navigation";
import { listMembers, listInvites, listServers, listAccountAudit, type Server, type AccountAuditEntry } from "@/lib/api";
import { describeAccountAudit } from "@/lib/accountAudit";
import { formatDate } from "@/lib/formatDate";
import { SectionCard } from "@/components/ui";
import { CreateInviteForm } from "@/components/CreateInviteForm";
import { MemberRow } from "@/components/MemberRow";
import { InviteRow } from "@/components/InviteRow";

export const metadata = { title: "Members" };

const th = { padding: "6px 8px", fontWeight: 500 } as const;

export default async function MembersPage() {
  const s = await requireSession({ revalidate: true });
  // Defense-in-depth: layout gates too, but pages render concurrently.
  if (s.memberRole !== "owner") notFound();

  const [members, invites, servers, audit] = await Promise.all([
    listMembers(callerOf(s)),
    listInvites(callerOf(s)),
    // A failure here must not sink the whole page — it only means the invite
    // form and the access matrix degrade to "no servers to pick from" rather
    // than showing a name we didn't actually get from the API.
    listServers(callerOf(s)).catch((): Server[] => []),
    // Same for the history: null = couldn't be read, which the section says
    // instead of drawing an empty list that would read as "nothing happened".
    listAccountAudit(callerOf(s), 30).catch((): AccountAuditEntry[] | null => null),
  ]);
  const serverOptions = servers.map((sv) => ({ id: sv.id, hostname: sv.hostname }));

  // Count owners to determine if remove/role-toggle should be hidden for the last one.
  const ownerCount = members.filter((m) => m.role === "owner").length;

  return (
    <main className="wrap" style={{ paddingTop: 40, paddingBottom: 60 }}>
      <h1 className="section-title" style={{ marginBottom: 8 }}>Members</h1>
      <p className="mono fs-sm" style={{ color: "var(--text-dim)", marginBottom: 28 }}>
        Manage who has access to this account. Owners can invite, remove, and change roles. Members can manage servers.
      </p>

      {/* Every section on the same .block surface as Profile and the server
          page — this screen used to print its form and tables straight onto
          the body grid. */}
      <div className="section-stack">
        <SectionCard title="Invite">
          <CreateInviteForm servers={serverOptions} />
        </SectionCard>

        <SectionCard title={`Members (${members.length})`}>
          <div style={{ overflowX: "auto" }}>
            <table className="mono fs-md">
              <thead>
                <tr style={{ textAlign: "left", color: "var(--text-mute)" }}>
                  <th style={{ ...th, paddingLeft: 0 }}>Email</th>
                  <th style={th}>Role</th>
                  <th style={th}>Access</th>
                  <th style={th}></th>
                </tr>
              </thead>
              <tbody>
                {members.map((m) => (
                  <MemberRow
                    key={m.userId}
                    member={m}
                    isSelf={m.userId === s.userId}
                    isLastOwner={m.role === "owner" && ownerCount <= 1}
                    servers={serverOptions}
                  />
                ))}
              </tbody>
            </table>
          </div>
        </SectionCard>

        {invites.length > 0 && (
          <SectionCard title={`Pending invites (${invites.length})`}>
            <div style={{ overflowX: "auto" }}>
              <table className="mono fs-md">
                <thead>
                  <tr style={{ textAlign: "left", color: "var(--text-mute)" }}>
                    <th style={{ ...th, paddingLeft: 0 }}>Email</th>
                    <th style={th}>Role</th>
                    <th style={th}>Access</th>
                    <th style={th}></th>
                  </tr>
                </thead>
                <tbody>
                  {invites.map((inv) => (
                    <InviteRow key={inv.token} invite={inv} servers={serverOptions} />
                  ))}
                </tbody>
              </table>
            </div>
          </SectionCard>
        )}

        {/* Who removed whom (cedarsmp, 2026-09-28): owners are peers, so this
            is the only place an owner can see another owner's changes.
            Rows exist only from the release that added migration 0086, so
            the empty state must not read as "nothing ever happened". */}
        <SectionCard title="Recent changes" sub="Removals, role changes, server access and accepted invites.">
          {audit === null ? (
            <p className="mono fs-sm" style={{ color: "var(--text-dim)" }}>Couldn&apos;t load the history right now.</p>
          ) : audit.length === 0 ? (
            <p className="mono fs-sm" style={{ color: "var(--text-dim)" }}>Nothing recorded yet. Changes made before this history was added aren&apos;t shown.</p>
          ) : (
            <ul className="mono fs-md" role="list" style={{ listStyle: "none", margin: 0, padding: 0 }}>
              {audit.map((e, i) => (
                <li key={`${e.createdAt}-${i}`} style={{ display: "flex", gap: 14, padding: "6px 0", flexWrap: "wrap" }}>
                  <span style={{ color: "var(--text-mute)", whiteSpace: "nowrap" }}>{formatDate(e.createdAt)}</span>
                  <span>{describeAccountAudit(e, s.userId)}</span>
                </li>
              ))}
            </ul>
          )}
        </SectionCard>
      </div>
    </main>
  );
}
