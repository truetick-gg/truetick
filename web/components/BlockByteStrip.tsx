// TrueTick closes on December 1, 2026 (founder, 2026-11-09): the last nodes
// are cancelled at OVH on expiry that day, and every account runs free until
// then (api.SignupCompUntil in cmd/controlplane/main.go; the day below is
// checked against it by test/blockbyte-strip.test.tsx). For people moving on,
// BlockByte (blockbyte.host) set up the code below for TrueTick customers
// (its owner to the founder, 2026-11-10). The strip prints no size for the
// discount: it is BlockByte's to set and to change, and nothing in this repo
// can check it. TrueTick gets nothing for sending people there (founder,
// 2026-11-10), so there is no arrangement to disclose; if one is ever made,
// the strip has to say so. Static server component — no client JS.
export const CLOSING_DAY = "December 1, 2026";
export const BLOCKBYTE_URL = "https://blockbyte.host/";
export const BLOCKBYTE_CODE = "truetick";

export function BlockByteStrip() {
  return (
    <div role="status" className="mono fs-sm"
      style={{
        background: "color-mix(in srgb, var(--warn) 12%, transparent)",
        borderBottom: "2px solid var(--warn)",
        color: "var(--text)",
        padding: "10px 0",
      }}>
      <div className="wrap" style={{ display: "flex", alignItems: "center", gap: 12, flexWrap: "wrap" }}>
        <span>
          <b>TrueTick closes on {CLOSING_DAY}.</b> Download your worlds from your server&apos;s Backups
          before then. Moving to another host? BlockByte gives TrueTick customers a discount with the
          code{" "}
          <b style={{ border: "2px dashed var(--warn)", padding: "1px 8px" }}>{BLOCKBYTE_CODE}</b> at{" "}
          <a href={BLOCKBYTE_URL} target="_blank" rel="noopener">blockbyte.host</a>.
        </span>
      </div>
    </div>
  );
}
