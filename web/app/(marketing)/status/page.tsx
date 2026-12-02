import Link from "next/link";
import { getFleetStats } from "@/lib/api";
import { og } from "@/lib/og";
import IncidentLog from "@/components/landing/IncidentLog";
import { INCIDENTS, LOG_SINCE } from "@/lib/incidents";

export const revalidate = 15;

// Not "free capacity per region": the page shows one sum of unreserved cores
// over the nodes that answer (see the tile below), so the snippet says exactly
// that.
export const metadata = {
  title: "Live status",
  description: "Live fleet status: servers running right now, CPU still unreserved on the nodes answering now, and the tick rate the fleet is delivering.",
  alternates: { canonical: "/status" },
  openGraph: og({
    title: "TrueTick — live fleet status",
    description: "Live fleet status: servers running right now, CPU still unreserved on the nodes answering now, and the tick rate the fleet is delivering.",
    url: "/status",
    type: "website",
  }),
};

// Both branches of the page link the monitor: the fallback renders exactly when
// the control-plane is unreachable — that is, at the moment uptime is needed.
const uptimeBlock = (
  <p className="mono pub-line">
    Live platform checks:{" "}
    <a href="https://status.truetick.gg" style={{ color: "var(--grass-bright)" }}>
      status.truetick.gg
    </a>, our own monitor, run on a box kept separate from production.
  </p>
);

export default async function StatusPage() {
  let s: Awaited<ReturnType<typeof getFleetStats>> | null = null;
  try {
    s = await getFleetStats();
  } catch {
    // the public status page must not 500 when the control-plane is unreachable —
    // that's exactly when people come here
  }
  if (!s) {
    return (
      <main className="wrap pub-wrap">
        <header className="pub-head">
          <h1 className="section-title">Live fleet status</h1>
        </header>
        <div className="block pub-card pub-empty">
          <p className="mono">Stats are temporarily unavailable and we&apos;re on it. Reload in a minute.</p>
        </div>
        {uptimeBlock}
        <div className="block pub-card pub-pad"><IncidentLog entries={INCIDENTS} since={LOG_SINCE} /></div>
      </main>
    );
  }
  // CPU is right-sized per RAM tier (ADR-0022), so a single "free server slots"
  // integer is meaningless — tiers reserve different shares. Report unreserved
  // CPU in cores instead, and say what it is: getFleetStats sums every node
  // that answers the capacity read within its deadline (internal/api/
  // fleetstats.go; cluster.CapacityTimeout per node, capacityFanoutTimeout for
  // the lot) — a node that is down or slower is left out of both totals, so
  // the copy says "the nodes answering now", never "all nodes". Free-tier pool
  // and per-node leftovers are included, while a server needs its whole share
  // on one node. EU refused paid wakes with 5.5 such cores in the region
  // (docs/ops/fleet.md, 2026-09-08) — so this is not "free capacity", and not
  // per region.
  const coresFree = Math.max(0, s.coresUsable - s.coresUsed);
  // Re-laid 2026-09-26 (public-pages pass): the explanations used to BE the
  // labels, so each number sat over a paragraph and the three read as a wall of
  // mono text on the bare page grid. Now: a short label, the number, and the
  // explanation as a caption — the same tiles as /s/<slug>, in a card. The
  // wording that matters ("unreserved on the nodes answering now", never
  // "free" or "all nodes") is unchanged: test/status-page.test.tsx pins it.
  return (
    <main className="wrap pub-wrap">
      <header className="pub-head">
        <h1 className="section-title">Live fleet status</h1>
        <p className="mono pub-meta">
          Numbers here are served at most 15 seconds old; reload for the latest. They are aggregated across all customer servers, and individual metrics are private.
        </p>
      </header>
      <section className="block pub-card" aria-label="Fleet readings">
        <div className="pstat-grid pstat-3">
          <div className="pstat">
            <div className="k">Servers active now</div>
            <div className="v" style={{ color: "var(--grass-bright)" }}>{s.activeServers}</div>
          </div>
          <div className="pstat">
            <div className="k">Unreserved CPU</div>
            <div className="v" style={{ color: "var(--grass-bright)" }}>{coresFree.toFixed(1)}<small>cores</small></div>
            <p className="d">CPU cores unreserved on the nodes answering now, of {s.coresUsable}. They&apos;re spread over several nodes, so not all of it fits one server</p>
          </div>
          {s.liveSamples > 0 ? (
            <div className="pstat">
              <div className="k">Fleet TPS</div>
              <div className="v" style={{ color: "var(--grass-bright)" }}>{s.avgTps.toFixed(1)}</div>
              <p className="d">avg · min {s.minTps.toFixed(1)}, across {s.liveSamples} server{s.liveSamples === 1 ? "" : "s"} with a live reading (no core excluded)</p>
            </div>
          ) : (
            <div className="pstat">
              <div className="k">Fleet TPS</div>
              <div className="v" style={{ color: "var(--text-mute)" }}>—</div>
              <p className="d">{s.activeServers === 0
                ? "no server is running right now"
                : "no running server has a fresh TPS reading right now, for example because it has just started or runs on a core that reports no tick data"}</p>
            </div>
          )}
        </div>
      </section>
      {uptimeBlock}
      <div className="block pub-card pub-pad"><IncidentLog entries={INCIDENTS} since={LOG_SINCE} /></div>
      <div className="block pub-cta">
        <p className="mono">
          Why we publish this: <Link href="/blog/we-show-our-live-tps">we show our live TPS</Link>.
        </p>
        <Link href="/" className="btn">← truetick.gg</Link>
      </div>
    </main>
  );
}
