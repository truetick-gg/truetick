import Link from "next/link";
import type { CSSProperties, ReactNode } from "react";
import { requireStaff } from "@/lib/session";
import { callerOf } from "@/lib/caller";
import {
  ApiError,
  adminAnalyticsActivity,
  adminAnalyticsCohorts,
  adminAnalyticsOverview,
  type AnalyticsActivity,
  type AnalyticsCohortRow,
  type AnalyticsCohorts,
  type AnalyticsOverview,
  type AnalyticsRosterRow,
  type AnalyticsTotals,
} from "@/lib/api";
import { microsToUsd } from "@/lib/money";
import { Kpi, KpiGroup } from "@/components/admin/analytics/Kpi";
import { StackedBarChart } from "@/components/admin/analytics/StackedBarChart";
import { ALL_TYPES, DEFAULT_TYPES, SERIES_COLORS, TYPE_GROUPS, typeLabel } from "@/components/admin/analytics/labels";
import { addDays, bucketAxis } from "@/components/admin/analytics/buckets";
import {
  amount, analyticsHref, count, parseAnalyticsParams, pct, rangePresets, rows, seriesValues,
  toggleType, typesForApi, typesParam, type AnalyticsUrlState,
} from "@/components/admin/analytics/model";

export const metadata = { title: "Admin · Analytics" };

const ACTIVITY_PAGE = 100;

const cell: CSSProperties = { padding: "5px 8px", verticalAlign: "top" };
const num: CSSProperties = { ...cell, textAlign: "right", whiteSpace: "nowrap" };
const headRow: CSSProperties = { textAlign: "left", borderBottom: "1px solid var(--line)", color: "var(--text-mute)" };
const row: CSSProperties = { borderBottom: "1px solid var(--line-soft)" };
const muted: CSSProperties = { color: "var(--text-mute)" };
const empty: CSSProperties = { color: "var(--text-mute)" };

const usd = (v: number) => microsToUsd(v);
const int = (v: number) => v.toLocaleString("en-US");

function accountName(id: string, email: string) {
  return email || `${id.slice(0, 12)}…`;
}
function utcTime(ts?: string) {
  return ts ? ts.replace("T", " ").slice(0, 19) : "";
}
function utcDate(ts?: string) {
  return ts ? ts.slice(0, 10) : "";
}

// grpc-gateway puts the gRPC status message in a JSON body; show it for a bad
// request (e.g. a range over the limit) instead of a raw 400.
function errorMessage(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 400) {
      try {
        const m = JSON.parse(e.message)?.message;
        if (typeof m === "string" && m) return m;
      } catch { /* not JSON */ }
      return "The request was rejected. Check the dates.";
    }
    return `Analytics failed to load (HTTP ${e.status}).`;
  }
  throw e;
}

function Block({ children, style }: { children: ReactNode; style?: CSSProperties }) {
  return <div className="block" style={{ padding: 16, marginBottom: 16, ...style }}>{children}</div>;
}

function Table({ head, children }: { head: ReactNode; children: ReactNode }) {
  return (
    <div style={{ overflowX: "auto" }}>
      <table className="mono fs-sm" style={{ width: "100%", borderCollapse: "collapse" }}>
        <thead><tr style={headRow}>{head}</tr></thead>
        <tbody>{children}</tbody>
      </table>
    </div>
  );
}

