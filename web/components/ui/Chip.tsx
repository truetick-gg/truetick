import type { ReactNode, HTMLAttributes } from "react";
import { cx } from "./cx";
type Dot = "good" | "warn" | "bad" | "mute";
export function Chip({ dot, children, className, ...rest }: { dot?: Dot; children: ReactNode } & HTMLAttributes<HTMLSpanElement>) {
  return (
    <span className={cx("chip", className)} {...rest}>
      {dot && <span className={cx("dot", `dot-${dot}`)} />}
      {children}
    </span>
  );
}
