import type { ReactNode } from "react";
import { cx } from "./cx";

export function RunBanner({
  tone,
  children,
  action,
}: {
  tone?: "warn";
  children: ReactNode;
  action?: ReactNode;
}) {
  return (
    <div className={cx("run-banner", tone === "warn" && "warn")}>
      {children}
      {action}
    </div>
  );
}
