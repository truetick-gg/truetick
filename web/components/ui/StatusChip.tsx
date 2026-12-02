import { Chip } from "./Chip";
import { isProxyType } from "@/lib/minecraft";

// Map the control-plane lifecycle states to honest labels/dot classes. Transitional
// states (starting/stopping/installing) are shown as themselves, not collapsed to
// "Sleeping". Install states (installing/install_failed) are shown literally.
// Unknown states fall back to raw state text — never a misleading "Sleeping".
type Dot = "good" | "warn" | "bad" | "mute";
const LABELS: Record<string, { text: string; dot: Dot }> = {
  running: { text: "Running", dot: "good" },
  starting: { text: "Starting…", dot: "warn" },
  stopping: { text: "Stopping…", dot: "warn" },
  hibernated: { text: "Sleeping", dot: "mute" },
  installing: { text: "Installing…", dot: "warn" },
  install_failed: { text: "Install failed", dot: "bad" },
  start_failed: { text: "Failed to start", dot: "bad" },
};

// Unbaked hibernated = this server has never finished a boot, which is the only
// thing baked_at (NULL until the first successful start) establishes. It is not
// a problem state — mute dot, not warn — but it is not a process either: the
// background pre-bake (ADR-0018, internal/lifecycle/bake.go BakeNext) skips
// unfunded, unverified and over-quota servers, waits while the node has <= 1
// free slot, and only runs on the control node, and a world can be imported
// before the first boot. So the label names the fact, not a world being made.
// A failing first boot must win over it so the chip never hides a crash loop;
// that label states the fact without promising a retry (an unfunded account
// gets none — ADR-0020 balance gate).
//
// A VELOCITY proxy has no world at all, so it gets neither of those labels
// even when hibernated+unbaked (task-15, live QA 2026-08-15: baked_at is
// generic — set on ANY server's first successful start, proxy included — so a
// fresh, never-started proxy reads !baked same as a fresh game server, and
// without this guard inherited a promise about world generation, a process
// that doesn't exist for it). It falls through to the plain state label
// ("Sleeping"). serverType is optional so every existing caller that doesn't
// pass it keeps today's behavior unchanged.
export function StatusChip({ state, baked = true, startError, serverType }: { state: string; baked?: boolean; startError?: string; serverType?: string }) {
  const proxy = isProxyType(serverType);
  let s: { text: string; dot: Dot };
  if (!proxy && state === "hibernated" && !baked && startError) s = { text: "Sleeping · first boot failed", dot: "warn" };
  else if (!proxy && state === "hibernated" && !baked) s = { text: "Sleeping · not booted yet", dot: "mute" };
  else if (state === "hibernated" && startError) s = { text: "Sleeping · last start failed", dot: "warn" };
  else s = LABELS[state] ?? { text: state, dot: "mute" };
  return <Chip dot={s.dot}>{s.text}</Chip>;
}
