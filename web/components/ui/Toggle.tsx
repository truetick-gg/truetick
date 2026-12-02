"use client";
import { cx } from "./cx";

export function Toggle({
  on,
  onChange,
  label,
  sub,
}: {
  on: boolean;
  onChange: (next: boolean) => void;
  label: string;
  sub?: string;
}) {
  return (
    <div className="row-toggle">
      <span className="lbl">
        {label}
        {sub && <small>{sub}</small>}
      </span>
      <button
        type="button"
        className={cx("tgl", on && "on")}
        role="switch"
        aria-checked={on}
        aria-label={label}
        onClick={() => onChange(!on)}
      >
        <i />
      </button>
    </div>
  );
}
