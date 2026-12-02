import { notFound } from "next/navigation";
import type { Metadata } from "next";
import Link from "next/link";
import { getTickWaitReport, ApiError, type TickWaitReportMeta } from "@/lib/api";
import { parseTickWaitPayload, derive, worstHour, fmtMs, fmtPct, fmtNum, NOT_MEASURED } from "@/lib/tickwait";
import { utcMinute, utcDay, utcHourLabel, hourOfDayLabel, measuredDuration, TICKWAIT_ID_RE, REGION_NAMES } from "@/lib/tickwait-format";
import { WaitSplit } from "@/components/tickwait/WaitSplit";
import { WaitBars } from "@/components/tickwait/WaitBars";

/**
 * /tickwait/r/<id> — one uploaded TickWait report (ADR-0105).
 *
 * Public by link, never indexed: the host and plan labels are whatever the
 * uploader typed, so the page says so next to them and asks search engines to
 * stay away. The fleet line comes from the API, which set it from the upload's
 * source address — so it says where the upload came from, not who sent it:
 * customers' servers share those machines.
 *
 * Every number is computed here from the report's sums (lib/tickwait.ts, the
 * same formulas the plugin printed in chat). The API checks that the sums add
 * up, not that they're genuine, and the page says that too. A counter the host
 * doesn't expose renders as "—", never as 0.
 */

// Rendered per request (cp() never caches): a deleted report is gone at once.
export const dynamic = "force-dynamic";

export async function generateMetadata({ params }: { params: Promise<{ id: string }> }): Promise<Metadata> {
  const { id } = await params;
  return {
    title: `TickWait report ${id}`,
    description: "How long one Minecraft server's main thread waited for a CPU core and why, as measured by TickWait.",
    robots: { index: false, follow: false },
    alternates: { canonical: `/tickwait/r/${id}` },
  };
}

async function load(id: string): Promise<TickWaitReportMeta | "missing" | "unavailable"> {
  try {
    return await getTickWaitReport(id);
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return "missing";
    return "unavailable";
  }
}

