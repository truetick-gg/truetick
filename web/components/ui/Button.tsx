import { forwardRef, type ButtonHTMLAttributes, type ReactNode } from "react";
import { cx } from "./cx";
type Variant = "default" | "primary" | "ghost" | "danger";
type Size = "sm" | "md" | "lg";
export type ButtonProps = ButtonHTMLAttributes<HTMLButtonElement> & {
  variant?: Variant; size?: Size; busy?: boolean; busyLabel?: ReactNode; icon?: ReactNode;
};
const VARIANT: Record<Variant, string> = { default: "", primary: "btn-primary", ghost: "btn-ghost", danger: "btn-danger" };
export const Button = forwardRef<HTMLButtonElement, ButtonProps>(function Button(
  { variant = "default", size = "md", busy = false, busyLabel, icon, className, children, disabled, type = "button", ...rest }, ref,
) {
  return (
    <button ref={ref} type={type} disabled={disabled || busy}
      className={cx("btn", VARIANT[variant], size === "lg" && "btn-lg", size === "sm" && "btn-sm", className)} {...rest}>
      {icon}
      {busy && busyLabel ? busyLabel : children}
    </button>
  );
});
