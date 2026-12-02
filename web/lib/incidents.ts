export type Incident = {
  date: string;        // YYYY-MM-DD
  title: string;
  impact: string;      // what the customer saw, not what broke inside
  duration: string;    // measured, not estimated
  resolution: string;
};

// The log is maintained FORWARD from this date and intentionally not backfilled: internal
// records before it are provably incomplete — the firsmp outage on 2026-07-24 is documented
// in docs/ops/fleet.md and absent from docs/ops/incidents/. A log that appears complete
// but has missing entries is worse than a short and honest one.
// If the task ships to production on a different day, set the publication date in the same commit.
export const LOG_SINCE = "2026-08-17";

export const INCIDENTS: Incident[] = [];
