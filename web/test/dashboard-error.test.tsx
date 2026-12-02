import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, act, cleanup } from "@testing-library/react";
import type { ComponentType } from "react";

// pnl-03: the only error boundary was the root app/error.tsx — no navbar, and
// its "Try again" was Next's reset(), which re-renders the SAME RSC payload
// that just failed. A control-plane blip on a LivePoller refresh therefore
// replaced the whole panel with a dead end (LivePoller lives inside the page,
// so nothing refreshed it back), and the copy promised "Your server and your
// data are not affected", which a failed page render cannot know.
//
// app/dashboard/error.tsx sits INSIDE app/dashboard/layout.tsx (the navbar and
// support widget stay), retries with router.refresh() + reset(), and retries
// on its own with backoff while online.

const router = { refresh: vi.fn() };
vi.mock("next/navigation", () => ({ useRouter: () => router }));
const sentry = vi.hoisted(() => ({ captureException: vi.fn() }));
vi.mock("@sentry/nextjs", () => sentry);

type BoundaryProps = { error: Error & { digest?: string }; reset: () => void };

// Fresh modules per test: the auto-retry schedule is module state on purpose
// (it has to survive the fallback's remount), so each test starts clean.
async function loadDashboardError(): Promise<ComponentType<BoundaryProps>> {
  return (await import("@/app/dashboard/error")).default;
}
async function loadRootError(): Promise<ComponentType<BoundaryProps>> {
  return (await import("@/app/error")).default;
}
const serverError = (digest: string) => Object.assign(new Error("An error occurred in the Server Components render."), { digest });

