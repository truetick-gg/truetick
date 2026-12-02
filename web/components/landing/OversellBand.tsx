import { arm, oversellRatio, armLabel, tickBudgetPct, benchRun } from "@/lib/bench";

/**
 * "Why others lag" — the reason and the measurement, as ONE
 * landing section (#honesty).
 *
 * Until 2026-09-26 this was two adjacent sections that said the same thing
 * twice: a measured band ("We put three servers on one thread…") and, right
 * under it, #honesty explaining the single tick thread and quoting the same
 * ratio again in a sentence. The UI/UX audit (2026-09-23) flagged the repeat;
 * the founder approved merging them. The explanation leads, the measurement is
 * its evidence (anchored #oversell for deep links).
 *
 * The "Typical overseller / TrueTick" ✗/✓ cards that closed the section were
 * cut on 2026-11-09 (landing compression): a visitor from The Daily Emerald's
 * audience called the page cluttered and template-like, and the cards restated
 * the hero and the measurement in the most template-shaped form on the page.
 *
 * Every number is read from lib/bench (which reads the harness result copied by
 * scripts/gen-bench-data.mjs and guarded by test/bench-data.test.ts). Nothing is
 * retyped: a hardcoded figure would survive a re-measurement and become a lie at
 * the exact moment result.json is updated.
 *
 * Deliberately absent: the "~100 servers per core" figure. Nothing we have
 * sources it, and this run compared 1 server against 3.
 */
export function OversellBand() {
  const dedicated = arm("dedicated");
  const shared = arm("oversubscribed");
  const m = benchRun.manifest;
  const ratio = oversellRatio();

  return (
    <section className="sec oband-sec" id="honesty">
      <div className="wrap">
        <div className="sec-head">
          <span className="eyebrow">Why others lag</span>
          <h2 className="section-title">Why servers lag when everyone is online</h2>
          <p className="section-sub">
            Minecraft runs a world&apos;s tick on one thread. When a host puts several servers on
            one core, they wait for each other, and TPS drops in the evening when everyone joins.
            We ran the same world on the same machine once alone and once with {shared.servers}{" "}
            servers sharing its CPU thread.
          </p>
        </div>
      </div>

      {/* Deliberately in .wrap, not .sec-bleed. Full-bleed was tried and looked
          like a layout bug: the heading, the sub and the provenance line all sit
          on the page measure, so a band running edge-to-edge reads as unowned
          rather than as emphasis — and at 2560px each arm became mostly empty,
          reintroducing the dead-space problem this redesign exists to remove.
          If a future section does want full width: do NOT use `width: 100vw`.
          100vw counts the scrollbar gutter, so it overflows every page that
          scrolls, and body{overflow-x:hidden} then hides the symptom instead of
          fixing it. Make the element a direct child of <section>, outside .wrap. */}
      <div className="wrap" id="oversell">
        <div className="oband">
          <div className="oband-arm good">
            <div className="oband-arm-k mono">{armLabel(dedicated)}</div>
            <div className="oband-arm-v">{dedicated.stats.tpsAvg}<small>TPS</small></div>
            <div className="oband-arm-d mono">
              {dedicated.stats.msptAvg} ms per tick · {tickBudgetPct(dedicated).toFixed(0)}% of the 50 ms budget
            </div>
          </div>
          <div className="oband-ratio">
            <div className="oband-ratio-v">{ratio.toFixed(2)}×</div>
            <div className="oband-ratio-k mono">the tick cost</div>
          </div>
          <div className="oband-arm bad">
            <div className="oband-arm-k mono">{armLabel(shared)}</div>
            <div className="oband-arm-v">{shared.stats.tpsAvg}<small>TPS</small></div>
            <div className="oband-arm-d mono">
              {shared.stats.msptAvg} ms per tick · {tickBudgetPct(shared).toFixed(0)}% of the 50 ms budget
            </div>
          </div>
        </div>
      </div>

      <div className="wrap">
        <p className="mono oband-prov">
          {m.serverType} {m.mcVersion} · {m.load.count} {m.load.mob}s · {m.warmupSec}s warm-up,
          {" "}{m.durationSec}s sampled · {m.box.cpuModel} · {m.capturedAt.slice(0, 10)}
        </p>
        <p className="oband-links">
          <a className="link" href="/benchmarks/cpu-oversell">Method in full</a>
          {" · "}
          <a className="link" href="/benchmarks/cpu-oversell#limits">What this does not show</a>
          {" · "}
          <a className="link" href="/benchmarks/cpu-oversell/data.json">Raw result.json</a>
          {" · "}
          <a className="link" href="/benchmarks/cpu-oversell#rejected">Three runs that didn&apos;t survive review</a>
        </p>
      </div>
    </section>
  );
}
