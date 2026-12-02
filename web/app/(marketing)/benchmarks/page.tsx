import type { Metadata } from "next";
import Link from "next/link";
import { benchRun, arm, oversellRatio } from "@/lib/bench";
import { collectionJsonLd, ldJson } from "@/lib/jsonld";
import { og } from "@/lib/og";

export const metadata: Metadata = {
  title: "Benchmarks: measurements you can re-run",
  description:
    "Measurements we publish in full: the question, the machine, the load manifest, the raw samples, and the runs we threw away.",
  alternates: { canonical: "/benchmarks" },
  openGraph: og({
    title: "TrueTick benchmarks",
    description: "Measurements published with their method, their raw data, and their failures.",
    url: "/benchmarks",
    type: "website",
  }),
};

/**
 * /benchmarks — индекс. Сейчас в нём один прогон; страница существует, чтобы у
 * будущих замеров был дом и чтобы у раздела был стабильный адрес для ссылок.
 * Список строится из данных, а не перечисляется руками там, где это возможно.
 */
export default function BenchmarksIndexPage() {
  const m = benchRun.manifest;
  const ratio = oversellRatio();
  return (
    <main>
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: ldJson(collectionJsonLd({
        path: "/benchmarks",
        name: "Benchmarks",
        description: "Measurements published with their method, their raw data, and their rejected runs.",
        items: [{ href: "/benchmarks/cpu-oversell", title: "What a 3:1 CPU oversell costs a Minecraft server" }],
      })) }} />
      <section className="sec page-hero">
        <div className="wrap">
          <div className="sec-head">
            <span className="eyebrow">Benchmarks</span>
            <h1 className="section-title">Measurements, published whole</h1>
            <p className="section-sub">
              Everything here is published with the machine it ran on, the image digest, the load
              manifest and every sample as raw JSON. The attempts that were wrong are published
              too, so you can judge the ones that weren&apos;t.
            </p>
          </div>
        </div>
      </section>

      <section className="sec sec-alt">
        <div className="wrap">
          {/* One column at the section-head measure: a 4-column grid held a
              single card in its first quarter (unslop pass 2026-11-06). */}
          <div className="bench-list">
            <div className="feat">
              <h3>
                <Link href="/benchmarks/cpu-oversell" className="link">
                  What a 3:1 CPU oversell costs a Minecraft server →
                </Link>
              </h3>
              <p>
                One {m.serverType} {m.mcVersion} server pinned to a single logical CPU, then three
                sharing that same thread under an identical load. Average tick cost{" "}
                {ratio.toFixed(2)}× more when shared, and TPS fell from{" "}
                {arm("dedicated").stats.tpsAvg} to {arm("oversubscribed").stats.tpsAvg}.
              </p>
              <p className="mono fs-xs" style={{ color: "var(--text-mute)", marginTop: 12 }}>
                Captured {m.capturedAt.slice(0, 10)} · {m.box.cpuModel}
              </p>
            </div>
          </div>
        </div>
      </section>
    </main>
  );
}
