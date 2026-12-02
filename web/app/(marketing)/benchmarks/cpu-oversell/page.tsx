import type { Metadata } from "next";
import Link from "next/link";
import { benchmarkJsonLd, ldJson } from "@/lib/jsonld";
import { benchRun, arm, armLabel, oversellRatio, tickBudgetPct } from "@/lib/bench";
import { og } from "@/lib/og";

export const metadata: Metadata = {
  title: "3:1 CPU oversell on a Minecraft server, measured",
  description:
    "One Paper server on a pinned CPU thread versus three sharing that same thread, same load, same image. Full method, raw data, and the three runs we threw away.",
  alternates: { canonical: "/benchmarks/cpu-oversell" },
  openGraph: og({
    title: "What a 3:1 CPU oversell costs a Minecraft server",
    description: "A measured comparison: one server on a thread vs three on the same thread. Method, raw JSON, and the runs that didn't survive review.",
    url: "/benchmarks/cpu-oversell",
    type: "article",
  }),
};

/**
 * /benchmarks/cpu-oversell — публикация keeper-прогона стенда video/bench.
 *
 * Спека: docs/superpowers/specs/2026-08-08-public-oversell-benchmark-design.md.
 *
 * Каждое число на странице читается из web/content/bench/cpu-oversell.json
 * (копия video/bench/result.json, сторожится web/test/bench-data.test.ts) —
 * в разметке нет ни одного вручную набранного измерения. Отношение армов
 * считается из данных, а не вписано: перезамер обновит и его.
 *
 * Границы применимости стоят В ТЕКСТЕ, не в сноске. Особенно та, что
 * `--cpus=1` — выбор стенда ради единственной переменной, а НЕ квота, которую
 * продаёт продукт (она из dataPlane.cpuTiers, 0.5–4.0 ядра по RAM-тиру, с
 * burst-потолком). Без этой оговорки страница создала бы ложный клейм о нашей
 * собственной модели — тот же класс, что уже стоил 15 дней лжи на
 * /compare/exaroton.
 *
 * Голос: механизм вместо самоназвания (voice.md). Страница не объявляет нас
 * честными — она показывает манифест, сырые данные и забракованные прогоны.
 */

const dedicated = arm("dedicated");
const oversubscribed = arm("oversubscribed");

// Забракованные прогоны — из video/bench/README.md, где они и записаны.
// Это не украшение: метод, у которого не показаны неудачи, нечем проверить.
const REJECTED = [
  {
    h: "Empty load dressed up as a stress test",
    p: "The first recipe summoned 300 zombies in a tight ring. They killed each other off (109 of 300 alive after 20 seconds), and the tick cost 1.8 ms of a 50 ms budget. We were measuring an idle server with extra steps.",
  },
  {
    h: "A quarter of the budget, and double the CPU we meant to give",
    p: "The fixed zombie recipe still only used ~12 ms of the tick budget, so three servers had nothing to contend over. Worse, pinning cpuset 6,14 handed the containers both SMT threads of one core while their quota stayed at one CPU. That made it a 1.5:1 oversell, not the 3:1 we were claiming to test.",
  },
  {
    h: "A load that drained away while being measured",
    p: "Villagers fixed the tick cost, but entity counts fell 49% (dedicated) and 39% (oversubscribed) during sampling. The printed averages described a load that no longer existed, and the two arms were no longer running the same load as each other. Disabling entity cramming didn't stop it; summoning the villagers invulnerable did.",
  },
];

