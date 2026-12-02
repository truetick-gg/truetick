"use client";
import { useState, useTransition } from "react";
import { useRouter } from "next/navigation";
import { type ApiKey } from "@/lib/api";
import { createApiKeyAction, revokeApiKeyAction } from "@/app/actions";
import { Button, CopyChip, SectionCard, useConfirm } from "@/components/ui";
import { IconTrash } from "@/components/icons";

const SCOPES = [
  { value: "servers:read", label: "Servers — read" },
  { value: "servers:write", label: "Servers — write" },
  { value: "console", label: "Console" },
  { value: "files:read", label: "Files — read" },
  { value: "files:write", label: "Files — write" },
  { value: "backups", label: "Backups" },
  { value: "billing:read", label: "Billing — read" },
];

function formatUnix(ts: number): string {
  if (!ts) return "—";
  const d = new Date(ts * 1000);
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getUTCFullYear()}-${p(d.getUTCMonth() + 1)}-${p(d.getUTCDate())}`;
}

// ─── Create form ─────────────────────────────────────────────────────────────

function CreateKeyForm({ onCreated }: { onCreated: (secret: string, prefix: string) => void }) {
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<string[]>([]);
  const [error, setError] = useState("");
  const [pending, start] = useTransition();

  function toggleScope(scope: string) {
    setScopes((prev) =>
      prev.includes(scope) ? prev.filter((s) => s !== scope) : [...prev, scope],
    );
  }

  function submit(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    start(async () => {
      const r = await createApiKeyAction(name, scopes);
      if (r.error) {
        setError(r.error);
      } else {
        onCreated(r.secret!, r.prefix!);
        setName("");
        setScopes([]);
      }
    });
  }

  return (
    <form onSubmit={submit} style={{ maxWidth: 540 }}>
      <div style={{ marginBottom: 14 }}>
        <label className="mono fs-xs" style={{ display: "block", color: "var(--text-mute)", marginBottom: 4, textTransform: "uppercase", letterSpacing: "0.05em" }}>
          Key name
        </label>
        <input
          className="field field--block"
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="e.g. CI deploy"
          disabled={pending}
          required
          aria-label="Key name"
          style={{ maxWidth: 320 }}
        />
      </div>

      <fieldset style={{ border: "none", padding: 0, margin: "0 0 16px" }}>
        <legend className="mono fs-xs" style={{ color: "var(--text-mute)", textTransform: "uppercase", letterSpacing: "0.05em", marginBottom: 8 }}>
          Scopes
        </legend>
        <div style={{ display: "flex", flexWrap: "wrap", gap: "8px 16px" }}>
          {SCOPES.map((s) => (
            <label key={s.value} className="mono fs-sm" style={{ display: "flex", alignItems: "center", gap: 6, cursor: "pointer", color: "var(--text-dim)" }}>
              <input
                type="checkbox"
                checked={scopes.includes(s.value)}
                onChange={() => toggleScope(s.value)}
                disabled={pending}
                style={{ accentColor: "var(--grass)" }}
              />
              {s.label}
            </label>
          ))}
        </div>
      </fieldset>

      {error && (
        <p role="alert" className="mono fs-xs" style={{ color: "var(--bad)", marginBottom: 10 }}>
          {error}
        </p>
      )}

      <Button type="submit" variant="primary" disabled={pending} busy={pending} busyLabel="Creating…">
        Create key
      </Button>
    </form>
  );
}

// ─── Secret reveal box (shown once after creation) ────────────────────────────

function SecretBox({ secret, onDismiss }: { secret: string; onDismiss: () => void }) {
  return (
    <div
      style={{
        background: "var(--surface-2)",
        border: "2px solid var(--grass)",
        padding: "16px 20px",
        maxWidth: 640,
      }}
    >
      <p className="mono fs-xs" style={{ color: "var(--grass)", marginBottom: 8, textTransform: "uppercase", letterSpacing: "0.05em" }}>
        Key created. Copy it now
      </p>
      <p className="mono fs-xs" style={{ color: "var(--text-dim)", marginBottom: 12 }}>
        This is the only time the full key will be shown, so store it somewhere safe.
      </p>
      <div style={{ marginBottom: 12 }}>
        <CopyChip text={secret} />
      </div>
      <button
        type="button" className="mono fs-xs"
        onClick={onDismiss}
        style={{ color: "var(--text-mute)", background: "none", border: "none", cursor: "pointer", padding: 0 }}>
        Done, I&apos;ve saved it
      </button>
    </div>
  );
}

// ─── Key row ─────────────────────────────────────────────────────────────────

function KeyRow({ apiKey, onRevoke }: { apiKey: ApiKey; onRevoke: (id: string) => Promise<void> }) {
  const confirm = useConfirm();
  const [revoking, start] = useTransition();

  async function handleRevoke() {
    const ok = await confirm({
      tone: "danger",
      icon: <IconTrash size={16} />,
      title: "Revoke API key?",
      body: `Key "${apiKey.name}" (${apiKey.prefix}…) will stop working immediately.`,
      confirmLabel: "Revoke",
      busyLabel: "Revoking…",
      run: () => onRevoke(apiKey.id),
    });
    if (!ok) return;
  }

  return (
    <tr style={{ borderTop: "1px solid var(--line-soft)" }}>
      <td style={{ padding: "10px 8px 10px 0", fontWeight: 500 }}>
        <span className="mono fs-sm">{apiKey.name}</span>
      </td>
      <td style={{ padding: "10px 8px" }}>
        <span className="mono fs-xs" style={{ color: "var(--text-mute)" }}>{apiKey.prefix}…</span>
      </td>
      <td style={{ padding: "10px 8px" }}>
        <span className="mono fs-xs" style={{ color: "var(--text-dim)" }}>
          {apiKey.scopes.join(", ")}
        </span>
      </td>
      <td style={{ padding: "10px 8px", whiteSpace: "nowrap" }}>
        <span className="mono fs-xs" style={{ color: "var(--text-mute)" }}>{formatUnix(apiKey.createdAtUnix)}</span>
      </td>
      <td style={{ padding: "10px 8px", whiteSpace: "nowrap" }}>
        <span className="mono fs-xs" style={{ color: "var(--text-mute)" }}>{formatUnix(apiKey.lastUsedAtUnix)}</span>
      </td>
      <td style={{ padding: "10px 0 10px 8px", textAlign: "right" }}>
        <button
          type="button"
          onClick={handleRevoke}
          disabled={revoking || apiKey.revoked}
          aria-label={`Revoke ${apiKey.name}`}
          style={{
            background: "none",
            border: "none",
            cursor: apiKey.revoked ? "default" : "pointer",
            color: apiKey.revoked ? "var(--text-mute)" : "var(--bad)",
            padding: "2px 4px",
            opacity: apiKey.revoked ? 0.4 : 1,
          }}
        >
          <IconTrash size={14} />
        </button>
      </td>
    </tr>
  );
}

// ─── Main panel ──────────────────────────────────────────────────────────────

export function ApiKeysPanel({ keys: initialKeys }: { keys: ApiKey[] }) {
  const router = useRouter();
  const [keys, setKeys] = useState<ApiKey[]>(initialKeys);
  const [newSecret, setNewSecret] = useState<{ secret: string; prefix: string } | null>(null);

  function handleCreated(secret: string, prefix: string) {
    setNewSecret({ secret, prefix });
    router.refresh();
  }

  async function handleRevoke(id: string) {
    const r = await revokeApiKeyAction(id);
    if (r.error) throw new Error(r.error);
    // Optimistically mark as revoked in local state.
    setKeys((prev) => prev.map((k) => (k.id === id ? { ...k, revoked: true } : k)));
    router.refresh();
  }

  const activeKeys = keys.filter((k) => !k.revoked);
  const revokedKeys = keys.filter((k) => k.revoked);

  return (
    <div className="section-stack">
      {newSecret && (
        <SecretBox
          secret={newSecret.secret}
          onDismiss={() => setNewSecret(null)}
        />
      )}

      {/* Each section on the same .block surface as the rest of the panel —
          this screen used to print its form and both tables straight onto the
          body grid. */}
      <SectionCard title="Create key">
        <CreateKeyForm onCreated={handleCreated} />
        {activeKeys.length === 0 && !newSecret && (
          <p className="mono fs-sm" style={{ color: "var(--text-mute)", marginTop: 16 }}>
            No active keys yet.
          </p>
        )}
      </SectionCard>

      {activeKeys.length > 0 && (
        <SectionCard title={`Active keys (${activeKeys.length})`}>
          <div style={{ overflowX: "auto" }}>
            <table className="mono fs-sm">
              <thead>
                <tr className="fs-xs" style={{ textAlign: "left", color: "var(--text-mute)"}}>
                  <th style={{ padding: "6px 8px 6px 0", fontWeight: 500 }}>Name</th>
                  <th style={{ padding: "6px 8px", fontWeight: 500 }}>Prefix</th>
                  <th style={{ padding: "6px 8px", fontWeight: 500 }}>Scopes</th>
                  <th style={{ padding: "6px 8px", fontWeight: 500 }}>Created</th>
                  <th style={{ padding: "6px 8px", fontWeight: 500 }}>Last used</th>
                  <th style={{ padding: "6px 0 6px 8px", fontWeight: 500 }}></th>
                </tr>
              </thead>
              <tbody>
                {activeKeys.map((k) => (
                  <KeyRow key={k.id} apiKey={k} onRevoke={handleRevoke} />
                ))}
              </tbody>
            </table>
          </div>
        </SectionCard>
      )}

      {revokedKeys.length > 0 && (
        <SectionCard title={`Revoked (${revokedKeys.length})`}>
          <div style={{ overflowX: "auto" }}>
            <table className="mono fs-sm">
              <thead>
                <tr className="fs-xs" style={{ textAlign: "left", color: "var(--text-mute)"}}>
                  <th style={{ padding: "6px 8px 6px 0", fontWeight: 500 }}>Name</th>
                  <th style={{ padding: "6px 8px", fontWeight: 500 }}>Prefix</th>
                  <th style={{ padding: "6px 8px", fontWeight: 500 }}>Scopes</th>
                  <th style={{ padding: "6px 8px", fontWeight: 500 }}>Created</th>
                  <th style={{ padding: "6px 8px", fontWeight: 500 }}>Last used</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {revokedKeys.map((k) => (
                  <KeyRow key={k.id} apiKey={k} onRevoke={handleRevoke} />
                ))}
              </tbody>
            </table>
          </div>
        </SectionCard>
      )}
    </div>
  );
}
