import type { InputHTMLAttributes, SelectHTMLAttributes, TextareaHTMLAttributes, ReactNode } from "react";
import { cx } from "./cx";
type Common = { block?: boolean; sm?: boolean; className?: string };
export function Field(
  props: ({ as?: "input" } & InputHTMLAttributes<HTMLInputElement> & Common)
    | ({ as: "select" } & SelectHTMLAttributes<HTMLSelectElement> & Common)
    | ({ as: "textarea" } & TextareaHTMLAttributes<HTMLTextAreaElement> & Common),
) {
  const { as = "input", block, sm, className, ...rest } = props as any;
  const cls = cx("field", block && "field--block", sm && "field--sm", className);
  if (as === "select") return <select className={cls} {...rest} />;
  if (as === "textarea") return <textarea className={cls} {...rest} />;
  return <input className={cls} {...rest} />;
}
export function FieldLabel({ children, className }: { children: ReactNode; className?: string }) {
  return <label className={cx("field-label", className)}>{children}</label>;
}
export function FieldHint({ tone, className, children }: { tone?: "ok" | "bad"; className?: string; children: ReactNode }) {
  return <span className={cx("field-hint", tone, className)}>{children}</span>;
}
