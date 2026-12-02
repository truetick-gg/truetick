"use client";
import { useState, useEffect, useTransition } from "react";
import {
  listSchedulesAction,
  createScheduleAction,
  deleteScheduleAction,
  setScheduleEnabledAction,
  runScheduleNowAction,
} from "@/app/actions";
import { Button, Chip, Empty, Field, FieldLabel, FieldHint, PaneHead, ScrollArea, useConfirm } from "@/components/ui";
import { IconClock } from "@/components/icons";
import { formatDate } from "@/lib/formatDate";
import type { Schedule } from "@/lib/api";

// ---------- helpers ----------

const KIND_LABELS: Record<string, string> = {
  restart: "Restart",
  command: "Command",
  backup: "Backup",
};

function kindLabel(kind: string): string {
  return KIND_LABELS[kind] ?? kind;
}

function LastRunLine({ s }: { s: Schedule }) {
  if (!s.lastStatus) {
    return (
      <span className="mono" style={{ fontSize: 12, color: "var(--text-mute)" }}>
        Never run
      </span>
    );
  }
  const color =
    s.lastStatus === "ok"
      ? "var(--grass)"
      : s.lastStatus === "skipped"
      ? "var(--text-mute)"
      : "var(--bad)";
  return (
    <span className="mono" style={{ fontSize: 12 }}>
      <span style={{ color }}>{s.lastStatus}</span>
      {s.lastRunAt ? <> · {formatDate(s.lastRunAt)}</> : null}
      {s.lastStatus === "failed" && s.lastError ? (
        <span style={{ color: "var(--bad)" }}> — {s.lastError}</span>
      ) : null}
    </span>
  );
}

// ---------- main component ----------