export default function CpuOversellBenchmarkPage() {
  const m = benchRun.manifest;
  const ratio = oversellRatio();
  const forceload = m.load.world.forceload;
  return (
    <main>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(benchmarkJsonLd()) }} />

      {/* ============ QUESTION + ANSWER ============ */}
      <section className="sec page-hero">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Benchmark · {m.capturedAt.slice(0, 10)}</span>
            <h1 className="section-title">What a 3:1 CPU oversell costs a Minecraft server</h1>
            <p className="section-sub">
              If three servers are each promised a CPU thread and all three get the same one, what
              happens to the tick? We ran {m.serverType} {m.mcVersion} pinned to a single logical
              CPU, once alone and once with three servers sharing it, under a load held identical
              and verified at three checkpoints. The average tick went from{" "}
              {dedicated.stats.msptAvg} ms to {oversubscribed.stats.msptAvg} ms
              ({ratio.toFixed(2)}×), and the server stopped keeping up: {dedicated.stats.tpsAvg} TPS
              alone, {oversubscribed.stats.tpsAvg} TPS shared.
            </p>
          </div>
        </div>
      </section>

      {/* ============ RESULTS ============ */}
      <section className="sec sec-alt" id="results">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Result</span>
            <h2 className="section-title">The numbers</h2>
            <p className="section-sub">
              {m.durationSec} seconds sampled every {m.sampleIntervalSec} s, after a {m.warmupSec} s
              warm-up. A tick has a {50} ms budget: spend more and the server runs below 20 TPS.
            </p>
          </div>
          <div style={{ overflowX: "auto" }}>
            <table className="doc-table">
              <thead>
                <tr>
                  <th>Arm</th>
                  <th>MSPT avg</th>
                  <th>p50</th>
                  <th>p95</th>
                  <th>TPS avg</th>
                  <th>Tick budget used</th>
                </tr>
              </thead>
              <tbody>
                {[dedicated, oversubscribed].map(a => (
                  <tr key={a.id}>
                    <td>{armLabel(a)}</td>
                    <td>{a.stats.msptAvg} ms</td>
                    <td>{a.stats.msptP50} ms</td>
                    <td>{a.stats.msptP95} ms</td>
                    <td>{a.stats.tpsAvg}</td>
                    <td>{Math.round(tickBudgetPct(a))}%</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p style={{ marginTop: 18 }}>
            Alone, the server spent {Math.round(tickBudgetPct(dedicated))}% of its tick budget and
            still held {dedicated.stats.tpsAvg} TPS: busy, but never behind. Sharing the thread
            three ways, each tick cost {ratio.toFixed(2)}× as much. That is close to the 3× you
            would predict if three equally loaded servers split one thread evenly, which shows the cost of
            overselling landing directly on the tick.
          </p>
        </div>
      </section>

      {/* ============ METHOD ============ */}
      <section className="sec" id="method">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Method</span>
            <h2 className="section-title">Everything needed to run it again</h2>
          </div>
          <div className="moat-grid">
            <div className="feat">
              <h3>Machine</h3>
              <p className="mono fs-sm">
                {m.box.cpuModel}<br />
                {m.box.cores} logical CPUs · kernel {m.box.kernel}<br />
                host {m.box.host}
              </p>
            </div>
            <div className="feat">
              <h3>Server</h3>
              <p className="mono fs-sm" style={{ wordBreak: "break-all" }}>
                {m.serverType} {m.mcVersion} · heap {m.heapMb} MB<br />
                seed {m.seed} · cpuset {m.cpuset}<br />
                {m.image}
              </p>
            </div>
            <div className="feat">
              <h3>Load</h3>
              <p className="mono fs-sm">
                {m.load.count} {m.load.mob}s per server, radius {m.load.radius}<br />
                {m.load.persistent ? "PersistenceRequired" : "not persistent"} ·{" "}
                {m.load.invulnerable ? "Invulnerable" : "mortal"}<br />
                time {m.load.world.timeSet} · daylight {String(m.load.world.doDaylightCycle)} · spawning{" "}
                {String(m.load.world.doMobSpawning)}<br />
                randomTickSpeed {m.load.world.randomTickSpeed} · maxEntityCramming{" "}
                {m.load.world.maxEntityCramming}<br />
                forceload {forceload.join(", ")}
              </p>
            </div>
          </div>
          <p style={{ marginTop: 22 }}>
            The harness reads the load from a manifest, and that same manifest is published as raw
            JSON below. Mobs are summoned persistent so they don&apos;t despawn, invulnerable so
            they don&apos;t drown or fall, and the world is pinned to night with spawning off so
            nothing wanders into the measurement.
          </p>
        </div>
      </section>

      {/* ============ VERIFICATION ============ */}
      <section className="sec sec-alt" id="verification">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Verification</span>
            <h2 className="section-title">Checking that the load held for the whole run</h2>
            <p className="section-sub">
              A benchmark that doesn&apos;t check its own load can measure anything. Entity counts
              were read over RCON on every container at three points: after seeding, after warm-up,
              and after sampling. A run aborts if any container holds less than half its seeded
              count.
            </p>
          </div>
          <div style={{ overflowX: "auto" }}>
            <table className="doc-table">
              <thead>
                <tr>
                  <th>Container</th>
                  <th>After seed</th>
                  <th>After warm-up</th>
                  <th>After sampling</th>
                </tr>
              </thead>
              <tbody>
                {Object.entries(m.entityCounts).flatMap(([armId, servers]) =>
                  Object.entries(servers).map(([server, c]) => (
                    <tr key={`${armId}/${server}`}>
                      <td className="mono">{server}</td>
                      <td>{c.afterSeed}</td>
                      <td>{c.afterWarmup}</td>
                      <td>{c.afterSampling}</td>
                    </tr>
                  )),
                )}
              </tbody>
            </table>
          </div>
          <p style={{ marginTop: 18 }}>
            All four containers held exactly {m.load.count} through the whole run, so both arms were
            measuring the same load, and it stayed constant.
          </p>
        </div>
      </section>

      {/* ============ REJECTED RUNS ============ */}
      <section className="sec" id="rejected">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">What we threw away</span>
            <h2 className="section-title">Three runs that didn&apos;t survive review</h2>
            <p className="section-sub">
              These produced clean-looking numbers. They were wrong, and each was caught by
              checking the measurement instead of the conclusion.
            </p>
          </div>
          <div className="moat-grid">
            {REJECTED.map(r => (
              <div className="feat" key={r.h}>
                <h3>{r.h}</h3>
                <p>{r.p}</p>
              </div>
            ))}
          </div>
        </div>
      </section>

      {/* ============ LIMITS ============ */}
      <section className="sec sec-alt" id="limits">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Limits</span>
            <h2 className="section-title">What this does not show</h2>
          </div>
          <ul className="bench-limits">
            <li>
              <b>One run, one machine.</b> A single {m.box.cpuModel} on {m.serverType} {m.mcVersion}.
              Different hardware, versions or server software will land somewhere else.
            </li>
            <li>
              <b>The 3:1 arm is ours, not anyone else&apos;s.</b> We built the oversell to measure
              it. This is not a measurement of any other host, and we make no claim about what
              anyone else sells.
            </li>
            <li>
              <b><code>--cpus=1</code> is the bench&apos;s choice, not our pricing.</b> Both arms
              use it so the only variable is how many servers share the thread. Our own servers get
              a quota by RAM tier, not a flat one CPU, and we don&apos;t pin cores at all. See{" "}
              <Link href="/pricing" className="link">pricing</Link> for what a plan includes.
            </li>
            <li>
              <b>Entity load is one kind of load.</b> Mob AI and pathfinding stress the main tick
              thread; redstone, chunk generation and plugin work stress it differently.
            </li>
          </ul>
        </div>
      </section>

      {/* ============ RAW DATA ============ */}
      <section className="sec" id="data">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Raw data</span>
            <h2 className="section-title">The data behind this page</h2>
            <p className="section-sub">
              Every sample from the run is in one JSON file: {m.durationSec / m.sampleIntervalSec}{" "}
              points per container for both arms, plus the full manifest. This page reads the same
              file.
            </p>
          </div>
          <p>
            <a className="btn" href="/benchmarks/cpu-oversell/data.json">Download result.json →</a>
          </p>
          <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 16 }}>
            Captured {m.capturedAt} · CC BY 4.0. Reuse it and cite this page.
          </p>
        </div>
      </section>
    </main>
  );
}
