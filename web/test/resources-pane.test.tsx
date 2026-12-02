import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({
  resizeServerAction: vi.fn(async () => ({})),
  getResizeQuoteAction: vi.fn(async () => ({
    quote: {
      ramMb: 8192, cpuCores: 1, hourlyMicros: 96000, dailyMicros: 800000,
      prorationMicros: 200000, fits: true, allowed: true,
      listHourlyMicros: 96000, listDailyMicros: 800000, listProrationMicros: 0, discountBps: 0,
    },
  })),
}));

import { ResourcesPane } from "@/components/server/ResourcesPane";
import { ConfirmProvider } from "@/components/ui";
import * as actions from "@/app/actions";

function Wrapped(props: { id: string; ramMb: number; plan: string; maxRamMb: number; state?: string }) {
  return (
    <ConfirmProvider>
      <ResourcesPane {...props} />
    </ConfirmProvider>
  );
}

async function pick8GB() {
  await act(async () => {
    fireEvent.change(screen.getByRole("combobox", { name: /ram/i }), { target: { value: "8192" } });
  });
}

describe("ResourcesPane", () => {
  beforeEach(() => vi.clearAllMocks());

  it("renders nothing for a free-plan server", () => {
    render(<Wrapped id="s1" ramMb={2048} plan="free" maxRamMb={16384} />);
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(screen.queryByRole("button", { name: /resize/i })).toBeNull();
  });

  it("shows quote-sourced flat pricing and the proration line after picking a size", async () => {
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} />);
    await pick8GB();
    expect(actions.getResizeQuoteAction).toHaveBeenCalledWith("s1", 8192);
    expect(await screen.findByText(/\$0\.80\/day/)).toBeInTheDocument();
    expect(screen.getByText(/Charged now for the rest of today: \$0\.20/)).toBeInTheDocument();
  });

  it("shows hourly pricing for metered servers", async () => {
    (actions.getResizeQuoteAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      quote: { ramMb: 8192, cpuCores: 1, hourlyMicros: 96000, dailyMicros: 800000, prorationMicros: 0, fits: true, allowed: true,
        listHourlyMicros: 96000, listDailyMicros: 800000, listProrationMicros: 0, discountBps: 0 },
    });
    render(<Wrapped id="s1" ramMb={4096} plan="metered" maxRamMb={16384} />);
    await pick8GB();
    expect(await screen.findByText(/\$0\.096\/hr while running/)).toBeInTheDocument();
  });

  it("disables Apply and explains when the node can't fit the size", async () => {
    (actions.getResizeQuoteAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      quote: { ramMb: 8192, cpuCores: 1, hourlyMicros: 96000, dailyMicros: 800000, prorationMicros: 0, fits: false, allowed: true,
        listHourlyMicros: 96000, listDailyMicros: 800000, listProrationMicros: 0, discountBps: 0 },
    });
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} />);
    await pick8GB();
    expect(await screen.findByText(/can't fit that size right now/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /resize/i })).toBeDisabled();
  });

  it("renders the backend's refusal reason verbatim when not allowed", async () => {
    (actions.getResizeQuoteAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      quote: { ramMb: 8192, cpuCores: 0, hourlyMicros: 96000, dailyMicros: 800000, prorationMicros: 0, fits: false, allowed: false, reason: "RAM limit for your account is 4096 MB — contact support to raise it",
        listHourlyMicros: 96000, listDailyMicros: 800000, listProrationMicros: 0, discountBps: 0 },
    });
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={32768} />);
    await pick8GB();
    expect(await screen.findByText("RAM limit for your account is 4096 MB — contact support to raise it")).toBeInTheDocument();
  });

  it("confirm flow calls resizeServerAction with the picked size", async () => {
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} />);
    await pick8GB();
    await screen.findByText(/\$0\.80\/day/);
    fireEvent.click(screen.getByRole("button", { name: /resize/i }));
    expect(await screen.findByText("Resize server?")).toBeInTheDocument();
    const confirmBtn = screen.getAllByRole("button", { name: "Resize" }).pop()!;
    await act(async () => { fireEvent.click(confirmBtn); });
    expect(actions.resizeServerAction).toHaveBeenCalledWith("s1", 8192, 200000);
  });

  it("renders an action error verbatim", async () => {
    (actions.resizeServerAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: "insufficient balance: this resize charges $0.20 for the rest of today — top up first",
    });
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} />);
    await pick8GB();
    await screen.findByText(/\$0\.80\/day/);
    fireEvent.click(screen.getByRole("button", { name: /resize/i }));
    const confirmBtn = (await screen.findAllByRole("button", { name: "Resize" })).pop()!;
    await act(async () => { fireEvent.click(confirmBtn); });
    expect(await screen.findByText(/insufficient balance/)).toBeInTheDocument();
  });

  it("re-fetches the quote for fresh numbers when apply refuses on a price change", async () => {
    (actions.resizeServerAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: "price changed: this resize now charges $0.40 for the rest of today — review and confirm again",
    });
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} />);
    await pick8GB();
    await screen.findByText(/\$0\.80\/day/);
    expect(actions.getResizeQuoteAction).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: /resize/i }));
    const confirmBtn = (await screen.findAllByRole("button", { name: "Resize" })).pop()!;
    await act(async () => { fireEvent.click(confirmBtn); });

    expect(await screen.findByText(/price changed: this resize now charges \$0\.40/)).toBeInTheDocument();
    // The stale price shown before apply must be re-fetched — the pane never
    // sits next to a verbatim honest error with numbers it no longer trusts.
    expect(actions.getResizeQuoteAction).toHaveBeenCalledTimes(2);
    expect(actions.getResizeQuoteAction).toHaveBeenLastCalledWith("s1", 8192);
  });

  it("clears a stale error after a successful retry", async () => {
    (actions.resizeServerAction as ReturnType<typeof vi.fn>)
      .mockResolvedValueOnce({
        error: "insufficient balance: this resize charges $0.20 for the rest of today — top up first",
      })
      .mockResolvedValueOnce({});
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} />);
    await pick8GB();
    await screen.findByText(/\$0\.80\/day/);

    fireEvent.click(screen.getByRole("button", { name: /resize/i }));
    let confirmBtn = (await screen.findAllByRole("button", { name: "Resize" })).pop()!;
    await act(async () => { fireEvent.click(confirmBtn); });
    expect(await screen.findByText(/insufficient balance/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /resize/i }));
    confirmBtn = (await screen.findAllByRole("button", { name: "Resize" })).pop()!;
    await act(async () => { fireEvent.click(confirmBtn); });
    expect(actions.resizeServerAction).toHaveBeenCalledTimes(2);
    expect(screen.queryByText(/insufficient balance/)).toBeNull();
  });

  it("captions a discounted quote with the list price", async () => {
    (actions.getResizeQuoteAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      quote: { ramMb: 8192, cpuCores: 1, hourlyMicros: 48000, dailyMicros: 400000, prorationMicros: 0,
        listHourlyMicros: 96000, listDailyMicros: 800000, listProrationMicros: 0, discountBps: 5000, fits: true, allowed: true },
    });
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} />);
    await pick8GB();
    expect(await screen.findByText(/Includes your 50% partner discount/)).toBeInTheDocument();
    expect(screen.getByText(/list \$0\.80\/day/)).toBeInTheDocument();
  });
});

