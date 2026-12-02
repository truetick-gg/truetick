"use client";
import { useEffect, useState } from "react";
import { useRouter } from "next/navigation";

export function AutoRefresh({ intervalMs = 30000 }: { intervalMs?: number }) {
  const router = useRouter();
  const [since, setSince] = useState(0);
  useEffect(() => {
    const tick = setInterval(() => setSince((s) => s + 1), 1000);
    const refresh = setInterval(() => { router.refresh(); setSince(0); }, intervalMs);
    return () => { clearInterval(tick); clearInterval(refresh); };
  }, [router, intervalMs]);
  return <span className="mono fs-xs" style={{ color: "var(--text-mute)"}}>updated {since}s ago</span>;
}
