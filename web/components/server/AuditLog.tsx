"use client";
import { useState, useEffect, useTransition, type ReactNode } from "react";
import { listServerAuditAction } from "@/app/actions";
import { Button, Empty, Field, PaneHead, ScrollArea } from "@/components/ui";
import {
  IconPlay, IconServer, IconSliders, IconUsers, IconBox,
  IconFolder, IconClock, IconArchive, IconReload,
  IconDownload, IconUpload, IconZap,
} from "@/components/icons";
import { formatDate } from "@/lib/formatDate";
import type { AuditEntry } from "@/lib/api";

// Action prefix categories for the filter dropdown.
const CATEGORIES: { value: string; label: string }[] = [
  { value: "all", label: "All categories" },
  { value: "power", label: "Power" },
  { value: "server", label: "Server" },
  { value: "settings", label: "Settings" },
  { value: "players", label: "Players" },
  { value: "world", label: "World" },
  { value: "file", label: "Files" },
  { value: "mods", label: "Mods" },
  { value: "network", label: "Network" },
  { value: "database", label: "Database" },
  { value: "sftp", label: "SFTP" },
  { value: "schedule", label: "Schedule" },
  { value: "backup", label: "Backup" },
];

function entryPrefix(action: string): string {
  const dot = action.indexOf(".");
  return dot === -1 ? action : action.slice(0, dot);
}

// Timeline icon by action prefix — purely cosmetic; falls back to a neutral mark.
function iconFor(prefix: string): ReactNode {
  switch (prefix) {
    case "power": return <IconPlay size={15} />;
    case "server": return <IconServer size={15} />;
    case "settings": return <IconSliders size={15} />;
    case "players": return <IconUsers size={15} />;
    case "world": return <IconBox size={15} />;
    case "file": return <IconFolder size={15} />;
    case "mods": return <IconDownload size={15} />;
    case "network": return <IconZap size={15} />;
    case "database": return <IconBox size={15} />;
    // Not IconFolder: file.* and sftp.* used to share it, so a support agent
    // scanning the timeline could not tell a file-manager delete from an SFTP
    // credential change at a glance.
    case "sftp": return <IconUpload size={15} />;
    case "schedule": return <IconClock size={15} />;
    case "backup": return <IconArchive size={15} />;
    default: return <IconReload size={15} />;
  }
}

export function AuditLog({ id }: { id: string }) {
  const [entries, setEntries] = useState<AuditEntry[]>([]);
  const [loadErr, setLoadErr] = useState("");
  const [loaded, setLoaded] = useState(false);
  const [category, setCategory] = useState("all");
  const [pending, start] = useTransition();

  function load() {
    start(async () => {
      const r = await listServerAuditAction(id);
      setLoaded(true);
      if (r.error) {
        setLoadErr(r.error);
      } else {
        setEntries(r.entries ?? []);
        setLoadErr("");
      }
    });
  }

  useEffect(() => {
    load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id]);

  const filtered = category === "all"
    ? entries
    : entries.filter((e) => entryPrefix(e.action) === category);

  return (
    <div>
      <PaneHead
        title="Audit log"
        sub="who did what · newest 100 entries"
        end={
          <span style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
            <Field
              as="select"
              className="field--sm"
              value={category}
              onChange={(ev) => setCategory((ev.target as HTMLSelectElement).value)}
              aria-label="Category filter"
            >
              {CATEGORIES.map((c) => (
                <option key={c.value} value={c.value}>{c.label}</option>
              ))}
            </Field>
            <Button onClick={load} disabled={pending} aria-label="Refresh">
              {pending ? "Refreshing…" : "Refresh"}
            </Button>
          </span>
        }
      />

      {/* Error */}
      {loadErr && (
        <p className="mono fs-sm" style={{ color: "var(--bad)"}}>
          {loadErr}
        </p>
      )}

      {/* Loading skeleton */}
      {!loaded && !loadErr && (
        <p className="mono fs-sm" style={{ color: "var(--text-mute)"}}>Loading…</p>
      )}

      {/* Empty state */}
      {loaded && !loadErr && filtered.length === 0 && (
        <Empty title="No activity recorded yet" />
      )}

      {/* Audit timeline */}
      {loaded && !loadErr && filtered.length > 0 && (
        <ScrollArea maxHeight={360}>
          <div className="audit">
            {filtered.map((e, i) => (
              <div className="audit-row" key={i}>
                <span className="ar-ico">{iconFor(entryPrefix(e.action))}</span>
                <div className="ar-body">
                  <div className="ar-what">{e.action}</div>
                  {e.detail ? (
                    <div className="ar-who" style={{ color: "var(--text-dim)" }}>{e.detail}</div>
                  ) : null}
                  <div className="ar-who">
                    {e.accountId.slice(0, 8)}
                    {e.userId ? <span>:{e.userId.slice(0, 8)}</span> : null}
                    {e.actorKind === "assistant" ? <span> · via assistant</span> : null}
                  </div>
                </div>
                <span className="ar-when">{formatDate(e.createdAt)}</span>
              </div>
            ))}
          </div>
        </ScrollArea>
      )}
    </div>
  );
}
