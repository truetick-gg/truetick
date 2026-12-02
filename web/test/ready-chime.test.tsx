import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { act, fireEvent, render, screen } from "@testing-library/react";

vi.mock("@/lib/readyChime", async (orig) => ({
  ...(await orig<typeof import("@/lib/readyChime")>()),
  playChime: vi.fn(),
  unlockChime: vi.fn(),
}));

const refresh = vi.fn();
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh }) }));

import { playChime, setChimeMuted, shouldChime, unlockChime } from "@/lib/readyChime";
import { ReadyChime } from "../components/ReadyChime";
import { StartProgress } from "../components/StartProgress";

function setHidden(hidden: boolean) {
  Object.defineProperty(document, "hidden", { configurable: true, get: () => hidden });
}

// Drives a ReadyChime through the states the page's refreshes would deliver.
function watch(...states: string[]) {
  const r = render(<ReadyChime state={states[0]} name="srv" />);
  for (const s of states.slice(1)) r.rerender(<ReadyChime state={s} name="srv" />);
  return r;
}

beforeEach(() => {
  vi.mocked(playChime).mockClear();
  vi.mocked(unlockChime).mockClear();
  refresh.mockClear();
  localStorage.clear();
  setHidden(false);
  document.title = "srv — TrueTick";
});

afterEach(() => {
  setHidden(false);
  vi.useRealTimers();
});

test("shouldChime: only a watched starting → running", () => {
  expect(shouldChime(null, "running")).toBe(false);
  expect(shouldChime("starting", "running")).toBe(true);
  expect(shouldChime("running", "running")).toBe(false);
  expect(shouldChime("starting", "start_failed")).toBe(false);
  // Unwatched boots: the owner coming back to a tab that slept through them.
  expect(shouldChime("hibernated", "running")).toBe(false);
  expect(shouldChime("stopping", "running")).toBe(false);
  expect(shouldChime("start_failed", "running")).toBe(false);
});

test("opening the page of a server that is already up stays silent", () => {
  watch("running", "running");
  expect(playChime).not.toHaveBeenCalled();
});

test("starting → running chimes once", () => {
  watch("starting", "running", "running");
  expect(playChime).toHaveBeenCalledTimes(1);
});

test("a boot the page never saw does not chime when the owner comes back", () => {
  watch("stopping", "running");
  watch("hibernated", "running");
  expect(playChime).not.toHaveBeenCalled();
});

test("a failed start does not chime", () => {
  watch("starting", "start_failed");
  expect(playChime).not.toHaveBeenCalled();
});

test("muted: no sound", () => {
  setChimeMuted(true);
  watch("starting", "running");
  expect(playChime).not.toHaveBeenCalled();
});

test("background tab gets a Ready title until the owner comes back", () => {
  const r = watch("starting");
  setHidden(true);
  r.rerender(<ReadyChime state="running" name="srv" />);
  expect(document.title).toBe("● Ready · srv");

  act(() => {
    setHidden(false);
    document.dispatchEvent(new Event("visibilitychange"));
  });
  expect(document.title).toBe("srv — TrueTick");
});

test("visible tab keeps its title", () => {
  watch("starting", "running");
  expect(document.title).toBe("srv — TrueTick");
});

test("a hidden tab keeps refreshing while starting, and stops once up", () => {
  vi.useFakeTimers();
  setHidden(true);
  const r = watch("starting");
  act(() => void vi.advanceTimersByTime(8000));
  expect(refresh).toHaveBeenCalledTimes(2);

  r.rerender(<ReadyChime state="running" name="srv" />);
  refresh.mockClear();
  act(() => void vi.advanceTimersByTime(20_000));
  expect(refresh).not.toHaveBeenCalled();
});

test("a visible tab leaves refreshing to LivePoller", () => {
  vi.useFakeTimers();
  watch("starting");
  act(() => void vi.advanceTimersByTime(8000));
  expect(refresh).not.toHaveBeenCalled();
});