// ── Range bar ───────────────────────────────────────────────────────────────
function RangeBar({ s, from, to, bucket }: { s: AnalyticsUrlState; from?: string; to?: string; bucket?: "day" | "week" }) {
  const presets = rangePresets();
  const tp = s.tab === "activity" ? typesParam(s.types) : undefined;
  return (
    <div className="block mono fs-sm" style={{ padding: "10px 12px", marginBottom: 16, display: "flex", flexWrap: "wrap", gap: "8px 16px", alignItems: "center" }}>
      <div style={{ display: "flex", flexWrap: "wrap", gap: 10 }}>
        {presets.map((p) => {
          const on = p.from === from && p.to === to;
          return (
            <Link
              key={p.label}
              href={analyticsHref(s, { from: p.from, to: p.to, page: 1 })}
              aria-current={on ? "true" : undefined}
              style={on ? { color: "var(--grass-bright)", textDecoration: "underline" } : undefined}
            >
              {p.label}
            </Link>
          );
        })}
      </div>
      <form method="get" style={{ display: "flex", flexWrap: "wrap", gap: 8, alignItems: "center" }}>
        {s.tab !== "overview" && <input type="hidden" name="tab" value={s.tab} />}
        {tp && <input type="hidden" name="types" value={tp} />}
        {s.tab === "activity" && s.q && <input type="hidden" name="q" value={s.q} />}
        <label>from <input type="date" name="from" defaultValue={from} className="mono" /></label>
        <label>to <input type="date" name="to" defaultValue={to} className="mono" /></label>
        {s.tab === "overview" && (
          <label>
            by{" "}
            <select name="bucket" defaultValue={s.bucket ?? ""} className="mono">
              <option value="">auto{bucket ? ` (${bucket})` : ""}</option>
              <option value="day">day</option>
              <option value="week">week</option>
            </select>
          </label>
        )}
        <button type="submit" className="btn">Apply</button>
      </form>
      {from && to && <span style={muted}>{from} → {to}, UTC</span>}
    </div>
  );
}

function TabNav({ s }: { s: AnalyticsUrlState }) {
  const tabs: { id: AnalyticsUrlState["tab"]; label: string }[] = [
    { id: "overview", label: "Overview" },
    { id: "funnel", label: "Funnel" },
    { id: "activity", label: "Activity" },
  ];
  return (
    <div className="mono" style={{ display: "flex", gap: 6, marginBottom: 12 }}>
      {tabs.map((t) => (
        <Link
          key={t.id}
          href={analyticsHref(s, { tab: t.id, page: 1 })}
          aria-current={s.tab === t.id ? "page" : undefined}
          className="an-tab"
        >
          {t.label}
        </Link>
      ))}
    </div>
  );
}

// ── Overview ────────────────────────────────────────────────────────────────
const CREDIT_REST = ["credit_referral", "credit_contribution", "other"];
const ALL_CREDITS = ["credit_signup", "credit_admin", "credit_promo", ...CREDIT_REST];

// Where each count source starts being complete. Ledger and accounts start
// at launch, so zeros before them are real zeros. server_audit lost the rows
// of deleted servers until migration 0045 (2026-07-11) dropped its cascading
// FK, so create/delete counts are complete only from the later of that date
// and the first surviving server.create. server_events is pruned after 90
// days (cmd/controlplane/prune.go).
const AUDIT_FK_DROPPED = "2026-07-11";

type Coverage = { audit?: string; events?: string };

function coverageOf(o: AnalyticsOverview): Coverage {
  const first = o.coverage.serverCreateSince?.slice(0, 10);
  return {
    audit: first ? (first > AUDIT_FK_DROPPED ? first : AUDIT_FK_DROPPED) : undefined,
    events: o.coverage.serverEventsSince?.slice(0, 10),
  };
}

function CoverageNote({ o, cov }: { o: AnalyticsOverview; cov: Coverage }) {
  const notes: string[] = [];
  if (cov.audit && o.prevFrom < cov.audit) {
    notes.push(`server create/delete counts are complete from ${cov.audit} (earlier, rows of deleted servers were removed with the server)`);
  }
  if (cov.events && o.prevFrom < cov.events) {
    notes.push(`wake, start-error and timeout events are kept for 90 days; the oldest one now is from ${cov.events}`);
  }
  if (!notes.length) return null;
  return (
    <p className="mono fs-xs" style={{ ...muted, margin: "0 0 14px" }}>
      Data coverage: {notes.join("; ")}. Those numbers are marked where a period reaches back before that.
    </p>
  );
}

