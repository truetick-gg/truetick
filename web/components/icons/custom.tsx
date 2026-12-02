// Custom pixel icons in the Pixelarticons 24x24 grid (generated set lives in
// pixel.tsx). Everything except GrassBlock inherits text color (currentColor).
import type { SVGProps } from "react";

/** Общие пропсы пиксель-иконок: стандартные SVG-пропсы + size (16/20/24, default 20). */
export type IconProps = SVGProps<SVGSVGElement> & { size?: number };

function Px({ size = 20, fill = "currentColor", children, ...rest }: IconProps & { fill?: string }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      {...(fill ? { fill } : {})}
      shapeRendering="crispEdges"
      aria-hidden="true"
      {...rest}
    >
      {children}
    </svg>
  );
}

/** Знак-пульс без фона/рамки — иконочная форма бренд-знака (TPS). */
export function IconPulse(props: IconProps) {
  return (
    <Px {...props}>
      <rect x="2" y="14" width="4" height="2" />
      <rect x="6" y="12" width="2" height="2" />
      <rect x="8" y="8" width="2" height="4" />
      <rect x="10" y="4" width="2" height="4" />
      <rect x="12" y="8" width="2" height="6" />
      <rect x="14" y="14" width="2" height="4" />
      <rect x="16" y="12" width="2" height="2" />
      <rect x="18" y="14" width="4" height="2" />
    </Px>
  );
}

/** Ящик/модпак: контур с крышкой и «скотчем». */
export function IconBox(props: IconProps) {
  return (
    <Px {...props}>
      <rect x="3" y="4" width="18" height="2" />
      <rect x="3" y="6" width="2" height="14" />
      <rect x="19" y="6" width="2" height="14" />
      <rect x="3" y="18" width="18" height="2" />
      <rect x="5" y="9" width="14" height="2" />
      <rect x="11" y="4" width="2" height="7" />
    </Px>
  );
}

/** Пауза: две полосы — hibernate/suspend (в Pixelarticons нет pause). */
export function IconPause(props: IconProps) {
  return (
    <Px {...props}>
      <rect x="6" y="5" width="4" height="14" />
      <rect x="14" y="5" width="4" height="14" />
    </Px>
  );
}

/** Грасс-блок: фиксированная палитра трава/земля (не currentColor). */
export function IconGrassBlock(props: IconProps) {
  return (
    <Px fill="" {...props}>
      <rect x="2" y="4" width="20" height="6" fill="#6cc24a" />
      <rect x="2" y="4" width="20" height="2" fill="#8fe35c" />
      <rect x="2" y="10" width="20" height="10" fill="#7c5331" />
      <rect x="4" y="10" width="3" height="2" fill="#6cc24a" />
      <rect x="14" y="10" width="4" height="2" fill="#6cc24a" />
      <rect x="6" y="14" width="2" height="2" fill="#553720" />
      <rect x="16" y="15" width="2" height="2" fill="#553720" />
    </Px>
  );
}
