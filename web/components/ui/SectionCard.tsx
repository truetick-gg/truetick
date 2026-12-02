import type { ReactNode, HTMLAttributes } from "react";
import { cx } from "./cx";

type Props = Omit<HTMLAttributes<HTMLElement>, "title"> & {
  /** Section heading (mono, `.card-h`). Omit for a headless card. */
  title?: ReactNode;
  /** One-line explainer under the heading (`.card-sub`). */
  sub?: ReactNode;
  /** Controls that belong to the whole section — sit on the heading row, right-aligned. */
  actions?: ReactNode;
  children: ReactNode;
};

/**
 * A titled `.block` surface for one page section — the wrapper every panel
 * page uses instead of a bare `h2` over the body grid. Same surface as the
 * Profile/Server rail panes, so Members, API keys, Wallet's ledger and the
 * admin tables stop reading as a different app.
 */
export function SectionCard({ title, sub, actions, className, children, ...rest }: Props) {
  const hasHead = !!title || actions != null;
  return (
    <section className={cx("block section-card", className)} {...rest}>
      {hasHead && (
        <div className="section-card-head">
          {!!title && <h2 className="card-h">{title}</h2>}
          {actions != null && <div className="section-card-actions">{actions}</div>}
        </div>
      )}
      {!!sub && <p className="card-sub">{sub}</p>}
      {children}
    </section>
  );
}
