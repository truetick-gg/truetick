import { cx } from "./cx";
export function GrassCube({ size = 34, className }: { size?: number; className?: string }) {
  return <span className={cx("grass-cube", className)} style={{ ["--s" as any]: `${size}px` }} aria-hidden="true" />;
}
