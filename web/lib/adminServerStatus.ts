// Mirrors the failure condition StatusChip (web/components/ui/StatusChip.tsx)
// uses to pick a warn/bad dot — kept in sync deliberately so "Problem" here
// never disagrees with what the chip shows in the same row.
export function isServerProblem(state: string, startError?: string): boolean {
  if (state === "install_failed" || state === "start_failed") return true;
  if (state === "hibernated" && !!startError) return true;
  return false;
}

export type ServerBucket = "running" | "sleeping" | "transitional" | "problem";

export function serverBucket(state: string, startError?: string): ServerBucket {
  if (isServerProblem(state, startError)) return "problem";
  if (state === "running") return "running";
  if (state === "hibernated") return "sleeping";
  return "transitional";
}
