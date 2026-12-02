// The label a backup row carries for the path that took it (R-N4 B1,
// ADR-0089 D05). The kinds are the API's (proto Backup.kind). A row from before
// kinds were recorded ("legacy"), an older API that sends none, or a kind this
// panel does not know yet gets no label — which path took it is not known, and
// a guess would be a claim the platform cannot back.
const KIND_LABELS: Record<string, string> = {
  auto: "Daily",
  manual: "Manual",
  scheduled: "Scheduled",
  adopted: "Recovered",
  reaped: "Final",
};

export function backupKindLabel(kind?: string, reason?: string): string | null {
  if (!kind) return null;
  if (kind === "preop") {
    // reason names the operation the snapshot was taken before, e.g.
    // "version-change" → "Before version change".
    return reason ? `Before ${reason.replace(/-/g, " ")}` : "Before a change";
  }
  return KIND_LABELS[kind] ?? null;
}
