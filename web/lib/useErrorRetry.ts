"use client";
import * as Sentry from "@sentry/nextjs";
import { useCallback, useEffect, useState, useTransition } from "react";
import { useRouter } from "next/navigation";

// useRefreshRetry: the retry an App Router error boundary actually needs.
// reset() alone only clears the boundary's error state (Next's
// ErrorBoundaryHandler), so the page re-renders from the SAME RSC payload that
// just failed and a server-side failure comes straight back. router.refresh()
// fetches a new payload first; doing both in one transition keeps the error
// panel up until that payload is ready.
export function useRefreshRetry(reset: () => void): { retry: () => void; pending: boolean } {
  const router = useRouter();
  const [pending, startTransition] = useTransition();
  const retry = useCallback(() => {
    startTransition(() => {
      router.refresh();
      reset();
    });
  }, [router, reset]);
  return { retry, pending };
}

// Delays before each automatic retry. The failure this is for is the
// control-plane restarting during a deploy: an open page used to sit on the
// error panel until someone clicked (LivePoller lives inside the page, so the
// boundary had unmounted it). After the last delay only the button retries —
// a failure that outlasts all of them is not a blip.
export const AUTO_RETRY_DELAYS_MS = [2_000, 4_000, 8_000, 16_000, 30_000];

// Module scope on purpose: a retry that fails again REMOUNTS the fallback
// (reset() swaps it for the page, the page throws, a fresh fallback mounts),
// so component state would restart at the first delay and retry every 2 s
// forever. A failure long after the last attempt starts a new series.
//
// A series is one incident: it runs from the first fallback mount through
// every remount a failed retry causes (the old fallback unmounts and the next
// one mounts in the same commit), and ends once no fallback has been mounted
// for SERIES_END_MS — the page rendered again, or the owner went elsewhere.
// The next failure then starts at the first delay, and is reported again.
export const SERIES_END_MS = 1_000;
const SERIES_RESET_MS = 120_000;
let attempts = 0;
let lastAttemptAt = 0;
let reported = false;
let mountedFallbacks = 0;
let seriesEnd: ReturnType<typeof setTimeout> | undefined;

// useErrorSeries: every error fallback calls it. It counts the fallback in the
// current series, and reports a client-side error to Sentry once per series:
// a persistent render bug fails each retry the same way, and each failure
// remounts the fallback. A server error arrives with a digest and
// instrumentation.ts (onRequestError) has reported it already. Inert without
// a DSN.
export function useErrorSeries(error: Error & { digest?: string }): void {
  useEffect(() => {
    clearTimeout(seriesEnd);
    mountedFallbacks += 1;
    return () => {
      mountedFallbacks -= 1;
      if (mountedFallbacks > 0) return;
      seriesEnd = setTimeout(() => {
        attempts = 0;
        lastAttemptAt = 0;
        reported = false;
      }, SERIES_END_MS);
    };
  }, []);
  useEffect(() => {
    if (error.digest || reported) return;
    reported = true;
    Sentry.captureException(error);
  }, [error]);
}

// "waiting": an automatic retry is scheduled. "offline": the browser reports
// no connection; the next retry fires when it comes back. "done": no more
// automatic retries in this series.
export type AutoRetryStatus = "waiting" | "offline" | "done";

// useAutoRetry retries on a backoff schedule while the browser is online and
// the tab is visible (a hidden tab waits, like LivePoller does). Retrying only
// re-renders the page — it never repeats whatever action failed. The boundary
// also calls useErrorSeries, which ends the series when the page recovers.
export function useAutoRetry(retry: () => void): AutoRetryStatus {
  const [status, setStatus] = useState<AutoRetryStatus>("waiting");
  useEffect(() => {
    if (Date.now() - lastAttemptAt > SERIES_RESET_MS) attempts = 0;
    if (attempts >= AUTO_RETRY_DELAYS_MS.length) {
      setStatus("done");
      return;
    }
    let due = false; // the delay passed while offline or hidden
    const canTry = () => navigator.onLine !== false && document.visibilityState !== "hidden";
    const attempt = () => {
      attempts += 1;
      lastAttemptAt = Date.now();
      retry();
    };
    const onChange = () => {
      setStatus(navigator.onLine === false ? "offline" : "waiting");
      if (due && canTry()) {
        due = false;
        attempt();
      }
    };
    const timer = setTimeout(() => {
      if (canTry()) attempt();
      else due = true;
    }, AUTO_RETRY_DELAYS_MS[attempts]);
    onChange();
    window.addEventListener("online", onChange);
    window.addEventListener("offline", onChange);
    document.addEventListener("visibilitychange", onChange);
    return () => {
      clearTimeout(timer);
      window.removeEventListener("online", onChange);
      window.removeEventListener("offline", onChange);
      document.removeEventListener("visibilitychange", onChange);
    };
  }, [retry]);
  return status;
}
