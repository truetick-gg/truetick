"use client";

import { useEffect, useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { isChimeMuted, playChime, shouldChime, unlockChime } from "@/lib/readyChime";

// Hidden-tab refresh cadence while a boot is being watched. LivePoller skips
// hidden tabs (each refresh re-fetches the whole page), so without this the
// page would only learn the server came up when the owner looked back at it.
const HIDDEN_POLL_MS = 4000;
// How long a click on the page keeps a hidden tab watching. On an agent node
// the control plane learns "starting" and "stopping" only from the agent's
// heartbeat (cluster.HeartbeatInterval, 10 s; OnTransition reports just
// RUNNING and HIBERNATED), so right after Start the page still reads
// "hibernated" — and a tab hidden at that moment used to stop watching before
// the boot was ever visible (prod 2026-09-26). A click rather than wiring each
// power button; keys only unlock audio, so typing in the console opens nothing
// (Enter on a focused button still fires a click).
const AFTER_CLICK_MS = 60_000;
// A restart passes stopping → hibernated → starting; keep watching this long
// after the server lands in hibernated so a refresh on that brief step doesn't
// end the watch before "starting" shows up. A plain Stop costs this much polling.
const AFTER_STOP_MS = 30_000;

// Tells the owner their server is up when they are not looking at it: a short
// chime (unless muted — the toggle lives in the start stepper) and, if the tab
// is in the background, a "● Ready" tab title until they come back to it.
// Fires on a boot this page watched land: starting → running, or — inside a
// watch window — hibernated → running, because on an agent node a boot shorter
// than a heartbeat never shows "starting" here at all. Mounted outside the
// status block so it survives the state switch.
export function ReadyChime({ state, name }: { state: string; name: string }) {
  const router = useRouter();
  const prev = useRef<string | null>(null);
  const pendingRestore = useRef<(() => void) | null>(null);
  const clickedAt = useRef<number | null>(null);
  const stoppedAt = useRef<number | null>(null);
  // Mirrors "either window above is open", flipped only on its edges so a
  // stream of clicks doesn't tear down and rebuild the poll interval.
  const [windowOpen, setWindowOpen] = useState(false);

  // Audio may only start inside a user gesture, so clicks/taps/keys on the page
  // unlock it (unlockChime is a no-op after the first that works). Every state
  // counts: Restart is clicked while the server is still running.
  useEffect(() => {
    const onGesture = (e: Event) => {
      unlockChime();
      if (e.type === "keydown") return;
      clickedAt.current = Date.now();
      setWindowOpen(true);
    };
    const events = ["pointerup", "touchend", "click", "keydown"] as const;
    events.forEach((e) => document.addEventListener(e, onGesture));
    return () => events.forEach((e) => document.removeEventListener(e, onGesture));
  }, []);

  useEffect(() => () => {
    // Leaving the page before looking at the tab again: the next page sets its
    // own title, so just drop the listener.
    if (pendingRestore.current) document.removeEventListener("visibilitychange", pendingRestore.current);
  }, []);

  useEffect(() => {
    const was = prev.current;
    prev.current = state;
    // The stop bridge opens when the server lands in hibernated from anything
    // else — from "stopping", or straight from "running" when the heartbeat
    // never showed the stop; a start or a new stop ends it.
    if (was !== null && was !== "hibernated" && state === "hibernated") {
      stoppedAt.current = Date.now();
      setWindowOpen(true);
    } else if (state !== "hibernated") {
      stoppedAt.current = null;
    }
    const watched = clickedAt.current !== null || stoppedAt.current !== null;
    if (!shouldChime(was, state) && !(was === "hibernated" && state === "running" && watched)) return;

    if (!isChimeMuted()) playChime();

    if (!document.hidden || pendingRestore.current) return;
    const original = document.title;
    document.title = `● Ready · ${name}`;
    const restore = () => {
      if (document.hidden) return;
      document.title = original;
      document.removeEventListener("visibilitychange", restore);
      pendingRestore.current = null;
    };
    pendingRestore.current = restore;
    document.addEventListener("visibilitychange", restore);
  }, [state, name]);

  const watching = state === "starting" || state === "stopping" || windowOpen;
  useEffect(() => {
    if (!watching) return;
    const t = setInterval(() => {
      const now = Date.now();
      if (clickedAt.current !== null && now - clickedAt.current > AFTER_CLICK_MS) clickedAt.current = null;
      if (stoppedAt.current !== null && now - stoppedAt.current > AFTER_STOP_MS) stoppedAt.current = null;
      if (clickedAt.current === null && stoppedAt.current === null) setWindowOpen(false);
      if (document.hidden) router.refresh();
    }, HIDDEN_POLL_MS);
    return () => clearInterval(t);
  }, [watching, router]);

  return null;
}
