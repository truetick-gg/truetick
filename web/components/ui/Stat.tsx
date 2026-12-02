import type { ReactNode } from "react";

export function StatRow({ children }: { children: ReactNode }) {
  return <div className="stat-row">{children}</div>;
}

export function Stat({
  k,
  v,
  u,
  sub,
  tone,
}: {
  k: string;
  v: ReactNode;
  u?: string;
  sub?: ReactNode;
  tone?: "good" | "warn" | "bad";
}) {
  return (
    <div className="stat" data-tone={tone}>
      <div className="k">{k}</div>
      <div className="v">
        {v}
        {u && <span className="u">{u}</span>}
      </div>
      {sub && <div className="sub">{sub}</div>}
    </div>
  );
}
