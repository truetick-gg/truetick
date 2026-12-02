"use client";

// Mounted by FileBrowser only while the selection is non-empty (it owns the
// `Set<string>` of selected names) — this component never needs to render an
// "nothing selected" state of its own.
//
// The visible label is "Delete selected", not bare "Delete": the single-item
// delete flow (FileRowMenu's "Delete" item, then the confirm dialog's own
// "Delete" button) already owns that exact word, and once the measured
// confirm dialog opens over THIS bar, a bare "Delete" here would sit on
// screen at the same time as the dialog's "Delete" — two controls with the
// same accessible name, one of them destructive and one of them a step away
// from being destructive.
export function BulkBar({
  count, hiddenCount = 0, onDelete, onClear, busy = false, clearDisabled = busy,
}: {
  count: number;
  hiddenCount?: number;
  onDelete: () => void;
  onClear: () => void;
  /** Disabled for the WHOLE span of any in-flight mutation FileBrowser
   *  considers "busy" (a bulk delete, a single delete's own measurement, an
   *  upload loop, a rename/copy/create's action+reload) — not just while a
   *  dialog is open. The measuring phase has no modal over this button yet,
   *  so a fast double-click before confirm() opens one would otherwise
   *  start a second measure/dialog cycle on top of the first. */
  busy?: boolean;
  /** Clear's OWN hazard is narrower than Delete selected's: it only ever
   *  touches the local selection Set, never the server, so it cannot
   *  conflict with an unrelated upload, a different row's delete, or a
   *  rename in flight — disabling it for those would be wrong, not just
   *  overcautious (S2b-2b Task 5 review round 2). Its one real risk is
   *  clearing the selection out from under a BULK delete's own in-flight
   *  measurement, which would leave bulkDelete holding a snapshot nothing
   *  on screen still calls "selected" — so this defaults to `busy` (the old
   *  single-flag behavior) but callers that track bulk-only busy
   *  separately (FileBrowser does) should pass that narrower flag here
   *  instead. */
  clearDisabled?: boolean;
}) {
  return (
    <div className="fm-bulkbar mono">
      <span style={{ color: "var(--text)" }}>{count} selected</span>
      {/* The selection deliberately survives a filter change, and a bulk
          delete deliberately deletes all of it — so "2 selected" over one
          visible checkbox is correct, and unreadable without this. Rendered
          only when something IS hidden: a permanent "0 hidden" trains the eye
          to skip the line exactly when it starts mattering (the same reason
          FileList's "N of M" only appears while filtering). */}
      {hiddenCount > 0 && (
        <span style={{ color: "var(--text-mute)" }}>{hiddenCount} hidden by the filter</span>
      )}
      <button className="btn btn-danger" style={{ marginLeft: "auto" }} onClick={onDelete} disabled={busy}>
        {busy ? "Working…" : "Delete selected"}
      </button>
      <button className="btn" onClick={onClear} disabled={clearDisabled}>Clear</button>
    </div>
  );
}