let online = true;
beforeEach(() => {
  vi.resetModules();
  vi.clearAllMocks();
  vi.useFakeTimers();
  online = true;
  Object.defineProperty(window.navigator, "onLine", { configurable: true, get: () => online });
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

describe("dashboard error boundary", () => {
  it("Try again refreshes the route AND resets the boundary (reset alone replays the failed payload)", async () => {
    const DashboardError = await loadDashboardError();
    const reset = vi.fn();
    render(<DashboardError error={serverError("123")} reset={reset} />);
    fireEvent.click(screen.getByRole("button", { name: /try again/i }));
    expect(router.refresh).toHaveBeenCalledTimes(1);
    expect(reset).toHaveBeenCalledTimes(1);
  });

  // The boundary cannot know what failed or what it touched: it also catches
  // an action that threw inside a transition (Console's command, a form),
  // where the page HAD loaded. So no "data not affected", and no "couldn't load".
  it("makes no claim it cannot know (no 'data not affected', no 'couldn't load')", async () => {
    const DashboardError = await loadDashboardError();
    const { container } = render(<DashboardError error={serverError("123")} reset={vi.fn()} />);
    expect(container.textContent).not.toMatch(/not affected|unaffected|data is safe|nothing (was )?(changed|lost)/i);
    expect(container.textContent).not.toMatch(/(couldn.t|failed to|did not|didn.t) load/i);
    expect(screen.getByRole("heading")).toBeInTheDocument();
    expect(container.textContent).toContain("123"); // the error id support can look up
  });

  it("names the session-check failure and says the user is still signed in", async () => {
    const DashboardError = await loadDashboardError();
    const { SESSION_CHECK_UNAVAILABLE } = await import("@/lib/session-check");
    const { container } = render(<DashboardError error={serverError(SESSION_CHECK_UNAVAILABLE)} reset={vi.fn()} />);
    expect(screen.getByRole("heading")).toHaveTextContent(/verify your session/i);
    expect(container.textContent).toMatch(/haven.t been signed out/i);
    expect(container.textContent).not.toContain(SESSION_CHECK_UNAVAILABLE); // not an error id to quote
  });

  // Server errors carry a digest and instrumentation.ts (onRequestError)
  // already reported them; only a client-side error is new information here.
  it("reports a client-side error to Sentry", async () => {
    const DashboardError = await loadDashboardError();
    const err = new Error("client render bug");
    render(<DashboardError error={err} reset={vi.fn()} />);
    expect(sentry.captureException).toHaveBeenCalledWith(err);
  });

  it("does not re-report a server error (it has a digest)", async () => {
    const DashboardError = await loadDashboardError();
    render(<DashboardError error={serverError("123")} reset={vi.fn()} />);
    expect(sentry.captureException).not.toHaveBeenCalled();
  });

  it("retries on its own after the first delay, and says so while it waits", async () => {
    const DashboardError = await loadDashboardError();
    const { AUTO_RETRY_DELAYS_MS } = await import("@/lib/useErrorRetry");
    const reset = vi.fn();
    const { container } = render(<DashboardError error={serverError("123")} reset={reset} />);
    expect(container.textContent).toMatch(/reloading this page automatically/i);
    act(() => { vi.advanceTimersByTime(AUTO_RETRY_DELAYS_MS[0] - 1); });
    expect(router.refresh).not.toHaveBeenCalled();
    act(() => { vi.advanceTimersByTime(1); });
    expect(router.refresh).toHaveBeenCalledTimes(1);
    expect(reset).toHaveBeenCalledTimes(1);
  });

  // The fallback also catches a mutation that threw inside a transition (Stop,
  // Restore, a console command). An automatic retry only reloads the page, so
  // the line must say that, not read as if the failed operation is retried —
  // least of all beside "we stopped here instead of guessing".
  it("says the page is what reloads, not that the failed operation is retried", async () => {
    const DashboardError = await loadDashboardError();
    const { SESSION_CHECK_UNAVAILABLE } = await import("@/lib/session-check");
    const { container } = render(<DashboardError error={serverError(SESSION_CHECK_UNAVAILABLE)} reset={vi.fn()} />);
    expect(container.textContent).toMatch(/reloading this page automatically/i);
    expect(container.textContent).not.toMatch(/trying again|try again when/i);
  });

  // A retry that fails again REMOUNTS the fallback; the schedule must carry
  // on to the next, longer delay instead of restarting at the first one.
  it("backs off across the remount a failed retry causes", async () => {
    const DashboardError = await loadDashboardError();
    const { AUTO_RETRY_DELAYS_MS } = await import("@/lib/useErrorRetry");
    const first = render(<DashboardError error={serverError("1")} reset={vi.fn()} />);
    act(() => { vi.advanceTimersByTime(AUTO_RETRY_DELAYS_MS[0]); });
    expect(router.refresh).toHaveBeenCalledTimes(1);
    first.unmount();
    render(<DashboardError error={serverError("2")} reset={vi.fn()} />); // the page threw again
    act(() => { vi.advanceTimersByTime(AUTO_RETRY_DELAYS_MS[0]); });
    expect(router.refresh).toHaveBeenCalledTimes(1);
    act(() => { vi.advanceTimersByTime(AUTO_RETRY_DELAYS_MS[1] - AUTO_RETRY_DELAYS_MS[0]); });
    expect(router.refresh).toHaveBeenCalledTimes(2);
  });

  it("stops retrying on its own after the last delay; the button still works", async () => {
    const DashboardError = await loadDashboardError();
    const { AUTO_RETRY_DELAYS_MS } = await import("@/lib/useErrorRetry");
    for (const delay of AUTO_RETRY_DELAYS_MS) {
      const r = render(<DashboardError error={serverError("x")} reset={vi.fn()} />);
      act(() => { vi.advanceTimersByTime(delay); });
      r.unmount();
    }
    expect(router.refresh).toHaveBeenCalledTimes(AUTO_RETRY_DELAYS_MS.length);
    const { container } = render(<DashboardError error={serverError("x")} reset={vi.fn()} />);
    act(() => { vi.advanceTimersByTime(10 * AUTO_RETRY_DELAYS_MS[AUTO_RETRY_DELAYS_MS.length - 1]); });
    expect(router.refresh).toHaveBeenCalledTimes(AUTO_RETRY_DELAYS_MS.length);
    expect(container.textContent).not.toMatch(/reloading this page automatically/i);
    fireEvent.click(screen.getByRole("button", { name: /try again/i }));
    expect(router.refresh).toHaveBeenCalledTimes(AUTO_RETRY_DELAYS_MS.length + 1);
  });

  // A series is one incident. Once the page renders again (the fallback
  // unmounts and none follows), the next failure is a new incident: it starts
  // at the first, shortest delay — not where the last series stopped, and not
  // "done" with no automatic retry at all.
  it("a recovery ends the series: a blip right after it retries from the first delay again", async () => {
    const DashboardError = await loadDashboardError();
    const { AUTO_RETRY_DELAYS_MS, SERIES_END_MS } = await import("@/lib/useErrorRetry");
    const first = render(<DashboardError error={serverError("1")} reset={vi.fn()} />);
    act(() => { vi.advanceTimersByTime(AUTO_RETRY_DELAYS_MS[0]); });
    expect(router.refresh).toHaveBeenCalledTimes(1);
    first.unmount(); // that retry worked: the page rendered, the fallback is gone
    act(() => { vi.advanceTimersByTime(SERIES_END_MS); });
    render(<DashboardError error={serverError("2")} reset={vi.fn()} />); // a new blip, well inside 2 minutes
    act(() => { vi.advanceTimersByTime(AUTO_RETRY_DELAYS_MS[0]); });
    expect(router.refresh).toHaveBeenCalledTimes(2);
  });

  it("a recovery after a used-up series brings the automatic retries back", async () => {
    const DashboardError = await loadDashboardError();
    const { AUTO_RETRY_DELAYS_MS, SERIES_END_MS } = await import("@/lib/useErrorRetry");
    for (const delay of AUTO_RETRY_DELAYS_MS) {
      const r = render(<DashboardError error={serverError("x")} reset={vi.fn()} />);
      act(() => { vi.advanceTimersByTime(delay); });
      r.unmount();
    }
    act(() => { vi.advanceTimersByTime(SERIES_END_MS); }); // the last automatic retry worked
    render(<DashboardError error={serverError("y")} reset={vi.fn()} />);
    act(() => { vi.advanceTimersByTime(AUTO_RETRY_DELAYS_MS[0]); });
    expect(router.refresh).toHaveBeenCalledTimes(AUTO_RETRY_DELAYS_MS.length + 1);
  });

  // A persistent client-side bug fails every retry the same way, and each
  // failure remounts the fallback: one report per incident, not one per remount.
  it("reports a client-side error to Sentry once per series, and again after a recovery", async () => {
    const DashboardError = await loadDashboardError();
    const { AUTO_RETRY_DELAYS_MS, SERIES_END_MS } = await import("@/lib/useErrorRetry");
    const first = render(<DashboardError error={new Error("client render bug")} reset={vi.fn()} />);
    act(() => { vi.advanceTimersByTime(AUTO_RETRY_DELAYS_MS[0]); });
    first.unmount();
    const second = render(<DashboardError error={new Error("client render bug")} reset={vi.fn()} />); // the retry failed the same way
    expect(sentry.captureException).toHaveBeenCalledTimes(1);
    second.unmount();
    act(() => { vi.advanceTimersByTime(SERIES_END_MS); });
    render(<DashboardError error={new Error("a later bug")} reset={vi.fn()} />);
    expect(sentry.captureException).toHaveBeenCalledTimes(2);
  });

  it("does not retry while offline, says so, and retries when the connection comes back", async () => {
    const DashboardError = await loadDashboardError();
    const { AUTO_RETRY_DELAYS_MS } = await import("@/lib/useErrorRetry");
    online = false;
    const { container } = render(<DashboardError error={serverError("123")} reset={vi.fn()} />);
    act(() => { window.dispatchEvent(new Event("offline")); });
    expect(container.textContent).toMatch(/offline/i);
    expect(container.textContent).toMatch(/reload this page when your connection is back/i);
    act(() => { vi.advanceTimersByTime(AUTO_RETRY_DELAYS_MS[0] * 5); });
    expect(router.refresh).not.toHaveBeenCalled();
    online = true;
    act(() => { window.dispatchEvent(new Event("online")); });
    expect(router.refresh).toHaveBeenCalledTimes(1);
  });
});

describe("root error boundary", () => {
  it("Try again refreshes the route AND resets the boundary", async () => {
    const RootError = await loadRootError();
    const reset = vi.fn();
    render(<RootError error={serverError("9")} reset={reset} />);
    fireEvent.click(screen.getByRole("button", { name: /try again/i }));
    expect(router.refresh).toHaveBeenCalledTimes(1);
    expect(reset).toHaveBeenCalledTimes(1);
  });

  it("no longer promises the server and data are unaffected", async () => {
    const RootError = await loadRootError();
    const { container } = render(<RootError error={serverError("9")} reset={vi.fn()} />);
    expect(container.textContent).not.toMatch(/not affected|unaffected/i);
  });

  // Same reason as the dashboard boundary: a form whose action threw (sign-in,
  // sign-up) lands here too, on a page that had loaded.
  it("does not claim the page couldn't load", async () => {
    const RootError = await loadRootError();
    const { container } = render(<RootError error={serverError("9")} reset={vi.fn()} />);
    expect(container.textContent).not.toMatch(/(couldn.t|failed to|did not|didn.t) load/i);
  });

  it("reports a client-side error to Sentry, not a server one", async () => {
    const RootError = await loadRootError();
    const err = new Error("client render bug");
    render(<RootError error={err} reset={vi.fn()} />);
    expect(sentry.captureException).toHaveBeenCalledWith(err);
    sentry.captureException.mockClear();
    cleanup();
    render(<RootError error={serverError("9")} reset={vi.fn()} />);
    expect(sentry.captureException).not.toHaveBeenCalled();
  });

  it("reports a client-side error once, not again on the remount a failed Try again causes", async () => {
    const RootError = await loadRootError();
    const first = render(<RootError error={new Error("client render bug")} reset={vi.fn()} />);
    first.unmount();
    render(<RootError error={new Error("client render bug")} reset={vi.fn()} />);
    expect(sentry.captureException).toHaveBeenCalledTimes(1);
  });
});
