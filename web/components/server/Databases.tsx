"use client";
import { useState, useEffect, useTransition } from "react";
import {
  getServerDatabaseAction,
  createServerDatabaseAction,
  rotateServerDatabasePasswordAction,
  dropServerDatabaseAction,
} from "@/app/actions";
import { Button, Chip, KV, KVRow, PaneHead, useConfirm } from "@/components/ui";
import { IconBox } from "@/components/icons";
import type { ServerDatabase } from "@/lib/api";

// ---------- main component ----------

export function Databases({ id }: { id: string }) {
  const [database, setDatabase] = useState<ServerDatabase | null>(null);
  const [loadErr, setLoadErr] = useState("");
  const [loaded, setLoaded] = useState(false);
  const [pending, start] = useTransition();
  const [mutateErr, setMutateErr] = useState("");
  const [showPassword, setShowPassword] = useState(false);
  const confirm = useConfirm();

  useEffect(() => {
    getServerDatabaseAction(id).then((r) => {
      setLoaded(true);
      if (r.error) setLoadErr(r.error);
      else if (r.database) setDatabase(r.database);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id]);

  // ---- create ----
  function handleCreate() {
    setMutateErr("");
    start(async () => {
      const r = await createServerDatabaseAction(id);
      if (r.error) setMutateErr(r.error);
      else if (r.database) {
        setDatabase(r.database);
        setShowPassword(false);
      }
    });
  }

  // ---- rotate password ----
  async function handleRotate() {
    const ok = await confirm({
      title: "Rotate database password?",
      body: "A new password will be generated. Update your plugin configs afterward.",
      confirmLabel: "Rotate",
    });
    if (!ok) return;
    setMutateErr("");
    start(async () => {
      const r = await rotateServerDatabasePasswordAction(id);
      if (r.error) setMutateErr(r.error);
      else if (r.database) {
        setDatabase(r.database);
        setShowPassword(false);
      }
    });
  }

  // ---- drop database ----
  async function handleDrop() {
    const ok = await confirm({
      tone: "danger",
      title: "Drop database?",
      body: "All data in this database will be permanently deleted. This cannot be undone.",
      confirmLabel: "Drop database",
    });
    if (!ok) return;
    setMutateErr("");
    start(async () => {
      const r = await dropServerDatabaseAction(id);
      if (r.error) setMutateErr(r.error);
      else if (r.database) {
        setDatabase(r.database);
        setShowPassword(false);
      }
    });
  }

  // ---- loading / error states ----
  if (loadErr) {
    return (
      <p className="mono" style={{ color: "var(--bad)", fontSize: 13 }}>
        Failed to load database info: {loadErr}
      </p>
    );
  }

  if (!loaded) {
    return (
      <p className="mono" style={{ fontSize: 13, color: "var(--text-mute)" }}>
        Loading…
      </p>
    );
  }

  // ---- absent / create state ----
  if (!database || !database.present) {
    return (
      <div style={{ maxWidth: 480 }}>
        <PaneHead title="Database" sub="MySQL · provisioned per server" />
        <p style={{ fontSize: 14, color: "var(--text-dim)", marginBottom: 16 }}>
          Create a MySQL database for plugins (LuckPerms, CoreProtect, …). The database
          and credentials are provisioned automatically.
        </p>
        <Button
          variant="primary"
          disabled={pending}
          busy={pending}
          busyLabel="Creating…"
          aria-label="Create database"
          onClick={handleCreate}
        >
          Create database
        </Button>
        {mutateErr && (
          <p className="mono" style={{ color: /available/i.test(mutateErr) ? "var(--text-mute)" : "var(--bad)", fontSize: 13, marginTop: 10 }}>
            {mutateErr}
          </p>
        )}
      </div>
    );
  }

  // ---- present / connection-details state ----
  const db = database;

  return (
    <div style={{ maxWidth: 540 }}>
      <PaneHead title="Database" sub="MySQL · provisioned per server" />

      {/* Connection details card */}
      <div className="block" style={{ padding: 0, marginBottom: 20 }}>
        <div style={{ display: "flex", alignItems: "center", gap: 12, padding: "14px 16px", borderBottom: "2px solid var(--line)" }}>
          <IconBox size={18} style={{ color: "var(--grass)" }} />
          <strong className="mono" style={{ fontSize: 14, wordBreak: "break-all" }}>{db.dbName}</strong>
          <Chip dot="good" style={{ marginLeft: 4 }}>connected</Chip>
        </div>
        <div style={{ padding: "6px 16px" }}>
          <KV>
            <KVRow k="Host" v={db.host} copy />
            <KVRow k="Port" v={String(db.port)} copy />
            <KVRow k="Database" v={db.dbName} copy />
            <KVRow k="Username" v={db.dbUser} copy />
            <div className="kv-row">
              <span className="k">Password</span>
              <span className="v">{showPassword ? db.dbPassword : "•••••••••••••"}</span>
              <span className="copy">
                <Button
                  aria-label={showPassword ? "Hide password" : "Show password"}
                  onClick={() => setShowPassword((v) => !v)}
                  disabled={pending}
                >
                  {showPassword ? "Hide" : "Show"}
                </Button>
              </span>
            </div>
          </KV>
        </div>
      </div>

      {/* Plugin config hint */}
      <p className="field-hint" style={{ marginBottom: 20 }}>
        Use these credentials in your plugin config (e.g. <code>config.yml</code> or
        {" "}<code>database.conf</code>). The host is the internal MySQL address, reachable
        from the game container.
      </p>

      {/* Actions */}
      <div style={{ display: "flex", gap: 10, flexWrap: "wrap" }}>
        <Button
          disabled={pending}
          aria-label="Rotate password"
          onClick={handleRotate}
        >
          Rotate password
        </Button>
        <Button
          variant="danger"
          disabled={pending}
          aria-label="Drop database"
          onClick={handleDrop}
        >
          Drop database
        </Button>
      </div>

      {mutateErr && (
        <p className="mono" style={{ color: "var(--bad)", fontSize: 13, marginTop: 10 }}>
          {mutateErr}
        </p>
      )}
    </div>
  );
}
