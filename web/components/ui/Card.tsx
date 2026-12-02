import type { ReactNode, HTMLAttributes } from "react";
import { cx } from "./cx";
export function Card({ variant = "1", glow, className, children, ...rest }: { variant?: "1" | "2"; glow?: boolean; children: ReactNode } & HTMLAttributes<HTMLDivElement>) {
  return <div className={cx(variant === "2" ? "block-2" : "block", glow && "card-glow", className)} {...rest}>{children}</div>;
}
