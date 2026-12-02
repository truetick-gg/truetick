// Disk-quota banner (ADR-0020 layer 3): shown when the per-server du-sweep
// tripped the cap and hibernated the server. The owner frees space via the file
// browser below; the sweep rechecks every few minutes and clears the flag.
export function QuotaStatus({ quotaExceeded }: { quotaExceeded?: boolean }) {
  if (!quotaExceeded) return null;
  return (
    <div className="block mono" style={{ padding: 16, borderColor: "var(--bad)" }}>
      <p style={{ color: "var(--bad)", margin: 0 }}>
        Server stopped: disk quota exceeded. Delete files below to free space. We recheck every few minutes, then you can start it again.
      </p>
    </div>
  );
}