export function Schedules({ id, schedules: initial }: { id: string; schedules?: Schedule[] }) {
  const [list, setList] = useState<Schedule[]>(initial ?? []);
  const [loadErr, setLoadErr] = useState("");
  const [loaded, setLoaded] = useState(!!initial?.length);
  const [pending, start] = useTransition();
  const confirm = useConfirm();

  // Create-form state
  const [kind, setKind] = useState("restart");
  const [cron, setCron] = useState("");
  const [command, setCommand] = useState("");
  const [createErr, setCreateErr] = useState("");

  // Per-row errors: scheduleId → message
  const [rowErrs, setRowErrs] = useState<Record<string, string>>({});

  useEffect(() => {
    // Only fetch if no initial data was passed
    if (initial && initial.length > 0) return;
    listSchedulesAction(id).then((r) => {
      setLoaded(true);
      if (r.error) setLoadErr(r.error);
      else setList(r.schedules ?? []);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id]);

  function setRowErr(sid: string, msg: string) {
    setRowErrs((prev) => ({ ...prev, [sid]: msg }));
  }

  function clearRowErr(sid: string) {
    setRowErrs((prev) => {
      const next = { ...prev };
      delete next[sid];
      return next;
    });
  }

  // ---- create ----
  function handleCreate() {
    const cronTrimmed = cron.trim();
    const cmdTrimmed = command.trim();
    if (!cronTrimmed) return;
    setCreateErr("");
    start(async () => {
      const r = await createScheduleAction(id, kind, cronTrimmed, kind === "command" ? cmdTrimmed : "");
      if (r.error) {
        setCreateErr(r.error);
      } else if (r.schedule) {
        setList((prev) => [...prev, r.schedule!]);
        setCron("");
        setCommand("");
      }
    });
  }

  // ---- toggle enabled ----
  function handleToggle(s: Schedule, next: boolean) {
    clearRowErr(s.id);
    start(async () => {
      const r = await setScheduleEnabledAction(id, s.id, next);
      if (r.error) setRowErr(s.id, r.error);
      else if (r.schedule) setList((prev) => prev.map((x) => (x.id === s.id ? r.schedule! : x)));
    });
  }

  // ---- run now ----
  function handleRunNow(s: Schedule) {
    clearRowErr(s.id);
    start(async () => {
      const r = await runScheduleNowAction(id, s.id);
      if (r.error) setRowErr(s.id, r.error);
      else if (r.schedule) setList((prev) => prev.map((x) => (x.id === s.id ? r.schedule! : x)));
    });
  }

  // ---- delete ----
  async function handleDelete(s: Schedule) {
    const ok = await confirm({
      tone: "danger",
      title: "Delete schedule?",
      body: `Remove the "${kindLabel(s.kind)}" schedule (${s.cronExpr})? This cannot be undone.`,
      confirmLabel: "Delete schedule",
    });
    if (!ok) return;
    clearRowErr(s.id);
    start(async () => {
      const r = await deleteScheduleAction(id, s.id);
      if (r.error) setRowErr(s.id, r.error);
      else setList(r.schedules ?? []);
    });
  }

  // ---- loading / error states ----
  if (loadErr) {
    return (
      <p className="mono" style={{ color: "var(--bad)", fontSize: 13 }}>
        Failed to load schedules: {loadErr}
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

  return (
    <div style={{ maxWidth: 680 }}>
      <PaneHead title="Schedules" sub="cron tasks · times in server timezone (UTC)" />

      {/* ---- Schedule list ---- */}
      <ScrollArea maxHeight={320}>
        {list.length === 0 ? (
          <Empty
            title="No schedules"
            body="Automated tasks will appear here."
            cube={false}
          />
        ) : (
          <div style={{ display: "grid", gap: 10, marginBottom: 24 }}>
            {list.map((s) => (
              <div key={s.id}>
                <div className="lrow">
                  <IconClock size={18} className="lr-ico" />
                  <div style={{ minWidth: 0 }}>
                    <div className="lr-name">{kindLabel(s.kind)}</div>
                    <div className="lr-meta">
                      <code>{s.cronExpr}</code>
                      {s.kind === "command" && s.command ? <> · {s.command}</> : null}
                      {" · "}
                      <LastRunLine s={s} />
                    </div>
                  </div>
                  <span className="lr-end">
                    <Chip dot={s.enabled ? "good" : "mute"}>{s.enabled ? "active" : "paused"}</Chip>
                    <button
                      type="button"
                      className={"tgl" + (s.enabled ? " on" : "")}
                      role="switch"
                      aria-checked={s.enabled}
                      aria-label={`${s.enabled ? "Disable" : "Enable"} ${kindLabel(s.kind)} schedule`}
                      disabled={pending}
                      onClick={() => handleToggle(s, !s.enabled)}
                      style={{ margin: 0 }}
                    >
                      <i />
                    </button>
                    <Button disabled={pending} aria-label="Run now" onClick={() => handleRunNow(s)}>
                      Run now
                    </Button>
                    <Button
                      variant="danger"
                      disabled={pending}
                      aria-label={`Delete schedule ${s.id}`}
                      onClick={() => handleDelete(s)}
                    >
                      Delete
                    </Button>
                  </span>
                </div>

                {/* Per-row error */}
                {rowErrs[s.id] && (
                  <p className="mono" style={{ color: "var(--bad)", fontSize: 12, margin: "6px 0 0" }}>
                    {rowErrs[s.id]}
                  </p>
                )}
              </div>
            ))}
          </div>
        )}
      </ScrollArea>

      {/* ---- Create form ---- */}
      <div className="divlabel">Add schedule</div>

      <div style={{ display: "grid", gap: 12, maxWidth: 480 }}>
        {/* Kind selector */}
        <FieldLabel>
          <span id="sched-kind-label">Kind</span>
          <Field
            as="select"
            aria-labelledby="sched-kind-label"
            aria-label="Kind"
            value={kind}
            onChange={(e) => {
              setKind((e.target as HTMLSelectElement).value);
              setCreateErr("");
            }}
            disabled={pending}
            block
          >
            <option value="restart">Restart</option>
            <option value="command">Command</option>
            <option value="backup">Backup</option>
          </Field>
        </FieldLabel>

        {/* Cron expression */}
        <FieldLabel>
          Cron expression
          <Field
            type="text"
            placeholder="0 4 * * *"
            value={cron}
            onChange={(e) => setCron(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && handleCreate()}
            disabled={pending}
            block
          />
          <FieldHint>
            Daily 4 am → <code>0 4 * * *</code> · Every 6 h → <code>0 */6 * * *</code> · Hourly → <code>0 * * * *</code>
          </FieldHint>
        </FieldLabel>

        {/* Command field — only when kind === "command" */}
        {kind === "command" && (
          <FieldLabel>
            Command
            <Field
              type="text"
              placeholder="say Server restarting in 5 min"
              value={command}
              onChange={(e) => setCommand(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && handleCreate()}
              disabled={pending}
              block
            />
            <FieldHint>No leading slash. Type the command as in chat, e.g. <code>say hello</code></FieldHint>
          </FieldLabel>
        )}

        <div>
          <Button
            variant="primary"
            disabled={pending || !cron.trim() || (kind === "command" && !command.trim())}
            busy={pending}
            busyLabel="Adding…"
            aria-label="Add schedule"
            onClick={handleCreate}
          >
            Add schedule
          </Button>
        </div>

        {createErr && (
          <p className="mono" style={{ color: "var(--bad)", fontSize: 13, margin: 0 }}>
            {createErr}
          </p>
        )}
      </div>
    </div>
  );
}