function Roster({ title, data, from, to, sortedBy }: { title: string; data: AnalyticsRosterRow[]; from: string; to: string; sortedBy: string }) {
  return (
    <Block>
      <h2 className="h-sub" style={{ margin: "0 0 4px" }}>{title}</h2>
      <p className="mono fs-xs" style={{ ...muted, margin: "0 0 10px" }}>Top 25 by {sortedBy}, in range. Credits are net of admin clawbacks.</p>
      {data.length === 0 ? (
        <p className="mono fs-sm" style={empty}>Nothing in range.</p>
      ) : (
        <Table head={<>
          <th style={cell}>Account</th><th style={cell}>Signed up</th>
          <th style={num}>Paid</th><th style={num}>Credits</th><th style={num}>Spend</th><th style={cell}>First payment</th>
        </>}>
          {data.map((r) => {
            const firstDay = r.firstPaidAt?.slice(0, 10);
            const firstInRange = !!firstDay && firstDay >= from && firstDay <= to;
            return (
              <tr key={r.accountId} style={row}>
                <td style={cell}><Link href={`/dashboard/admin/accounts/${r.accountId}`}>{accountName(r.accountId, r.email)}</Link></td>
                <td style={cell}>{utcDate(r.createdAt)}</td>
                <td style={num}>{usd(r.paidMicros)}</td>
                <td style={num}>{usd(r.creditMicros)}</td>
                <td style={num}>{usd(r.spendMicros)}</td>
                <td style={cell}>
                  {r.firstPaidAt
                    ? <>{utcDate(r.firstPaidAt)}{firstInRange && <span style={{ color: "var(--grass-bright)" }}> · first in range</span>}</>
                    : <span style={muted}>never</span>}
                </td>
              </tr>
            );
          })}
        </Table>
      )}
    </Block>
  );
}

