import type { Incident } from "@/lib/incidents";

export default function IncidentLog({ entries, since }: { entries: Incident[]; since: string }) {
  return (
    <section>
      <h2 className="section-title" style={{ fontSize: 22, marginBottom: 6 }}>Incident log</h2>
      <p className="mono" style={{ color: "var(--text-mute)", marginBottom: 18 }}>
        Customer-visible incidents, written down since {since}. Anything earlier is not
        backfilled, because our internal record before that date is incomplete.
      </p>
      {entries.length === 0 ? (
        <p className="mono" style={{ color: "var(--text-mute)" }}>Nothing recorded yet.</p>
      ) : (
        <ul style={{ listStyle: "none", padding: 0, margin: 0, display: "grid", gap: 18 }}>
          {entries.map(e => (
            <li key={`${e.date}-${e.title}`}>
              <div className="mono fs-sm" style={{ color: "var(--text-dim)"}}>{e.date} · {e.duration}</div>
              <div style={{ fontWeight: 600, margin: "2px 0 4px" }}>{e.title}</div>
              <p style={{ margin: 0 }}>{e.impact}</p>
              <p className="mono fs-sm" style={{ margin: "4px 0 0", color: "var(--text-mute)"}}>{e.resolution}</p>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
