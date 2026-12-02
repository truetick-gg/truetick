import { RunBanner } from "@/components/ui";

// Shown by the server page when lib/serverViewCache served the last good read
// because the control plane failed a background refresh. The age is computed
// from the real time of that read — nothing else on it is a number. "Some
// panels may be empty" is literal: the page's other fetches already fall back
// to empty values when the API fails. LivePoller's next successful tick drops it.
export function StaleNotice({ staleSince, now = Date.now() }: { staleSince: number; now?: number }) {
  const ageS = Math.max(0, Math.round((now - staleSince) / 1000));
  return (
    <div role="status">
      <RunBanner tone="warn">
        Can&apos;t reach TrueTick right now. Showing this server as of {ageS} s ago. Retrying automatically. Some
        panels may be empty until it&apos;s back.
      </RunBanner>
    </div>
  );
}