function Overview({ o }: { o: AnalyticsOverview }) {
  const c = o.current, p = o.previous;
  const money = (t: AnalyticsTotals) => amount(t, "payment", "refund");
  const credits = (t: AnalyticsTotals) => amount(t, ...ALL_CREDITS);
  const charges = (t: AnalyticsTotals) => -amount(t, "charge_flat", "charge_metered");
  const removed = (t: AnalyticsTotals) => count(t, "server_delete") + count(t, "server_reap");
  const net = (t: AnalyticsTotals) => count(t, "server_create") - removed(t);
  const buckets = bucketAxis(o.from, o.to, o.bucket);
  // A week bucket the range only partly covers says so; otherwise it reads as a dip.
  const bucketLabel = (b: string) => {
    if (o.bucket !== "week") return b;
    const partial = b < o.from || addDays(b, 6) > o.to;
    return `week of ${b}${partial ? " (partial)" : ""}`;
  };
  const L = o.ledgerSeries, C = o.countSeries;
  const cov = coverageOf(o);
  // Per source: is the previous / current range covered by recorded data?
  const gap = (since?: string) => ({
    noPrev: since && o.prevFrom < since ? `no data before ${since}` : undefined,
    partial: since && o.from < since ? `no data before ${since}` : undefined,
  });
  const audit = gap(cov.audit), events = gap(cov.events);

  return (
    <>
      <p className="mono fs-xs" style={{ ...muted, margin: "0 0 14px" }}>
        &ldquo;prev&rdquo; = the period of the same length right before: {o.prevFrom} → {o.prevTo}.
      </p>
      <CoverageNote o={o} cov={cov} />

      <KpiGroup title="Money (Paddle)">
        <Kpi label="Received, net of refunds" cur={money(c)} prev={money(p)} format={usd} good="up" hint="Paddle totals: incl. tax, before Paddle fees" />
        <Kpi label="Payments" cur={rows(c, "payment")} prev={rows(p, "payment")} format={int} good="up" />
        <Kpi label="Paying accounts" cur={c.payers} prev={p.payers} format={int} good="up" />
        <Kpi label="First-time payers" cur={c.firstPayers} prev={p.firstPayers} format={int} good="up" />
        <Kpi label="Refunds" cur={-amount(c, "refund")} prev={-amount(p, "refund")} format={usd} good="down" hint={`${rows(c, "refund")} in range`} />
      </KpiGroup>

      <KpiGroup title="Credits granted (not money)">
        <Kpi label="All credits" cur={credits(c)} prev={credits(p)} format={usd} />
        <Kpi label="Welcome credit" cur={amount(c, "credit_signup")} prev={amount(p, "credit_signup")} format={usd} hint={`${rows(c, "credit_signup")} grants`} />
        <Kpi label="Admin grants" cur={amount(c, "credit_admin")} prev={amount(p, "credit_admin")} format={usd} hint={`${rows(c, "credit_admin")} grants`} />
        <Kpi label="Admin clawbacks" cur={-amount(c, "credit_clawback")} prev={-amount(p, "credit_clawback")} format={usd} hint={`${rows(c, "credit_clawback")} entries`} />
        <Kpi label="Promo codes" cur={amount(c, "credit_promo")} prev={amount(p, "credit_promo")} format={usd} hint={`${rows(c, "credit_promo")} redemptions`} />
        <Kpi label="Referral, contribution, other" cur={amount(c, ...CREDIT_REST)} prev={amount(p, ...CREDIT_REST)} format={usd} />
      </KpiGroup>

      <KpiGroup title="Usage charges">
        <Kpi label="All charges" cur={charges(c)} prev={charges(p)} format={usd} />
        <Kpi label="Flat plans" cur={-amount(c, "charge_flat")} prev={-amount(p, "charge_flat")} format={usd} />
        <Kpi label="Metered" cur={-amount(c, "charge_metered")} prev={-amount(p, "charge_metered")} format={usd} />
        <Kpi label="Billed accounts" cur={c.billedAccounts} prev={p.billedAccounts} format={int} />
        <Kpi label="Billed servers" cur={c.billedServers} prev={p.billedServers} format={int} />
      </KpiGroup>

      <KpiGroup title="Growth">
        <Kpi label="Signups" cur={count(c, "signup")} prev={count(p, "signup")} format={int} good="up" />
        <Kpi label="Servers created" cur={count(c, "server_create")} prev={count(p, "server_create")} format={int} good="up" {...audit} />
        <Kpi label="Servers removed" cur={removed(c)} prev={removed(p)} format={int} good="down" {...audit}
          hint={`${int(count(c, "server_delete"))} deleted by owners/admins · ${int(count(c, "server_reap"))} by the reaper`} />
        <Kpi label="Created minus removed" cur={net(c)} prev={net(p)} format={int} good="up" {...audit} />
      </KpiGroup>

      <KpiGroup title="Runtime">
        <Kpi label="Wakes on join" cur={count(c, "wake")} prev={count(p, "wake")} format={int} {...events} />
        <Kpi label="Start errors" cur={count(c, "start_error")} prev={count(p, "start_error")} format={int} good="down" {...events} />
        <Kpi label="Wake timeouts" cur={count(c, "wake_timeout")} prev={count(p, "wake_timeout")} format={int} good="down" {...events} />
      </KpiGroup>

      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(420px, 1fr))", gap: 16, marginBottom: 16 }}>
        <Block style={{ marginBottom: 0 }}>
          <StackedBarChart
            title="Balance added: money and credits"
            buckets={buckets}
            bucketLabel={bucketLabel}
            format={usd}
            series={[
              { key: "payment", label: "Paddle (net)", color: SERIES_COLORS.payment, values: seriesValues(L, ["payment", "refund"]) },
              { key: "credit_signup", label: "Welcome", color: SERIES_COLORS.credit_signup, values: seriesValues(L, ["credit_signup"]) },
              { key: "credit_admin", label: "Admin grants", color: SERIES_COLORS.credit_admin, values: seriesValues(L, ["credit_admin"]) },
              { key: "credit_promo", label: "Promo", color: SERIES_COLORS.credit_promo, values: seriesValues(L, ["credit_promo"]) },
              { key: "credit_rest", label: "Referral, contribution, other", color: SERIES_COLORS.credit_rest, values: seriesValues(L, CREDIT_REST) },
            ]}
          />
        </Block>
        <Block style={{ marginBottom: 0 }}>
          <StackedBarChart
            title="Usage charges"
            buckets={buckets}
            bucketLabel={bucketLabel}
            format={usd}
            series={[
              { key: "charge_flat", label: "Flat plans", color: SERIES_COLORS.charge_flat, values: seriesValues(L, ["charge_flat"], -1) },
              { key: "charge_metered", label: "Metered", color: SERIES_COLORS.charge_metered, values: seriesValues(L, ["charge_metered"], -1) },
            ]}
          />
        </Block>
      </div>

      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(300px, 1fr))", gap: 16, marginBottom: 16 }}>
        {([
          ["signup", "Signups", ["signup"]],
          ["server_create", "Servers created", ["server_create"]],
          ["server_removed", "Servers removed (incl. reaper)", ["server_delete", "server_reap"]],
          ["wake", "Wakes on join", ["wake"]],
          ["start_error", "Start errors", ["start_error"]],
          ["wake_timeout", "Wake timeouts", ["wake_timeout"]],
        ] as const).map(([key, label, metrics]) => (
          <Block key={key} style={{ marginBottom: 0 }}>
            <StackedBarChart
              title={label}
              buckets={buckets}
              bucketLabel={bucketLabel}
              format={int}
              height={90}
              series={[{ key, label, color: "var(--grass)", values: seriesValues(C, [...metrics]) }]}
            />
          </Block>
        ))}
      </div>

      <Roster title="Who paid" data={o.topPaid} from={o.from} to={o.to} sortedBy="Paddle money net of refunds" />
      <Roster title="Who used the most" data={o.topSpend} from={o.from} to={o.to} sortedBy="usage charges" />
    </>
  );
}

