// web/components/BrandMark.tsx
// Бренд-знак TrueTick — TPS-pulse (канон: спека 2026-06-12-design-system-icons).
// ≥17px — канонический (с рамкой); ≤16px — simplified (жирнее, без рамки).
// Default size=28 — под .brand в наве. aria-hidden="true" по умолчанию;
// если знак — единственный носитель бренда, передай role="img" aria-label="TrueTick".
import type { SVGProps } from "react";

const CANONICAL = (
  <>
    <rect width="12" height="12" fill="#0b110d" />
    <rect x="0" y="0" width="12" height="1" fill="#25382c" />
    <rect x="0" y="11" width="12" height="1" fill="#25382c" />
    <rect x="0" y="0" width="1" height="12" fill="#25382c" />
    <rect x="11" y="0" width="1" height="12" fill="#25382c" />
    <rect x="1" y="7" width="2" height="1" fill="#6cc24a" />
    <rect x="3" y="6" width="1" height="1" fill="#6cc24a" />
    <rect x="4" y="4" width="1" height="2" fill="#8fe35c" />
    <rect x="5" y="2" width="1" height="2" fill="#8fe35c" />
    <rect x="6" y="4" width="1" height="3" fill="#8fe35c" />
    <rect x="7" y="7" width="1" height="2" fill="#6cc24a" />
    <rect x="8" y="6" width="1" height="1" fill="#6cc24a" />
    <rect x="9" y="7" width="2" height="1" fill="#6cc24a" />
  </>
);

const SIMPLIFIED = (
  <>
    <rect width="12" height="12" fill="#0b110d" />
    <rect x="0" y="7" width="3" height="2" fill="#6cc24a" />
    <rect x="3" y="5" width="2" height="2" fill="#6cc24a" />
    <rect x="5" y="1" width="2" height="4" fill="#8fe35c" />
    <rect x="6" y="5" width="2" height="3" fill="#8fe35c" />
    <rect x="8" y="7" width="4" height="2" fill="#6cc24a" />
  </>
);

export function BrandMark({
  size = 28,
  simplified = false,
  ...rest
}: SVGProps<SVGSVGElement> & { size?: number; simplified?: boolean }) {
  return (
    <svg width={size} height={size} viewBox="0 0 12 12" shapeRendering="crispEdges" aria-hidden="true" {...rest}>
      {simplified ? SIMPLIFIED : CANONICAL}
    </svg>
  );
}
