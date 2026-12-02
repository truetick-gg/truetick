"use client";
import { useEffect, useRef } from "react";
import { syncVerifiedCookieAction } from "@/app/actions";

// Mounted by the dashboard layout only when the cookie says "unverified" but the
// API says "verified" (lib/verifyBanner.ts). One call per mount re-issues the
// cookie so later renders stop asking the API; see syncVerifiedCookieAction.
export function VerifiedCookieSync() {
  const done = useRef(false);
  useEffect(() => {
    if (done.current) return;
    done.current = true;
    void syncVerifiedCookieAction().catch(() => {});
  }, []);
  return null;
}
