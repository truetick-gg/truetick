import type { ReactNode } from "react";
import { GrassCube } from "./GrassCube";

export function Empty({
  title,
  body,
  actions,
  children,
  cube = true,
}: {
  title: string;
  body?: string;
  actions?: ReactNode;
  /** Extra content between the body and the actions (a steps list, a note). */
  children?: ReactNode;
  cube?: boolean;
}) {
  return (
    <div className="empty">
      {cube && <span className="cube"><GrassCube size={44} /></span>}
      <h3>{title}</h3>
      {body && <p>{body}</p>}
      {children}
      {actions && <div className="empty-actions">{actions}</div>}
    </div>
  );
}
