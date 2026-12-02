import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { Console } from "@/components/Console";

// Hoist mocks so vi.mock factory can reference them by closure.
const runCommandAction = vi.hoisted(() => vi.fn(async () => ({ output: "ok" })));
const getServerLogsAction = vi.hoisted(() => vi.fn(async () => ({ lines: [] as string[], cursor: "", containerMissing: false })));
vi.mock("@/app/actions", () => ({ runCommandAction, getServerLogsAction }));

beforeEach(() => {
  runCommandAction.mockClear();
  getServerLogsAction.mockClear();
  // Restore safe default so autocomplete/history tests don't get errors from
  // the polling effect (which always fires, even in synchronous tests).
  getServerLogsAction.mockResolvedValue({ lines: [], cursor: "", containerMissing: false });
});

// Convenience: only works when running (placeholder "command")
function input() {
  return screen.getByPlaceholderText("command") as HTMLInputElement;
}

// --- Unified Console: output in all states, input gated on running ---

describe("Console (unified)", () => {
  it("shows output when the server is stopped (no running gate)", async () => {
    getServerLogsAction.mockResolvedValue({ lines: ["[Server] crashed: bad mod"], cursor: "c1", containerMissing: false });
    render(<Console id="s1" state="hibernated" />);
    await waitFor(() => expect(screen.getByText(/crashed: bad mod/)).toBeInTheDocument());
    // command input is disabled when not running
    expect(screen.getByLabelText(/Console command/i)).toBeDisabled();
  });

  it("renders the command input enabled when running", async () => {
    getServerLogsAction.mockResolvedValue({ lines: [], cursor: "", containerMissing: false });
    render(<Console id="s1" state="running" />);
    await waitFor(() => expect(screen.getByLabelText(/Console command/i)).not.toBeDisabled());
  });
});

// --- Autocomplete (all tests use state="running") ---

describe("Console autocomplete", () => {
  it("suggests matching commands while typing", async () => {
    render(<Console id="s1" state="running" />);
    await act(async () => {});
    fireEvent.change(input(), { target: { value: "ti" } });
    expect(screen.getByText("time set day")).toBeTruthy();
    expect(screen.getByText("time set night")).toBeTruthy();
  });

  it("shows no suggestions for blocked commands like stop", async () => {
    render(<Console id="s1" state="running" />);
    await act(async () => {});
    fireEvent.change(input(), { target: { value: "stop" } });
    expect(screen.queryByText(/^stop/)).toBeNull();
  });

  it("hides the dropdown on Escape", async () => {
    render(<Console id="s1" state="running" />);
    await act(async () => {});
    fireEvent.change(input(), { target: { value: "ti" } });
    expect(screen.getByText("time set day")).toBeTruthy();
    fireEvent.keyDown(input(), { key: "Escape" });
    expect(screen.queryByText("time set day")).toBeNull();
  });

  it("fills the input when a suggestion is clicked", async () => {
    render(<Console id="s1" state="running" />);
    await act(async () => {});
    fireEvent.change(input(), { target: { value: "ti" } });
    fireEvent.click(screen.getByText("time set day"));
    expect(input().value).toBe("time set day");
  });

  it("matches commands typed with a leading slash and inserts without it", async () => {
    render(<Console id="s1" state="running" />);
    await act(async () => {});
    fireEvent.change(input(), { target: { value: "/ti" } });
    fireEvent.click(screen.getByText("time set day"));
    expect(input().value).toBe("time set day");
  });

  it("Enter picks the highlighted suggestion instead of submitting", async () => {
    render(<Console id="s1" state="running" />);
    await act(async () => {});
    fireEvent.change(input(), { target: { value: "ti" } });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(input().value).toBe("time set day");
    expect(runCommandAction).not.toHaveBeenCalled();
    expect(screen.queryByText("> ti")).toBeNull();
  });

  it("ArrowDown then Enter picks the second suggestion", async () => {
    render(<Console id="s1" state="running" />);
    await act(async () => {});
    fireEvent.change(input(), { target: { value: "ti" } });
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(input().value).toBe("time set night");
    expect(runCommandAction).not.toHaveBeenCalled();
  });
});

// --- Command history ---

describe("Console command history", () => {
  it("recalls the previous command with ArrowUp when the dropdown is closed", async () => {
    render(<Console id="s1" state="running" />);
    const inp = screen.getByLabelText("Console command");
    fireEvent.change(inp, { target: { value: "list" } });
    fireEvent.submit(inp.closest("form")!);
    await screen.findByText(/>\s*list/);
    fireEvent.keyDown(inp, { key: "ArrowUp" });
    expect(inp).toHaveValue("list");
  });
});

// --- Notice wiring: consoleNotice() itself is unit-tested in console.test.ts,
// but that never proved Console.tsx actually renders what it returns. The
// final-review finding: swapping r.delivery for r.output, or deleting the
// lines.push(notice), compiles and keeps every other web test green — this
// is the only place a customer would see the regression.

