import type { Metadata } from "next";
import Link from "next/link";
import { og } from "@/lib/og";
import { ldJson, tickwaitJsonLd } from "@/lib/jsonld";
import { listTickWaitFleetReports, type TickWaitReportMeta } from "@/lib/api";
import { parseTickWaitTotals, derive, fmtMs, fmtPct } from "@/lib/tickwait";
import { measuredDuration, utcDay, REGION_NAMES } from "@/lib/tickwait-format";
import { tickwaitRelease as rel, tickwaitCalibration as cal } from "@/lib/tickwait-content";

export const metadata: Metadata = {
  title: "TickWait: how long your server waits for CPU",
  // "open-source" only once the code is public (release.json sourceUrl).
  description: `Free${rel.sourceUrl ? ", open-source" : ""} plugin for Paper, Spigot and Purpur that measures how long your server's main thread waits for a CPU core, and what made it wait.`,
  alternates: { canonical: "/tickwait" },
  openGraph: og({
    title: "TickWait: how long does your Minecraft server wait for a CPU?",
    description: "A free plugin that reads the kernel's own counters for the main thread and splits the waiting by cause.",
    url: "/tickwait",
    type: "website",
  }),
};

// Rendered per request: cp() never caches, so the fleet list shows a newly
// featured report at once, and its 4 s budget keeps a slow control plane from
// holding the page. The list is featured-only and totals-only, so it's small.
export const dynamic = "force-dynamic";

/**
 * /tickwait — страница открытого инструмента (ADR-0105): что меряет, как
 * поставить, как читать, что уходит при share, и замеры на нашем флоте.
 *
 * Числа калибровки читаются из content/tickwait/calibration.json (DEV-бокс,
 * 2026-10-11), ссылки на скачивание — из release.json; пустая ссылка значит
 * «ещё не опубликовано», и страница говорит это прямо, а не ведёт в никуда.
 * Голос: механизм вместо самоназвания (voice.md) — страница не называет нас
 * честными, она показывает, что именно читает плагин.
 */
async function fleetReports(): Promise<TickWaitReportMeta[] | null> {
  try {
    return await listTickWaitFleetReports(12, 4000);
  } catch {
    return null;
  }
}

const COMMANDS: [string, string][] = [
  ["/tickwait status", "The last 60 seconds and the last hour."],
  ["/tickwait report", "Everything measured so far (up to 7 days), with the busiest hour."],
  ["/tickwait export", "Saves exactly what share would upload to plugins/TickWait, and sends nothing."],
  ["/tickwait share", "Uploads the report and prints a public link. Asks first."],
  ["/tickwait shared · unshare <id>", "Lists your links; deletes one."],
  ["/tickwait host <text> · plan <text>", "Optional labels shown on a shared report."],
  ["/tickwait reset confirm", "Deletes the measured data and starts over."],
];

const READS: [string, string][] = [
  ["/proc/self/task/<main thread>/schedstat", "How long the main thread ran on a CPU, and how long it was ready to run but waiting for one. Read once a second, and at the start and end of every tick on Paper."],
  ["cgroup cpu.stat", "How long the server's cgroup was throttled because it had used its CPU allowance for the period."],
  ["cgroup cpu.max (v2) · cpu.cfs_quota_us (v1)", "The CPU limit itself, when the host sets one."],
  ["/proc/self/stat", "CPU time of the whole server process, used to work out how much CPU its threads other than the main one used."],
  ["/proc/stat", "Busy time of the CPUs the server may run on (its affinity list), and the machine's steal time."],
  ["Bukkit API", "Ticks and the number of players online, for TPS and the with-players numbers."],
];