// The quote line and the confirm dialog state what this resize will actually do
// (review 2026-09-22, srv-05 / perf-08). ResizeServerRam restarts only a running
// server (internal/api/resize.go); in any other state the new size is picked up
// on the next start. The CPU figure is the tier's own number: prod's 2 GB tier
// is 0.25 cores (docs/ops/fleet.md, model-B W4), which toFixed(1) printed as 0.3.
describe("ResourcesPane — says what the resize will do", () => {
  beforeEach(() => vi.clearAllMocks());

  async function openConfirm(state?: string) {
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} state={state} />);
    await pick8GB();
    await screen.findByText(/\$0\.80\/day/);
    fireEvent.click(screen.getByRole("button", { name: /resize/i }));
    await screen.findByText("Resize server?");
  }

  it("shows a fractional CPU tier exactly — 0.25 cores, not rounded up to 0.3", async () => {
    (actions.getResizeQuoteAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      quote: { ramMb: 2048, cpuCores: 0.25, hourlyMicros: 24000, dailyMicros: 200000, prorationMicros: 0, fits: true, allowed: true,
        listHourlyMicros: 24000, listDailyMicros: 200000, listProrationMicros: 0, discountBps: 0 },
    });
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} />);
    await act(async () => {
      fireEvent.change(screen.getByRole("combobox", { name: /ram/i }), { target: { value: "2048" } });
    });
    expect(await screen.findByText(/0\.25 CPU cores/)).toBeInTheDocument();
    expect(screen.queryByText(/0\.3 CPU cores/)).toBeNull();
  });

  it("keeps one decimal on a whole number of cores", async () => {
    render(<Wrapped id="s1" ramMb={4096} plan="flat" maxRamMb={16384} />);
    await pick8GB();
    expect(await screen.findByText(/1\.0 CPU cores/)).toBeInTheDocument();
  });

  it("tells the owner of a sleeping server that nothing restarts and the size applies on the next start", async () => {
    await openConfirm("hibernated");
    expect(screen.getByText("Applies on next start. Nothing restarts now.")).toBeInTheDocument();
    expect(screen.queryByText(/restarts now\. Players are disconnected/)).toBeNull();
  });

  it("warns the owner of a running server about the restart", async () => {
    await openConfirm("running");
    expect(screen.getByText(/The server restarts now\. Players are disconnected/)).toBeInTheDocument();
    expect(screen.queryByText(/Applies on next start/)).toBeNull();
  });

  // Without a state the pane cannot know; the under-warning ("nothing restarts"
  // while players get kicked) is the worse mistake, so it keeps the warning.
  it("keeps the restart warning when the state is not known", async () => {
    await openConfirm(undefined);
    expect(screen.getByText(/The server restarts now\. Players are disconnected/)).toBeInTheDocument();
  });

  // Mid-transition (2026-09-23 review of B08, M3). The page's state lags the
  // server by up to one refresh, and ResizeServerRam refuses a starting or
  // stopping server but restarts a running one (internal/api/resize.go): a
  // "starting" page is often a server that is already up. "Nothing restarts"
  // there is the under-warning, so these keep the restart line too.
  it.each(["starting", "stopping"])("keeps the restart warning for a %s server", async (state) => {
    await openConfirm(state);
    expect(screen.getByText(/The server restarts now\. Players are disconnected/)).toBeInTheDocument();
    expect(screen.queryByText(/Applies on next start/)).toBeNull();
  });
});
