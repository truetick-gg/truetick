import { GrassCube } from "@/components/ui";
import type { PlanEstimate } from "@/lib/createServer";

// The live "what you're about to create + cost" panel — the sticky right
// column of the two-pane create-server cockpit. Presentational only: every
// value is computed by the parent (CreateServerForm) and passed in, so the
// honest-gating / pricing logic stays in one place. The estimate's `big`
// figure already traces to lib/pricing.ts via planEstimate().
export function SummaryPanel({
  hostname,
  hostnameValid,
  planName,
  typeLabel,
  engineLabel,
  regionLabel,
  ramGb,
  est,
}: {
  hostname: string;
  hostnameValid: boolean;
  planName: string;
  typeLabel: string;
  engineLabel: string;
  regionLabel: string;
  ramGb: number;
  est: PlanEstimate;
}) {
  const rows: [string, string][] = [
    ["Type", typeLabel],
    ["Engine", engineLabel],
    ["Region", regionLabel],
    ["RAM", `${ramGb} GB`],
  ];
  // Split a leading "~" off the big figure so it can be rendered small (see below).
  const approx = est.big.startsWith("~");
  const bigNum = approx ? est.big.slice(1) : est.big;
  return (
    <div className="block" style={{ padding: 0, borderColor: "var(--grass-deep)", boxShadow: "var(--pix), var(--glow)" }}>
      <div style={{ padding: "16px 18px", borderBottom: "2px solid var(--line)", display: "flex", alignItems: "center", gap: 10 }}>
        <GrassCube size={26} />
        <div style={{ minWidth: 0 }}>
          <div className="mono" style={{ fontSize: 15, fontWeight: 700, color: hostnameValid ? "var(--grass-bright)" : "var(--text-mute)", whiteSpace: "nowrap", overflow: "hidden", textOverflow: "ellipsis" }}>
            {hostname}
          </div>
          <div className="mono fs-2xs" style={{ color: "var(--text-mute)" }}>{planName} plan</div>
        </div>
      </div>
      <dl style={{ margin: 0, padding: "8px 18px" }}>
        {rows.map(([k, v]) => (
          <div key={k} className="mono fs-sm" style={{ display: "flex", justifyContent: "space-between", gap: 12, padding: "7px 0", borderBottom: "1px solid var(--line-soft)" }}>
            <dt style={{ color: "var(--text-mute)" }}>{k}</dt>
            <dd style={{ margin: 0, color: "var(--text)", textAlign: "right", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", maxWidth: "62%" }}>{v}</dd>
          </div>
        ))}
      </dl>
      <div style={{ padding: "6px 18px 18px" }}>
        <div style={{ display: "flex", alignItems: "baseline", gap: 6 }}>
          {/* Render a leading "~" (metered's "approximately") as a small mono
              glyph, not part of the 44px VT323 number — the VT323 tilde at that
              size merges into the "$" and reads as a stray symbol. */}
          {approx ? <span className="mono" style={{ fontSize: 16, color: "var(--text-dim)" }}>~</span> : null}
          <span style={{ fontFamily: "var(--f-display)", fontSize: 44, lineHeight: 1, color: "var(--grass-bright)" }}>{bigNum}</span>
          <span className="mono fs-md" style={{ color: "var(--text-dim)" }}>{est.unit}</span>
        </div>
        <p className="mono fs-xs" style={{ color: "var(--text-dim)", margin: "6px 0 0" }}>{est.detail}</p>
        <p className="mono fs-2xs" style={{ color: "var(--text-mute)", margin: "4px 0 0" }}>{est.foot}</p>
      </div>
    </div>
  );
}