// ── Funnel ──────────────────────────────────────────────────────────────────
function CohortTable({ title, keyLabel, data, note }: { title: string; keyLabel: string; data: AnalyticsCohortRow[]; note?: string }) {
  return (
    <Block>
      <h2 className="h-sub" style={{ margin: "0 0 4px" }}>{title}</h2>
      {note && <p className="mono fs-xs" style={{ ...muted, margin: "0 0 10px" }}>{note}</p>}
      {data.length === 0 ? (
        <p className="mono fs-sm" style={empty}>No signups in range.</p>
      ) : (
        <Table head={<>
          <th style={cell}>{keyLabel}</th><th style={num}>Signups</th><th style={num}>Created a server</th>
          <th style={num}>Billed usage</th><th style={num}>Paid</th><th style={num}>Paid, total</th><th style={num}>Median days to pay</th>
        </>}>
          {data.map((r) => (
            <tr key={r.key} style={row}>
              <td style={cell}>{r.key}</td>
              <td style={num}>{int(r.signups)}</td>
              <td style={num}>{int(r.createdServer)} <span style={muted}>{pct(r.createdServer, r.signups)}</span></td>
              <td style={num}>{int(r.billedUsage)} <span style={muted}>{pct(r.billedUsage, r.signups)}</span></td>
              <td style={num}>{int(r.paid)} <span style={muted}>{pct(r.paid, r.signups)}</span></td>
              <td style={num}>{usd(r.paidMicros)}</td>
              <td style={num}>{r.medianDaysToPay === undefined ? <span style={muted}>—</span> : r.medianDaysToPay}</td>
            </tr>
          ))}
        </Table>
      )}
    </Block>
  );
}

