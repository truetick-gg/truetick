import type { Server } from "@/lib/api";
import { accountPlans, type Plan } from "@/lib/plan";

// One clause per plan the list actually holds, restating its biller:
// internal/billing/meter.go debits running metered servers per GB-hour and
// skips flat ("accruing here too would double-bill them"); the FlatBiller
// (flat.go) charges flat servers once per UTC day they run; free servers count
// against the monthly awake-hour grant and never touch the wallet. (This line
// used to append the metered clause to every account, on the belief that flat
// servers also accrue metered charges — they don't.)
const CLAUSE: Record<Plan, string> = {
  metered: "you pay metered for active GB-hours",
  flat: "flat bills each server per UTC day it runs",
  free: "free draws nothing from your wallet",
};

/**
 * Builds the honest mono summary line shown under the "Servers" heading.
 * Uses real data from the server list: count, sum of RAM in MB, and how each
 * plan present on the list is billed. An empty list names no plan.
 */
export function serversSummaryLine(servers: Server[]): string {
  const n = servers.length;
  const totalMb = servers.reduce((acc, s) => acc + (s.ramMb ?? 0), 0);
  const label = n === 1 ? "server" : "servers";
  const ram = totalMb > 0 ? ` · ${totalMb} MB total` : "";
  const billing = accountPlans(servers).map((p) => ` · ${CLAUSE[p]}`).join("");
  return `${n} ${label}${ram}${billing}`;
}
