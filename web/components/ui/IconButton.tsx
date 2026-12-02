import type { ReactNode, ButtonHTMLAttributes } from "react";
import { cx } from "./cx";
export function IconButton({ icon, label, square, className, ...rest }: { icon: ReactNode; label: string; square?: boolean } & Omit<ButtonHTMLAttributes<HTMLButtonElement>, "aria-label">) {
  return <button type="button" aria-label={label} className={cx(square ? "ico-sq" : "icon-btn", className)} {...rest}>{icon}</button>;
}