function Funnel({ c }: { c: AnalyticsCohorts }) {
  const t = c.byWeek.reduce(
    (a, r) => ({ s: a.s + r.signups, cs: a.cs + r.createdServer, u: a.u + r.billedUsage, p: a.p + r.paid, m: a.m + r.paidMicros }),
    { s: 0, cs: 0, u: 0, p: 0, m: 0 },
  );
  const steps: [string, number][] = [
    ["Signed up", t.s], ["Created a server", t.cs], ["Billed usage", t.u], ["Paid (Paddle)", t.p],
  ];
  return (
    <>
      <p className="mono fs-xs" style={{ ...muted, margin: "0 0 14px" }}>
        Accounts created {c.from} → {c.to} (UTC). Each step counts what those accounts did at any time up to now, so recent
        cohorts have had less time to convert. Steps are counted independently, not as a strict chain (an account can pay
        without running a server). Billed usage includes usage paid for with credits.
      </p>
      <Block>
        <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(170px, 1fr))", gap: 8 }}>
          {steps.map(([label, n], i) => (
            <div key={label} className="kpi">
              <div className="k">{label}</div>
              <div className="v">{int(n)}</div>
              <div className="h">
                {i === 0 ? " " : `${pct(n, t.s)} of signups`}
              </div>
            </div>
          ))}
        </div>
        <p className="mono fs-xs" style={{ ...muted, margin: "10px 0 0" }}>Paid by these accounts, all time: {usd(t.m)}</p>
      </Block>
      <CohortTable title="By signup week" keyLabel="Week of (Mon)" data={c.byWeek} />
      <CohortTable title="By “how did you hear about us”" keyLabel="Answer" data={c.bySource} note="Self-reported at signup. Only case and spaces are normalized." />
      <CohortTable title="By UTM source" keyLabel="utm_source" data={c.byUtm} note="First-touch utm_source captured at signup." />
    </>
  );
}

// ── Activity ────────────────────────────────────────────────────────────────
function Activity({ s, a }: { s: AnalyticsUrlState; a: AnalyticsActivity }) {
  const counts = new Map(a.typeCounts.map((t) => [t.metric, t.count]));
  const selected = new Set(s.types);
  const shownTotal = s.types.reduce((acc, t) => acc + (counts.get(t) ?? 0), 0);
  const firstRow = (s.page - 1) * ACTIVITY_PAGE;
  const tp = typesParam(s.types);
  return (
    <>
      <Block style={{ padding: 12 }}>
        <form method="get" className="mono fs-sm" style={{ display: "flex", gap: 8, flexWrap: "wrap", marginBottom: 10 }}>
          <input type="hidden" name="tab" value="activity" />
          {s.from && <input type="hidden" name="from" value={s.from} />}
          {s.to && <input type="hidden" name="to" value={s.to} />}
          {tp && <input type="hidden" name="types" value={tp} />}
          <input name="q" defaultValue={s.q} placeholder="email, account id or server id" aria-label="Search" className="mono" style={{ minWidth: 280 }} />
          <button type="submit" className="btn">Search</button>
          {s.q && <Link href={analyticsHref(s, { q: "", page: 1 })} style={{ alignSelf: "center" }}>clear</Link>}
        </form>
        <div className="mono" style={{ display: "grid", gap: 6 }}>
          {TYPE_GROUPS.map((g) => (
            <div key={g.label} style={{ display: "flex", flexWrap: "wrap", gap: 6, alignItems: "center" }}>
              <Link href={analyticsHref(s, { types: g.types, page: 1 })} className="fs-xs" style={{ minWidth: 150, color: "var(--text-dim)" }} title="Show only this group">
                {g.label}
              </Link>
              {g.types.map((t) => {
                const on = selected.has(t);
                return (
                  <Link
                    key={t}
                    href={analyticsHref(s, { types: toggleType(s.types, t), page: 1 })}
                    aria-pressed={on}
                    className="an-chip"
                  >
                    {typeLabel(t)} {int(counts.get(t) ?? 0)}
                  </Link>
                );
              })}
            </div>
          ))}
          <div className="fs-xs" style={muted}>Runtime events are kept for 90 days, then pruned.</div>
          <div className="fs-xs" style={{ display: "flex", gap: 12, marginTop: 2 }}>
            <Link href={analyticsHref(s, { types: ALL_TYPES, page: 1 })}>all types</Link>
            <Link href={analyticsHref(s, { types: DEFAULT_TYPES, page: 1 })}>default</Link>
          </div>
        </div>
      </Block>

      {s.types.length === 0 ? (
        <p className="mono fs-sm" style={empty}>No event types selected.</p>
      ) : a.events.length === 0 ? (
        <p className="mono fs-sm" style={empty}>Nothing matches in {a.from} → {a.to}.</p>
      ) : (
        <Block>
          <p className="mono fs-xs" style={{ ...muted, margin: "0 0 8px" }}>
            {int(shownTotal)} events · showing {int(firstRow + 1)}–{int(firstRow + a.events.length)}, newest first
          </p>
          <Table head={<>
            <th style={cell}>Time (UTC)</th><th style={cell}>Event</th><th style={cell}>Account</th>
            <th style={cell}>Server</th><th style={num}>Amount</th><th style={cell}>Detail</th>
          </>}>
            {a.events.map((e) => (
              <tr key={e.ref} style={row}>
                <td style={{ ...cell, whiteSpace: "nowrap" }}>{utcTime(e.ts)}</td>
                <td style={{ ...cell, whiteSpace: "nowrap" }}>{typeLabel(e.type)}</td>
                <td style={cell}>
                  {e.accountId && (
                    <>
                      <Link href={`/dashboard/admin/accounts/${e.accountId}`}>{accountName(e.accountId, e.email)}</Link>{" "}
                      <Link href={analyticsHref(s, { q: e.accountId, page: 1 })} className="fs-2xs" style={muted} title="Show only this account">filter</Link>
                    </>
                  )}
                </td>
                <td style={cell}>
                  {e.serverId && (e.hostname
                    ? <Link href={`/dashboard/admin/servers/${e.serverId}`}>{e.serverId}</Link>
                    : <span style={muted} title="No server with this id exists now">{e.serverId} (gone)</span>)}
                </td>
                <td style={num}>{e.amountMicros !== 0 ? usd(e.amountMicros) : ""}</td>
                <td style={{ ...cell, maxWidth: 420, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }} title={e.detail}>{e.detail}</td>
              </tr>
            ))}
          </Table>
          <div className="mono fs-sm" style={{ display: "flex", gap: 16, marginTop: 10 }}>
            {s.page > 1 && <Link href={analyticsHref(s, { page: s.page - 1 })}>← newer</Link>}
            {a.hasMore && <Link href={analyticsHref(s, { page: s.page + 1 })}>older →</Link>}
          </div>
        </Block>
      )}
    </>
  );
}

