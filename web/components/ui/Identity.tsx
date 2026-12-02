import type { ReactNode } from "react";

export function Identity({
  initial,
  email,
  chips,
  memberSince,
}: {
  initial: string;
  email: string;
  chips?: ReactNode;
  memberSince?: string;
}) {
  return (
    <div className="idhead">
      <div className="ava">{initial}</div>
      <div className="who">
        <h2>{email}</h2>
        <div className="sub">
          {chips}
          {memberSince && <span>Member since {memberSince}</span>}
        </div>
      </div>
    </div>
  );
}
