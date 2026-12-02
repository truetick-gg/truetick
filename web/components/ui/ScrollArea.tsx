import type { HTMLAttributes } from "react";
import { cx } from "./cx";

type Props = HTMLAttributes<HTMLDivElement> & {
  /** Порог высоты (px). Блок растёт по контенту и скроллит сверх лимита.
   *  Инлайном ставится min(<maxHeight>px, 60vh) — на мобиле не длиннее ~60% экрана. */
  maxHeight: number;
};

export function ScrollArea({ maxHeight, className, style, children, ...rest }: Props) {
  return (
    <div
      // tabIndex=0 делает контейнер фокусируемым → клавиатурой можно долистать
      // текстовые регионы без интерактивных детей (леджер, аудит, консоль),
      // которые после cap высоты иначе недостижимы. Callers могут переопределить.
      tabIndex={0}
      className={cx("scroll-area styled-scroll", className)}
      style={{ maxHeight: `min(${maxHeight}px, 60vh)`, ...style }}
      {...rest}
    >
      {children}
    </div>
  );
}