// ── Page ────────────────────────────────────────────────────────────────────
export default async function AdminAnalyticsPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
}) {
  const session = await requireStaff();
  const caller = callerOf(session);
  const s = parseAnalyticsParams(await searchParams);
  const range = { from: s.from, to: s.to };

  let body: ReactNode;
  let resolved: { from?: string; to?: string; bucket?: "day" | "week" } = { from: s.from, to: s.to };
  try {
    if (s.tab === "overview") {
      const o = await adminAnalyticsOverview(caller, { ...range, bucket: s.bucket });
      resolved = { from: o.from, to: o.to, bucket: o.bucket };
      body = <Overview o={o} />;
    } else if (s.tab === "funnel") {
      const c = await adminAnalyticsCohorts(caller, range);
      resolved = { from: c.from, to: c.to };
      body = <Funnel c={c} />;
    } else {
      // The API reads an empty types list as "every type". With nothing
      // selected, still fetch (the chips need their counts) but with limit 1
      // and drop the rows.
      const none = s.types.length === 0;
      const a = await adminAnalyticsActivity(caller, {
        ...range,
        types: none ? ["signup"] : typesForApi(s.types),
        query: s.q,
        limit: none ? 1 : ACTIVITY_PAGE,
        offset: none ? 0 : (s.page - 1) * ACTIVITY_PAGE,
      });
      resolved = { from: a.from, to: a.to };
      body = <Activity s={s} a={none ? { ...a, events: [], hasMore: false } : a} />;
    }
  } catch (e) {
    body = <p className="mono" style={{ color: "var(--bad)" }}>{errorMessage(e)}</p>;
  }

  return (
    <>
      <h1 className="section-title" style={{ marginBottom: 12 }}>Admin · Analytics</h1>
      <TabNav s={s} />
      <RangeBar s={s} from={resolved.from} to={resolved.to} bucket={resolved.bucket} />
      {body}
    </>
  );
}