export default async function TickWaitReportPage({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  if (!TICKWAIT_ID_RE.test(id)) notFound();
  const meta = await load(id);
  if (meta === "missing") notFound();
  if (meta === "unavailable") {
    return (
      <main className="wrap pub-wrap">
        <header className="pub-head"><h1 className="section-title">TickWait report</h1></header>
        <div className="block pub-card pub-empty">
          <p className="mono">This report is temporarily unavailable. Reload in a minute.</p>
        </div>
      </main>
    );
  }
  const r = parseTickWaitPayload(meta.payloadJson);
  if (!r) notFound();

  const t = derive(r.totals);
  const sched = r.env.schedstat && r.totals.schedSeconds > 0;
  const players = r.withPlayers.seconds > 0 && r.withPlayers.seconds < r.totals.seconds ? derive(r.withPlayers) : null;
  const worst = worstHour(r);
  const firstHour = r.timeline.length ? r.timeline[0].key : 0;
  const lastHour = r.timeline.length ? r.timeline[r.timeline.length - 1].key : 0;
  const timelineSlots = Array.from({ length: Math.max(0, lastHour - firstHour + 1) }, (_, i) => firstHour + i);
  const region = REGION_NAMES[meta.fleetRegion] ?? meta.fleetRegion.toUpperCase();

  return (
    <main className="wrap pub-wrap">
      <header className="pub-head">
        <span className="eyebrow">TickWait report · {id}</span>
        <div className="pub-title">
          <h1 className="section-title">How long this server waited for a CPU</h1>
        </div>
        <p className="pub-meta mono">
          {measuredDuration(meta.minutes)} measured · {utcMinute(meta.windowStartUnix)} → {utcMinute(meta.windowEndUnix)} · uploaded {utcDay(meta.createdAtUnix)}
        </p>
        {(r.labels.host || r.labels.plan) && (
          <p className="pub-meta">
            As entered by whoever uploaded it, not checked by TrueTick —
            host: <b><bdi>{r.labels.host ?? NOT_MEASURED}</bdi></b> · plan: <b><bdi>{r.labels.plan ?? NOT_MEASURED}</bdi></b>
          </p>
        )}
        <p className="pub-meta">
          The numbers below are computed from the sums the uploader sent. TrueTick checks that they
          add up, not that they&apos;re genuine.
        </p>
      </header>

      {meta.fleetRegion && (
        <div className="block pub-card pub-pad tw-fleet">
          <p className="pub-line">
            Sent from one of TrueTick&apos;s server machines in {region}: the API set this line from the
            address the upload came from. Those machines run our customers&apos; servers as well as
            ours, so it says where the report came from, not who sent it.
          </p>
        </div>
      )}

      {!sched ? (
        <div className="block pub-card pub-pad">
          <p className="pub-line">
            This host&apos;s kernel doesn&apos;t expose per-thread scheduler stats, so the time the
            server waited for a CPU couldn&apos;t be measured here. What was measured: {fmtNum(t.tps, 1)} TPS
            {Number.isNaN(t.tickMs) ? "" : `, ${fmtMs(t.tickMs)} average tick`}.
          </p>
        </div>
      ) : (
        <>
          <div className="block pub-card">
            <div className="pstat-grid">
              <div className="pstat">
                <div className="k">Waited for a CPU</div>
                <div className="v">{fmtNum(t.waitPerSecondMs, 0)}<small>ms / s</small></div>
                <div className="d">{fmtPct(t.waitShare)} of the time the main thread wanted a core</div>
              </div>
              <div className="pstat">
                <div className="k">Average tick</div>
                <div className="v">{fmtNum(t.tickMs, 1)}<small>ms</small></div>
                <div className="d">
                  {Number.isNaN(t.tickWorkMs)
                    ? "split into work and waiting needs Paper's tick events"
                    : `work ${fmtMs(t.tickWorkMs)} · waiting ${fmtMs(t.tickWaitMs)} · other ${fmtMs(t.tickOtherMs)}`}
                </div>
              </div>
              <div className="pstat">
                <div className="k">TPS</div>
                <div className="v">{fmtNum(t.tps, 1)}</div>
                <div className="d">{fmtNum(t.avgPlayers, 1)} players online on average</div>
              </div>
              <div className="pstat">
                <div className="k">Worst second</div>
                <div className="v">{fmtNum(t.maxWaitInSecondMs, 0)}<small>ms</small></div>
                <div className="d">the longest the main thread waited inside one second</div>
              </div>
            </div>
            <p className="pub-note">
              Each second the main thread worked {fmtMs(t.busyPerSecondMs)}, waited for a CPU {fmtMs(t.waitPerSecondMs)} and
              was idle or blocked {fmtMs(t.idlePerSecondMs)}.
              {Number.isNaN(t.betweenTickWaitPerSecondMs) ? "" : ` Of the waiting, ${fmtMs(t.betweenTickWaitPerSecondMs)} a second fell between ticks, which delays the next tick rather than lengthening one.`}
            </p>
          </div>

          <section className="block pub-card pub-pad">
            <h2 className="pub-k mono">Where the waiting came from</h2>
            <WaitSplit d={t} />
            {r.env.procStatVirtual && (
              <p className="pub-line">
                This host showed the server its own version of /proc/stat, so other work on its cores
                couldn&apos;t be measured: waiting the CPU limit doesn&apos;t explain is left unattributed.
              </p>
            )}
            {players && (
              <p className="pub-line">
                While players were online ({measuredDuration(Math.round(r.withPlayers.seconds / 60))}): waited {fmtMs(players.waitPerSecondMs)} a
                second, {fmtPct(players.waitShare)} of the time the main thread wanted a core.
              </p>
            )}
          </section>

          <section className="block pub-card pub-pad">
            <h2 className="pub-k mono">Waiting by hour of day</h2>
            <WaitBars buckets={r.hourOfDay} slots={Array.from({ length: 24 }, (_, h) => h)} label="Waiting for a CPU by hour of day (UTC)" slotLabel={hourOfDayLabel} />
            {worst && (
              <p className="pub-line">
                Of the hours with at least 30 minutes measured, the most waiting was around{" "}
                {hourOfDayLabel(worst.key)}: {fmtMs(derive(worst).waitPerSecondMs)} a second.
              </p>
            )}
          </section>

          {timelineSlots.length > 1 && (
            <section className="block pub-card pub-pad">
              <h2 className="pub-k mono">Hour by hour</h2>
              <WaitBars buckets={r.timeline} slots={timelineSlots} label="Waiting for a CPU, each measured hour (UTC)" slotLabel={utcHourLabel} />
            </section>
          )}
        </>
      )}

      <section className="block pub-card pub-pad">
        <h2 className="pub-k mono">Measured on</h2>
        <table className="doc-table tw-env">
          <tbody>
            <tr><td>CPU</td><td>{r.env.cpuModel ?? NOT_MEASURED}</td></tr>
            <tr><td>CPUs it may run on</td><td>{r.env.allowedCpus > 0 ? r.env.allowedCpus : NOT_MEASURED}</td></tr>
            <tr><td>CPU limit</td><td>{!r.env.cgroup || r.env.cgroup === "none" ? NOT_MEASURED : r.env.limitCores !== null ? `${r.env.limitCores.toFixed(2)} cores` : "none reported"}</td></tr>
            <tr><td>Server&apos;s other threads</td><td>{Number.isNaN(t.otherThreadsCores) ? NOT_MEASURED : `${t.otherThreadsCores.toFixed(2)} cores on average`}</td></tr>
            <tr><td>Other work on its cores</td><td>{Number.isNaN(t.foreignCores) ? NOT_MEASURED : `${t.foreignCores.toFixed(2)} cores on average`}</td></tr>
            <tr><td>VM steal</td><td>{Number.isNaN(t.stealPct) ? NOT_MEASURED : `${t.stealPct.toFixed(1)}% of the machine's CPU time`}</td></tr>
            <tr><td>cgroup</td><td>{r.env.cgroup ?? NOT_MEASURED}</td></tr>
            <tr><td>Kernel</td><td className="mono">{r.env.kernel ?? NOT_MEASURED}</td></tr>
            <tr><td>Server</td><td className="mono">{r.env.serverVersion ?? r.env.serverSoftware ?? NOT_MEASURED}</td></tr>
            <tr><td>Java</td><td className="mono">{r.env.java ?? NOT_MEASURED}</td></tr>
            <tr><td>TickWait</td><td className="mono">{r.toolVersion || NOT_MEASURED}</td></tr>
          </tbody>
        </table>
      </section>

      <div className="block pub-card pub-cta">
        <p>
          How these numbers are measured: <Link href="/tickwait#method">TickWait&apos;s method</Link> ·
          raw data: <a href={`/tickwait/r/${id}/report.json`}>report.json</a>
        </p>
        <Link href="/tickwait" className="btn btn-sm">Measure your server</Link>
      </div>
      <p className="pub-meta mono">Report made with TickWait, a plugin by TrueTick.</p>
    </main>
  );
}
