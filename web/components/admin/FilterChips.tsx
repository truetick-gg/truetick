export function FilterChips({
  options, active, onChange,
}: { options: { key: string; label: string; count: number }[]; active: string; onChange: (key: string) => void }) {
  return (
    <div className="mono" style={{ display: "flex", gap: 8, marginBottom: 14, flexWrap: "wrap" }}>
      {options.map((o) => (
        <button
          key={o.key}
          type="button"
          onClick={() => onChange(o.key)}
          style={{
            padding: "4px 10px", fontSize: 13, cursor: "pointer",
            background: active === o.key ? "var(--text)" : "transparent",
            color: active === o.key ? "var(--bg)" : "var(--text)",
            border: "1px solid var(--line)",
          }}
        >
          {o.label} ({o.count})
        </button>
      ))}
    </div>
  );
}
