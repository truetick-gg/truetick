import { render, screen, fireEvent, act } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { Schedules } from "@/components/server/Schedules";
import type { Schedule } from "@/lib/api";

const SCHED_RESTART: Schedule = {
  id: "s1", serverId: "srv1", kind: "restart", cronExpr: "0 4 * * *",
  command: "", enabled: true,
  nextRunAt: "2026-06-26T04:00:00Z", lastRunAt: "2026-06-25T04:00:00Z",
  lastStatus: "ok", lastError: "", createdAt: "2026-06-24T00:00:00Z",
};

const SCHED_COMMAND: Schedule = {
  id: "s2", serverId: "srv1", kind: "command", cronExpr: "0 */6 * * *",
  command: "say Hello", enabled: false,
  nextRunAt: "", lastRunAt: "",
  lastStatus: "", lastError: "", createdAt: "2026-06-24T01:00:00Z",
};

vi.mock("@/app/actions", () => ({
  listSchedulesAction: vi.fn(async () => ({ schedules: [SCHED_RESTART, SCHED_COMMAND] })),
  createScheduleAction: vi.fn(async () => ({ schedule: { ...SCHED_RESTART, id: "s3", cronExpr: "0 0 * * *", kind: "backup", command: "" } })),
  deleteScheduleAction: vi.fn(async () => ({ schedules: [SCHED_COMMAND] })),
  setScheduleEnabledAction: vi.fn(async () => ({ schedule: { ...SCHED_RESTART, enabled: false } })),
  runScheduleNowAction: vi.fn(async () => ({ schedule: { ...SCHED_RESTART, lastStatus: "ok", lastRunAt: "2026-06-25T10:00:00Z" } })),
}));

import * as actions from "@/app/actions";

// ConfirmProvider must wrap the component for useConfirm to work
import { ConfirmProvider } from "@/components/ui";

function Wrapped(props: { id: string }) {
  return (
    <ConfirmProvider>
      <Schedules id={props.id} />
    </ConfirmProvider>
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  (actions.listSchedulesAction as ReturnType<typeof vi.fn>).mockResolvedValue({ schedules: [SCHED_RESTART, SCHED_COMMAND] });
});

describe("Schedules", () => {
  it("renders existing schedules after mount load", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    // Restart schedule row: kind + cron
    expect(screen.getAllByText(/restart/i).length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText(/0 4 \* \* \*/i).length).toBeGreaterThanOrEqual(1);

    // Command schedule row: kind + cron + command
    expect(screen.getAllByText(/command/i).length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText(/0 \*\/6 \* \* \*/i).length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText(/say Hello/i)).toBeTruthy();
  });

  it("shows 'Never run' for a schedule with empty lastStatus", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" />);
    });
    // SCHED_COMMAND has lastStatus: ""
    const neverRuns = screen.getAllByText(/never run/i);
    expect(neverRuns.length).toBeGreaterThanOrEqual(1);
  });

  it("shows 'command' input only when kind is 'command'", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    // Initially kind=restart (default), command input should NOT be visible
    const commandInput = screen.queryByPlaceholderText(/say server restarting/i);
    expect(commandInput).toBeNull();

    // Change the kind select to "command"
    const kindSelect = screen.getByRole("combobox", { name: /kind/i });
    await act(async () => {
      fireEvent.change(kindSelect, { target: { value: "command" } });
    });

    // Now command input should appear
    expect(screen.getByPlaceholderText(/say server restarting/i)).toBeTruthy();
  });

  it("calls createScheduleAction when the form is submitted", async () => {
    (actions.createScheduleAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      schedule: { ...SCHED_RESTART, id: "s3", kind: "backup", cronExpr: "0 0 * * *", command: "" },
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    // Select backup kind
    const kindSelect = screen.getByRole("combobox", { name: /kind/i });
    fireEvent.change(kindSelect, { target: { value: "backup" } });

    // Fill in cron
    const cronInput = screen.getByPlaceholderText(/0 4 \* \* \*/i);
    fireEvent.change(cronInput, { target: { value: "0 0 * * *" } });

    // Submit
    const addBtn = screen.getByRole("button", { name: /add schedule/i });
    await act(async () => {
      fireEvent.click(addBtn);
    });

    expect(actions.createScheduleAction).toHaveBeenCalledWith("srv1", "backup", "0 0 * * *", "");
  });

  it("calls createScheduleAction with command when kind is 'command'", async () => {
    (actions.createScheduleAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      schedule: { ...SCHED_COMMAND, id: "s4", cronExpr: "*/30 * * * *", command: "say Hi" },
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    // Select command kind
    const kindSelect = screen.getByRole("combobox", { name: /kind/i });
    await act(async () => {
      fireEvent.change(kindSelect, { target: { value: "command" } });
    });

    // Fill cron
    const cronInput = screen.getByPlaceholderText(/0 4 \* \* \*/i);
    fireEvent.change(cronInput, { target: { value: "*/30 * * * *" } });

    // Fill command
    const cmdInput = screen.getByPlaceholderText(/say server restarting/i);
    fireEvent.change(cmdInput, { target: { value: "say Hi" } });

    // Submit
    const addBtn = screen.getByRole("button", { name: /add schedule/i });
    await act(async () => {
      fireEvent.click(addBtn);
    });

    expect(actions.createScheduleAction).toHaveBeenCalledWith("srv1", "command", "*/30 * * * *", "say Hi");
  });

  it("calls setScheduleEnabledAction when toggling a schedule", async () => {
    (actions.setScheduleEnabledAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      schedule: { ...SCHED_RESTART, enabled: false },
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    // Find the toggle for SCHED_RESTART (enabled=true → switch to false)
    const toggleBtn = screen.getByRole("switch", { name: /restart/i });
    await act(async () => {
      fireEvent.click(toggleBtn);
    });

    expect(actions.setScheduleEnabledAction).toHaveBeenCalledWith("srv1", "s1", false);
  });

  it("calls runScheduleNowAction when 'Run now' is clicked", async () => {
    (actions.runScheduleNowAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      schedule: { ...SCHED_RESTART, lastStatus: "ok" },
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    // "Run now" button for SCHED_RESTART
    const runBtn = screen.getAllByRole("button", { name: /run now/i })[0];
    await act(async () => {
      fireEvent.click(runBtn);
    });

    expect(actions.runScheduleNowAction).toHaveBeenCalledWith("srv1", "s1");
  });

  it("shows Empty state when there are no schedules", async () => {
    (actions.listSchedulesAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ schedules: [] });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    expect(screen.getByText(/no schedules/i)).toBeTruthy();
  });
});