export default async function TickWaitPage() {
  const fleet = await fleetReports();
  const downloads = [
    { href: rel.downloadUrl, label: `Download TickWait ${rel.version}`, primary: true },
    { href: rel.modrinthUrl, label: "Modrinth", primary: false },
    { href: rel.hangarUrl, label: "Hangar", primary: false },
    { href: rel.sourceUrl, label: "Source code", primary: false },
  ].filter(d => d.href);
  return (
    <main>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(tickwaitJsonLd(rel.version)) }} />

      <section className="sec page-hero">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Free · MIT licensed · Paper, Spigot, Purpur</span>
            <h1 className="section-title">How long does your server wait for a CPU?</h1>
            <p className="section-sub">
              When the machine under your server is busy, its main thread queues for a core and every
              tick starts late. Nothing in the console shows that queue. TickWait reads it from the
              kernel once a second and tells you how long the wait was and what caused it: your
              plan&apos;s CPU limit, your server&apos;s own threads, or other work on the same cores.
            </p>
          </div>
          <div className="chip-row">
            {downloads.length > 0 ? (
              downloads.map(d => (
                <a key={d.label} href={d.href} className={d.primary ? "btn btn-primary btn-lg" : "btn btn-lg"}
                  {...(d.primary ? { "data-umami-event": "tickwait-download" } : {})}>{d.label}</a>
              ))
            ) : (
              <p className="mono fs-sm tw-muted">TickWait {rel.version} isn&apos;t published yet. Downloads will be linked here once it is.</p>
            )}
            <a href="#method" className="btn btn-lg btn-ghost">How it measures</a>
          </div>
        </div>
      </section>

      <section className="sec sec-alt">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">What it shows</span>
            <h2 className="section-title">Three numbers your console doesn&apos;t have</h2>
          </div>
          <div className="feat-grid">
            <div className="feat">
              <h3>Every tick, split</h3>
              <p>On Paper and its forks, each tick is timed and split into CPU work, waiting for a CPU,
                and the rest: garbage-collection pauses, disk, locks and, on a virtual machine, the
                moments its host took the core away.</p>
            </div>
            <div className="feat">
              <h3>Every second, split</h3>
              <p>Each second the main thread is working, waiting for a core, or neither (idle or blocked). Waiting between
                ticks doesn&apos;t lengthen a tick. It starts the next one late, which is what TPS feels.</p>
            </div>
            <div className="feat">
              <h3>Who made it wait</h3>
              <p>Waiting while the server was throttled is its plan&apos;s CPU limit. The rest is shared
                between the server&apos;s own threads and other work on the same cores (other servers,
                the host), by how much CPU each used.</p>
            </div>
          </div>
        </div>
      </section>

      <section className="sec">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Calibration · {cal.capturedAt}</span>
            <h2 className="section-title">What the numbers look like</h2>
            <p className="section-sub">
              Test setups on {cal.machine}. They show how each cause reads, and they don&apos;t rank
              anyone&apos;s hosting.
            </p>
          </div>
          <div className="tw-flow">
            <h3 className="pub-k mono">{cal.kernel.what}</h3>
            <div style={{ overflowX: "auto" }}>
              <table className="doc-table">
                <thead>
                  <tr><th>Setup</th><th>On a CPU</th><th>Waiting for one</th><th>of which throttled</th></tr>
                </thead>
                <tbody>
                  {cal.kernel.runs.map(k => (
                    <tr key={k.label}>
                      <td>{k.label}</td>
                      <td>{k.runtimeMs.toLocaleString("en-US")} ms</td>
                      <td>{k.waitMs.toLocaleString("en-US")} ms</td>
                      <td>{k.throttledMs.toLocaleString("en-US")} ms</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <p className="mono fs-xs tw-muted">Each row is one {cal.kernel.windowMs.toLocaleString("en-US")} ms window.</p>
            {cal.paper.runs.length > 0 && (
              <>
                <h3 className="pub-k mono">{cal.paper.what}</h3>
                <div style={{ overflowX: "auto" }}>
                  <table className="doc-table">
                    <thead>
                      <tr><th>Setup</th><th>Waited</th><th>of wanted time</th><th>Plan&apos;s limit</th><th>Own threads</th><th>Other work</th><th>Tick</th><th>TPS</th></tr>
                    </thead>
                    <tbody>
                      {cal.paper.runs.map(p => (
                        <tr key={p.label}>
                          <td>{p.label}</td>
                          <td>{fmtMs(p.waitPerSecondMs)} / s</td>
                          <td>{fmtPct(p.waitShare)}</td>
                          <td>{fmtPct(p.capShare)}</td>
                          <td>{fmtPct(p.selfShare)}</td>
                          <td>{fmtPct(p.outsideShare)}</td>
                          <td>{fmtMs(p.tickMs)} (work {fmtMs(p.tickWorkMs)}, waiting {fmtMs(p.tickWaitMs)})</td>
                          <td>{p.tps.toFixed(1)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </>
            )}
          </div>
        </div>
      </section>

      <section className="sec sec-alt" id="install">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Install</span>
            <h2 className="section-title">Leave it running through your busy hours</h2>
          </div>
          <div className="tw-flow">
            <ol className="tw-steps">
              <li>Put the TickWait jar in your server&apos;s plugins folder and restart.</li>
              <li>After a minute, <span className="mono">/tickwait status</span> shows the last 60 seconds.</li>
              <li>Keep it running through the hours your players are on. It keeps up to 7 days of per-minute numbers in plugins/TickWait, across restarts.</li>
              <li><span className="mono">/tickwait report</span> sums everything. <span className="mono">/tickwait share</span> turns it into a link you can post.</li>
            </ol>
            <p className="tw-text">
              The server has to run on Linux, under Paper, Spigot, Purpur or another Paper fork. The
              per-tick split needs a Paper build with tick events (current Paper and its forks).
              Elsewhere (Spigot, old Paper) you get the per-second split. Folia isn&apos;t supported
              yet, because it has no single main thread to watch.
            </p>
            <p className="mono fs-xs tw-muted">
              Run on, {cal.capturedAt}: {cal.testedOn.join(" · ")}.
            </p>
            <div style={{ overflowX: "auto" }}>
              <table className="doc-table tw-cmds">
                <tbody>
                  {COMMANDS.map(([c, d]) => (
                    <tr key={c}><td className="mono">{c}</td><td>{d}</td></tr>
                  ))}
                </tbody>
              </table>
            </div>
            <p className="mono fs-xs tw-muted">All commands need the tickwait.admin permission (operators by default).</p>
          </div>
        </div>
      </section>

      <section className="sec" id="method">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Method</span>
            <h2 className="section-title">What it reads, and how it splits the waiting</h2>
          </div>
          <div className="tw-flow">
            <div style={{ overflowX: "auto" }}>
              <table className="doc-table">
                <tbody>
                  {READS.map(([f, d]) => (
                    <tr key={f}><td className="mono">{f}</td><td>{d}</td></tr>
                  ))}
                </tbody>
              </table>
            </div>
            <p className="tw-text">
              Waiting in a second when the cgroup was throttled counts toward the plan&apos;s CPU limit,
              up to how long it was throttled. That is an upper bound, since the kernel doesn&apos;t say
              which thread each throttled moment held back. What&apos;s left is shared between the
              server&apos;s other threads and other work on the cores it may use, in proportion to the
              CPU time each used in that second. It&apos;s an estimate by proportion and doesn&apos;t say
              who caused the waiting, so when both were busy, both get a share.
            </p>
            <p className="tw-text">
              Time that is neither running nor waiting lands in the per-second &quot;idle or
              blocked&quot; part and the per-tick &quot;other&quot; part: garbage-collection pauses, disk,
              locks, interrupts and, on a virtual machine, moments the hypervisor took the core away
              (steal), which the guest kernel counts as neither.
            </p>
            <h3 className="pub-k mono">What it costs</h3>
            <p className="tw-text">
              On Paper, {cal.overhead.readsPerTick} reads of a small kernel file per tick, about{" "}
              {cal.overhead.readUs} µs each on our DEV box, plus a sampler thread that used{" "}
              {cal.overhead.samplerMsPerSecond} ms of CPU a second there.
            </p>
            <h3 className="pub-k mono">What it can&apos;t tell you</h3>
            <ul className="bench-limits">
              <li>Inside a virtual machine, steal is reported for the whole machine, not for the cores your server runs on.</li>
              <li>Some hosts show a server its own version of /proc/stat (LXCFS). Other work on its cores can&apos;t be measured there, so waiting the CPU limit doesn&apos;t explain is left unattributed.</li>
              <li>It reads the CPU limit of the server&apos;s own cgroup. It doesn&apos;t see a limit set higher up, on the container or VM around it, as some LXC and Proxmox setups do. Waiting caused by such a limit is then shared out between the other causes.</li>
              <li>When a counter is missing, TickWait shows &quot;—&quot; rather than 0.</li>
              <li>Waiting isn&apos;t the only cause of lag. A long tick with little waiting is the server&apos;s own work (a profiler such as spark shows where it goes) or, on a virtual machine, steal. For steal, check the VM steal figure.</li>
            </ul>
          </div>
        </div>
      </section>

      <section className="sec sec-alt" id="share">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Sharing</span>
            <h2 className="section-title">What /tickwait share sends</h2>
          </div>
          <div className="feat-grid">
            <div className="feat">
              <h3>Sent</h3>
              <p>Per-hour sums of the counters above, player counts included, an hour-of-day profile,
                the CPU model, CPU count and limit, cgroup version, OS, kernel, Java and server versions,
                and the host and plan labels if you set them.</p>
            </div>
            <div className="feat">
              <h3>Not sent</h3>
              <p>The server&apos;s address, player names, the world, chat. The IP address an upload or a
                delete comes from is counted, in memory, toward hourly limits, and isn&apos;t saved with
                the report. For an upload, it&apos;s also compared with our servers&apos; addresses.</p>
            </div>
            <div className="feat">
              <h3>Who can see it</h3>
              <p>Anyone with the link. Report pages ask search engines not to index them.
                <span className="mono"> /tickwait unshare &lt;id&gt;</span> deletes one;
                <span className="mono"> /tickwait export</span> shows the exact upload first.</p>
            </div>
          </div>
        </div>
      </section>

      <section className="sec" id="fleet">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Our own servers</span>
            <h2 className="section-title">Measured on TrueTick</h2>
            <p className="section-sub">
              TrueTick runs Minecraft servers, so TickWait measures us too. This list has the reports
              we measured on our own nodes. Customers&apos; servers run on those nodes as well, so a
              report isn&apos;t listed just because it came from one of those nodes. We add ours by hand.
            </p>
          </div>
          {fleet === null ? (
            <p className="mono fs-sm tw-muted">Our reports are temporarily unavailable. Reload in a minute.</p>
          ) : fleet.length === 0 ? (
            <p className="mono fs-sm tw-muted">None listed yet. Our reports will appear here once we&apos;ve measured our nodes.</p>
          ) : (
            <div style={{ overflowX: "auto" }}>
              <table className="doc-table">
                <thead><tr><th>Report</th><th>Region</th><th>Measured</th><th>Waited</th><th>of wanted time</th></tr></thead>
                <tbody>
                  {fleet.map(f => {
                    const totals = parseTickWaitTotals(f.payloadJson);
                    const d = totals ? derive(totals) : null;
                    return (
                      <tr key={f.id}>
                        <td><Link href={`/tickwait/r/${f.id}`}>{utcDay(f.createdAtUnix)}</Link></td>
                        <td>{REGION_NAMES[f.fleetRegion] ?? f.fleetRegion.toUpperCase()}</td>
                        <td>{measuredDuration(f.minutes)}</td>
                        <td>{d ? `${fmtMs(d.waitPerSecondMs)} / s` : "—"}</td>
                        <td>{d ? fmtPct(d.waitShare) : "—"}</td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          <p className="pub-meta">
            TickWait is made by TrueTick, a Minecraft host. It measures every host the same way, ours
            included.{rel.sourceUrl ? <> Its code is MIT-licensed and <a href={rel.sourceUrl}>public</a>, so you can check that.</> : null}{" "}
            TickWait was written with Claude, Anthropic&apos;s AI, and tested on TrueTick&apos;s servers.
          </p>
        </div>
      </section>
    </main>
  );
}
