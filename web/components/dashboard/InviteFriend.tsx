import { CopyChip } from "@/components/ui";
import { microsToUsd } from "@/lib/money";

export interface InviteFriendProps {
  code: string;
  invitedCount: number;
  earnedMicros: number;
}

// "Invite a friend" block — wallet + profile show the same honest summary:
// the share link (via CopyChip, no hand-rolled clipboard logic) plus either
// an explicit empty state or the real invited/earned numbers. No invented
// progress bars or leaderboards — just what actually happened.
export function InviteFriend({ code, invitedCount, earnedMicros }: InviteFriendProps) {
  const shareUrl = `https://truetick.gg/signup?ref=${code}`;
  return (
    <div>
      <h3 className="card-h">Invite a friend: you get $3, they get $1</h3>
      <div className="card-sub">
        Share your link. When a friend signs up and tops up, you both get credit.
      </div>
      <div style={{ marginTop: 12 }}>
        <CopyChip text={shareUrl} />
      </div>
      <p className="mono" style={{ fontSize: 12.5, color: "var(--text-mute)", marginTop: 12 }}>
        {invitedCount === 0
          ? "No friends invited yet."
          : `${invitedCount} friend${invitedCount === 1 ? "" : "s"} joined · ${microsToUsd(earnedMicros)} earned`}
      </p>
    </div>
  );
}
