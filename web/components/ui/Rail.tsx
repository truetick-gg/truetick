"use client";
import type { ReactNode } from "react";
import { cx } from "./cx";

export function RailLayout({ children }: { children: ReactNode }) {
  return <div className="block rail-layout">{children}</div>;
}

export function Rail({ children }: { children: ReactNode }) {
  return <nav className="rail">{children}</nav>;
}

export function RailItem({
  active,
  danger,
  icon,
  end,
  onClick,
  children,
}: {
  active?: boolean;
  danger?: boolean;
  icon?: ReactNode;
  /** Trailing slot — e.g. a `.rb-count` badge or a `.rb-dot` live marker. */
  end?: ReactNode;
  onClick?: () => void;
  children: ReactNode;
}) {
  return (
    <button
      type="button"
      className={cx(active && "on", danger && "danger-link")}
      onClick={onClick}
    >
      {icon}
      {children}
      {end}
    </button>
  );
}

/** Section label inside a Rail (groups items, e.g. "Operate" / "Configure"). */
export function RailGroup({ children }: { children: ReactNode }) {
  return <div className="rail-group">{children}</div>;
}

export function RailSep() {
  return <div className="rail-sep" />;
}
