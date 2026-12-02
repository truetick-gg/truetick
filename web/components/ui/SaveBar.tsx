"use client";
import { cx } from "./cx";
import { Button } from "./Button";

export function SaveBar({
  dirtyCount,
  onSave,
  onDiscard,
  saving,
}: {
  dirtyCount: number;
  onSave: () => void;
  onDiscard: () => void;
  saving?: boolean;
}) {
  const dirty = dirtyCount > 0;
  return (
    <div className={cx("savebar", !dirty && "clean")}>
      {dirty ? (
        <>
          <span className="dirty">
            <span className="n">{dirtyCount}</span> unsaved changes
          </span>
          <span className="restart-note">· applies on next restart</span>
        </>
      ) : (
        <span>All changes saved</span>
      )}
      <div className="acts">
        {dirty && (
          <Button onClick={onDiscard}>Discard</Button>
        )}
        <Button variant="primary" busy={saving} busyLabel="Saving…" onClick={onSave}>
          Save settings
        </Button>
      </div>
    </div>
  );
}
