"use client";
import { useEffect } from "react";
import { useRouter } from "next/navigation";

export function LivePoller({ intervalMs = 4000 }: { intervalMs?: number }) {
  const router = useRouter();
  useEffect(() => {
    const t = setInterval(() => {
      // background tabs skip the tick — each refresh re-fetches metrics/backups/mods
      if (!document.hidden) router.refresh();
    }, intervalMs);
    // instant refresh when the user returns to this tab
    const onVis = () => { if (!document.hidden) router.refresh(); };
    document.addEventListener("visibilitychange", onVis);
    return () => { clearInterval(t); document.removeEventListener("visibilitychange", onVis); };
  }, [router, intervalMs]);
  return null;
}