test("restart: keeps watching across the brief hibernated step, then gives up", () => {
  vi.useFakeTimers();
  setHidden(true);
  const r = watch("running", "stopping", "hibernated");
  act(() => void vi.advanceTimersByTime(12_000));
  expect(refresh).toHaveBeenCalledTimes(3);

  // A plain Stop: nothing follows, the watch ends after the grace window.
  act(() => void vi.advanceTimersByTime(40_000));
  refresh.mockClear();
  act(() => void vi.advanceTimersByTime(20_000));
  expect(refresh).not.toHaveBeenCalled();
  r.unmount();
});

test("a sleeping server's page is not polled while hidden", () => {
  vi.useFakeTimers();
  setHidden(true);
  watch("hibernated");
  act(() => void vi.advanceTimersByTime(20_000));
  expect(refresh).not.toHaveBeenCalled();
});

// Prod 2026-09-26: on an agent node the control plane hears "starting" only
// from the next heartbeat (≤10 s), so the refresh right after Start still
// reads "hibernated". A tab hidden then must keep watching anyway.
test("agent node: Start, hide the tab while the page still reads hibernated — chime and title", () => {
  vi.useFakeTimers();
  const r = watch("hibernated");
  fireEvent.click(document.body); // Start
  setHidden(true);
  act(() => void vi.advanceTimersByTime(12_000));
  expect(refresh).toHaveBeenCalledTimes(3);

  r.rerender(<ReadyChime state="starting" name="srv" />); // heartbeat landed
  act(() => void vi.advanceTimersByTime(120_000)); // boot, past the click window
  expect(refresh.mock.calls.length).toBeGreaterThan(30);
  r.rerender(<ReadyChime state="running" name="srv" />);
  expect(playChime).toHaveBeenCalledTimes(1);
  expect(document.title).toBe("● Ready · srv");
});

test("agent node, fast boot: the page never sees starting — still chimes after a click", () => {
  vi.useFakeTimers();
  const r = watch("hibernated");
  fireEvent.click(document.body); // Start
  setHidden(true);
  act(() => void vi.advanceTimersByTime(12_000));
  r.rerender(<ReadyChime state="running" name="srv" />); // boot shorter than a heartbeat
  expect(playChime).toHaveBeenCalledTimes(1);
  expect(document.title).toBe("● Ready · srv");
});

test("typing (keys) unlocks audio but opens no watch", () => {
  vi.useFakeTimers();
  watch("running");
  fireEvent.keyDown(document.body);
  expect(unlockChime).toHaveBeenCalled();
  setHidden(true);
  act(() => void vi.advanceTimersByTime(20_000));
  expect(refresh).not.toHaveBeenCalled();
});

test("a click opens a bounded watch: a hidden sleeping page stops polling after a minute", () => {
  vi.useFakeTimers();
  watch("hibernated");
  fireEvent.click(document.body);
  setHidden(true);
  act(() => void vi.advanceTimersByTime(64_000));
  refresh.mockClear();
  act(() => void vi.advanceTimersByTime(20_000));
  expect(refresh).not.toHaveBeenCalled();
});

test("restart where the heartbeat never showed stopping still bridges hibernated", () => {
  vi.useFakeTimers();
  setHidden(true);
  const r = watch("running", "hibernated");
  act(() => void vi.advanceTimersByTime(12_000));
  expect(refresh).toHaveBeenCalledTimes(3);
  r.rerender(<ReadyChime state="starting" name="srv" />);
  r.rerender(<ReadyChime state="running" name="srv" />);
  expect(playChime).toHaveBeenCalledTimes(1);
});

test("gestures unlock audio in every state — Restart is clicked on a running server", () => {
  watch("running");
  fireEvent.click(document.body);
  fireEvent.keyDown(document.body);
  fireEvent.touchEnd(document.body);
  expect(unlockChime).toHaveBeenCalledTimes(3);
});

test("stepper sound toggle persists the choice", () => {
  render(<StartProgress phase="starting" percent={0} startedAt={Date.now()} />);
  fireEvent.click(screen.getByRole("button", { name: "Sound on" }));
  expect(screen.getByRole("button", { name: "Sound off" })).toBeInTheDocument();
  expect(localStorage.getItem("truetick.readyChime.muted")).toBe("1");
});
