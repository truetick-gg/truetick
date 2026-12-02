"use client";
import { useRouter } from "next/navigation";
import { type AppTokenInfo } from "@/lib/api";
import { revokeAppTokenAction } from "@/app/actions";
import { Button, useConfirm } from "@/components/ui";
import { IconTrash } from "@/components/icons";

// createdAtUnix/lastUsedAtUnix arrive as strings (proto3 int64 -> JSON string,
// see web/lib/api.ts). "0" means "never used" — a real epoch-zero timestamp
// would never occur for a token minted after this feature shipped, so 0 is an
// unambiguous sentinel, not a guess.
function formatUnixDate(unix: string): string {
  const n = Number(unix);
  if (!n) return "";
  const d = new Date(n * 1000);
  const p = (v: number) => String(v).padStart(2, "0");
  return `${d.getUTCFullYear()}-${p(d.getUTCMonth() + 1)}-${p(d.getUTCDate())}`;
}

function AppTokenRow({ token, onRevoke }: { token: AppTokenInfo; onRevoke: (id: string) => Promise<void> }) {
  const confirm = useConfirm();

  async function handleRevoke() {
    await confirm({
      tone: "danger",
      icon: <IconTrash size={16} />,
      title: "Revoke access?",
      body: `${token.clientName || "This app"} will no longer be signed in as you.`,
      confirmLabel: "Revoke",
      busyLabel: "Revoking…",
      run: () => onRevoke(token.id),
    });
  }

  return (
    <div
      style={{
        display: "flex", alignItems: "center", justifyContent: "space-between",
        gap: 12, padding: "12px 0", borderTop: "1px solid var(--line-soft)",
      }}
    >
      <div>
        <div className="mono fs-sm">{token.clientName || token.clientId}</div>
        <div className="mono fs-xs" style={{ color: "var(--text-mute)" }}>
          {/* "0" means the field wasn't populated (never a real epoch-zero
              timestamp) — showing "Signed in 1970-01-01" would be an
              invented number, so the whole clause is omitted instead. */}
          {Number(token.createdAtUnix) !== 0 && `Signed in ${formatUnixDate(token.createdAtUnix)} · `}
          {Number(token.lastUsedAtUnix) === 0 ? "Never used" : `Last used ${formatUnixDate(token.lastUsedAtUnix)}`}
        </div>
      </div>
      <Button type="button" variant="ghost" onClick={handleRevoke} aria-label={`Revoke ${token.clientName || token.clientId}`}>
        <IconTrash size={14} /> Revoke
      </Button>
    </div>
  );
}

export function ConnectedApps({ tokens }: { tokens: AppTokenInfo[] | null }) {
  const router = useRouter();

  // null (couldn't load) is distinct from [] (confirmed empty) — never
  // collapse a fetch failure into "you have no apps" (rule 5/6).
  if (tokens === null) {
    return (
      <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
        Connected apps couldn&apos;t be loaded right now.
      </p>
    );
  }
  if (tokens.length === 0) {
    return (
      <p className="mono fs-sm" style={{ color: "var(--text-mute)" }}>
        No apps are signed in to your account.
      </p>
    );
  }

  async function onRevoke(id: string) {
    const r = await revokeAppTokenAction(id);
    if (r.error) throw new Error(r.error);
    router.refresh();
  }

  return (
    <div>
      {tokens.map((t) => (
        <AppTokenRow key={t.id} token={t} onRevoke={onRevoke} />
      ))}
    </div>
  );
}