describe("Console notice wiring", () => {
  it("shows the RCON notice line when the command reports delivery: rcon", async () => {
    runCommandAction.mockResolvedValueOnce({ output: "", delivery: "rcon" });
    render(<Console id="s1" state="running" />);
    const inp = screen.getByLabelText("Console command");
    fireEvent.change(inp, { target: { value: "lp info" } });
    await act(async () => {
      fireEvent.submit(inp.closest("form")!);
    });
    await screen.findByText(/Delivered over RCON/);
  });

  it("shows no notice line when the command reports delivery: console", async () => {
    runCommandAction.mockResolvedValueOnce({ output: "", delivery: "console" });
    render(<Console id="s1" state="running" />);
    const inp = screen.getByLabelText("Console command");
    fireEvent.change(inp, { target: { value: "lp info" } });
    await act(async () => {
      fireEvent.submit(inp.closest("form")!);
    });
    // Positive anchor first: wait on the RENDER (the echoed command line),
    // not just the mock having been called. Waiting on the mock alone would
    // let a render that never happened pass as "no notice" — the mock
    // resolving proves nothing about what, if anything, reached the screen.
    await screen.findByText(/>\s*lp info/);
    expect(screen.queryByText(/Delivered over RCON/)).toBeNull();
  });
});

// UI/UX audit 2026-09-23 (wave 2): the console jumped to the bottom on every
// new line, so nobody could read back while the server was logging. It now
// follows the tail only when the reader is already at the bottom, and offers a
// jump button when output arrives while they are scrolled up.
describe("Console scroll", () => {
  function metrics(pre: HTMLElement, scrollHeight: number, clientHeight: number) {
    Object.defineProperty(pre, "scrollHeight", { configurable: true, get: () => scrollHeight });
    Object.defineProperty(pre, "clientHeight", { configurable: true, get: () => clientHeight });
  }

  it("keeps the reader's place when scrolled up, and offers a jump to the new output", async () => {
    getServerLogsAction
      .mockResolvedValueOnce({ lines: ["line one"], cursor: "c1", containerMissing: false })
      .mockResolvedValue({ lines: ["line two"], cursor: "c2", containerMissing: false });
    const { container } = render(<Console id="s1" state="running" />);
    await waitFor(() => expect(screen.getByText(/line one/)).toBeInTheDocument());
    const pre = container.querySelector("pre") as HTMLElement;
    metrics(pre, 1000, 320);
    pre.scrollTop = 100;
    fireEvent.scroll(pre);
    await waitFor(() => expect(screen.getByText(/line two/)).toBeInTheDocument(), { timeout: 4500 });
    expect(pre.scrollTop).toBe(100);
    // The button is raised by an effect after "line two" renders — one render
    // later. getByRole raced it and lost on CI (runs 36204156657, 36206376695).
    const jump = await screen.findByRole("button", { name: /new output/i });
    fireEvent.click(jump);
    expect(pre.scrollTop).toBe(1000);
    expect(screen.queryByRole("button", { name: /new output/i })).toBeNull();
  }, 10000);

  it("Clear drops the jump button — there is nothing left to jump to", async () => {
    getServerLogsAction
      .mockResolvedValueOnce({ lines: ["line one"], cursor: "c1", containerMissing: false })
      .mockResolvedValueOnce({ lines: ["line two"], cursor: "c2", containerMissing: false })
      .mockResolvedValue({ lines: [], cursor: "c2", containerMissing: false });
    const { container } = render(<Console id="s1" state="running" />);
    await waitFor(() => expect(screen.getByText(/line one/)).toBeInTheDocument());
    const pre = container.querySelector("pre") as HTMLElement;
    metrics(pre, 1000, 320);
    pre.scrollTop = 100;
    fireEvent.scroll(pre);
    await waitFor(() => expect(screen.getByRole("button", { name: /new output/i })).toBeInTheDocument(), { timeout: 4500 });
    fireEvent.click(screen.getByRole("button", { name: /^clear$/i }));
    expect(screen.queryByRole("button", { name: /new output/i })).toBeNull();
  }, 10000);

  it("does not trim the lines under a reader who scrolled up", async () => {
    // At the 2000-line cap the front is trimmed; with the pixel offset unchanged
    // that slides newer lines under a reader who scrolled up.
    const full = Array.from({ length: 2000 }, (_, i) => `L${i}`);
    getServerLogsAction
      .mockResolvedValueOnce({ lines: full, cursor: "c1", containerMissing: false })
      .mockResolvedValue({ lines: ["fresh line"], cursor: "c2", containerMissing: false });
    const { container } = render(<Console id="s1" state="running" />);
    const pre = container.querySelector("pre") as HTMLElement;
    await waitFor(() => expect(pre.textContent).toMatch(/^L0\n/));
    metrics(pre, 40000, 320);
    pre.scrollTop = 100;
    fireEvent.scroll(pre);
    await waitFor(() => expect(pre.textContent).toMatch(/fresh line$/), { timeout: 4500 });
    expect(pre.textContent).toMatch(/^L0\n/);
  }, 10000);

  it("follows the tail while the reader is at the bottom", async () => {
    getServerLogsAction
      .mockResolvedValueOnce({ lines: ["line one"], cursor: "c1", containerMissing: false })
      .mockResolvedValue({ lines: ["line two"], cursor: "c2", containerMissing: false });
    const { container } = render(<Console id="s1" state="running" />);
    await waitFor(() => expect(screen.getByText(/line one/)).toBeInTheDocument());
    const pre = container.querySelector("pre") as HTMLElement;
    metrics(pre, 1000, 320);
    pre.scrollTop = 680;
    fireEvent.scroll(pre);
    await waitFor(() => expect(screen.getByText(/line two/)).toBeInTheDocument(), { timeout: 4500 });
    // waitFor, not a bare expect: the scroll happens in an effect that runs
    // after the commit that painted "line two".
    await waitFor(() => expect(pre.scrollTop).toBe(1000));
    expect(screen.queryByRole("button", { name: /new output/i })).toBeNull();
  }, 10000);
});
