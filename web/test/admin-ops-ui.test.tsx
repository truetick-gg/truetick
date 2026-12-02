import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

// Stub the server-action module the same way the rest of the admin-UI suite
// does (e.g. admin-search.test.tsx) so client-render tests don't drag in
// "server-only"-guarded modules via app/actions.ts's import chain.
vi.mock("@/app/actions", () => ({
  adminPowerAction: vi.fn(async () => ({})),
  adminResizeRamAction: vi.fn(async () => ({})),
  adminSetPlanAction: vi.fn(async () => ({})),
  adminSetVersionAction: vi.fn(async () => ({})),
  adminSetFrozenAction: vi.fn(async () => ({})),
}));

import { AdminOps } from "@/components/admin/AdminOps";
import { FreezeForm } from "@/components/admin/FreezeForm";
import { ConfirmProvider } from "@/components/ui";
import * as actions from "@/app/actions";
import type { AdminServer, Server } from "@/lib/api";

// Real ConfirmProvider (not a mocked useConfirm) — mirrors the established
// pattern in test/plan-switch.test.tsx: render inside the provider and drive
// the actual confirm dialog through fireEvent, rather than stubbing the
// confirm hook to auto-resolve true (which would skip verifying the dialog
// itself renders with the right tone/title/body).
function Wrapped({ server }: { server: AdminServer }) {
  return (
    <ConfirmProvider>
      <AdminOps server={server} />
    </ConfirmProvider>
  );
}

function makeServer(overrides: Partial<Server> & Pick<Server, "id" | "hostname">): Server {
  return {
    container: `c-${overrides.id}`,
    addr: "127.0.0.1:25565",
    state: "running",
    ...overrides,
  } as Server;
}

const runningServer: AdminServer = {
  server: makeServer({ id: "s1", hostname: "chaos", state: "running", ramMb: 8192, plan: "metered", type: "PAPER", version: "1.21.1" }),
  ownerEmail: "own@x.com",
  tps: 19.9,
  mspt: 12,
  players: 3,
  live: true,
};

const freeServer: AdminServer = {
  server: makeServer({ id: "s2", hostname: "free1", state: "sleeping", ramMb: 2048, plan: "free", type: "PAPER", version: "1.21.1" }),
  ownerEmail: "free@x.com",
  tps: 0,
  mspt: 0,
  players: 0,
  live: false,
};

describe("AdminOps", () => {
  beforeEach(() => vi.clearAllMocks());

  it("renders Power, Resize RAM, Plan, and Version sections", () => {
    render(<Wrapped server={runningServer} />);
    expect(screen.getByText("Power")).toBeInTheDocument();
    expect(screen.getByText("Resize RAM")).toBeInTheDocument();
    expect(screen.getByText("Plan")).toBeInTheDocument();
    expect(screen.getByText("Version")).toBeInTheDocument();
  });

  it("disables the Resize RAM Apply button for free-plan servers with an honest tooltip", () => {
    render(<Wrapped server={freeServer} />);
    const applyButtons = screen.getAllByRole("button", { name: "Apply" });
    // Section order in AdminOps is Power / Resize RAM / Plan / Version, so
    // the first "Apply" button belongs to Resize RAM.
    const resizeApply = applyButtons[0];
    expect(resizeApply).toBeDisabled();
    expect(resizeApply).toHaveAttribute("title", "free servers are fixed at 2048 MB");
  });

  it("stop: click opens a confirm dialog, confirming calls adminPowerAction('stop')", async () => {
    render(<Wrapped server={runningServer} />);
    fireEvent.click(screen.getByRole("button", { name: /^stop$/i }));
    expect(await screen.findByText("Stop server?")).toBeInTheDocument();
    const confirmBtn = screen.getByRole("button", { name: "Stop server" });
    await act(async () => {
      fireEvent.click(confirmBtn);
    });
    expect(actions.adminPowerAction).toHaveBeenCalledWith("s1", "stop");
  });

  it("renders the backend's honest error text verbatim on failure", async () => {
    (actions.adminPowerAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      error: "account is frozen — unfreeze first",
    });
    render(<Wrapped server={runningServer} />);
    fireEvent.click(screen.getByRole("button", { name: /^stop$/i }));
    const confirmBtn = await screen.findByRole("button", { name: "Stop server" });
    await act(async () => {
      fireEvent.click(confirmBtn);
    });
    expect(await screen.findByText("account is frozen — unfreeze first")).toBeInTheDocument();
  });
});

function WrappedFreeze(props: { accountId: string; frozen: boolean; frozenReason: string }) {
  return (
    <ConfirmProvider>
      <FreezeForm {...props} />
    </ConfirmProvider>
  );
}

describe("FreezeForm", () => {
  beforeEach(() => vi.clearAllMocks());

  it("blocks freezing with an empty reason (button stays disabled)", () => {
    render(<WrappedFreeze accountId="acc1" frozen={false} frozenReason="" />);
    const freezeBtn = screen.getByRole("button", { name: /freeze account/i });
    expect(freezeBtn).toBeDisabled();
    fireEvent.click(freezeBtn);
    expect(actions.adminSetFrozenAction).not.toHaveBeenCalled();

    fireEvent.change(screen.getByPlaceholderText(/reason/i), { target: { value: "chargeback" } });
    expect(screen.getByRole("button", { name: /freeze account/i })).not.toBeDisabled();
  });

  it("confirming freeze calls adminSetFrozenAction and shows the serversStopped line", async () => {
    (actions.adminSetFrozenAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ frozen: true, serversStopped: 2 });
    render(<WrappedFreeze accountId="acc1" frozen={false} frozenReason="" />);
    fireEvent.change(screen.getByPlaceholderText(/reason/i), { target: { value: "chargeback" } });
    fireEvent.click(screen.getByRole("button", { name: /freeze account/i }));
    const confirmBtns = await screen.findAllByRole("button", { name: /freeze account/i });
    await act(async () => {
      fireEvent.click(confirmBtns[confirmBtns.length - 1]);
    });
    expect(actions.adminSetFrozenAction).toHaveBeenCalledWith("acc1", true, "chargeback");
    expect(await screen.findByText(/2 servers stopped/i)).toBeInTheDocument();
  });

  // Finding 4 (final whole-branch review): a successful freeze calls
  // router.refresh() immediately, which re-fetches the account server-side
  // and flips the `frozen` prop to true on the very next render — before this
  // component's own re-render for `stopped` ever has a chance to paint the
  // unfrozen branch. Component state (here: `stopped`) survives that prop
  // flip because FreezeForm is a client component, so the stopped-count line
  // must still be visible after the parent re-renders with frozen=true.
  it("keeps the stopped-count visible after the frozen prop flips true (post router.refresh())", async () => {
    (actions.adminSetFrozenAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ frozen: true, serversStopped: 2 });
    const { rerender } = render(<WrappedFreeze accountId="acc1" frozen={false} frozenReason="" />);
    fireEvent.change(screen.getByPlaceholderText(/reason/i), { target: { value: "chargeback" } });
    fireEvent.click(screen.getByRole("button", { name: /freeze account/i }));
    const confirmBtns = await screen.findAllByRole("button", { name: /freeze account/i });
    await act(async () => {
      fireEvent.click(confirmBtns[confirmBtns.length - 1]);
    });
    expect(actions.adminSetFrozenAction).toHaveBeenCalledWith("acc1", true, "chargeback");
    rerender(<WrappedFreeze accountId="acc1" frozen={true} frozenReason="chargeback" />);
    expect(screen.getByText(/2 servers stopped/i)).toBeInTheDocument();
  });

  // Finding 5 (final whole-branch review): the "FROZEN — reason" text used to
  // be duplicated here AND on the account detail page. FreezeForm no longer
  // renders it (the page's header-adjacent badge is the single source now),
  // so the frozen branch here only shows the Unfreeze control.
  it("frozen=true shows an Unfreeze button that confirms, without duplicating the FROZEN badge", async () => {
    (actions.adminSetFrozenAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ frozen: false, serversStopped: 0 });
    render(<WrappedFreeze accountId="acc1" frozen={true} frozenReason="chargeback" />);
    expect(screen.queryByText(/FROZEN — chargeback/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /unfreeze/i }));
    const confirmBtns = await screen.findAllByRole("button", { name: /unfreeze/i });
    await act(async () => {
      fireEvent.click(confirmBtns[confirmBtns.length - 1]);
    });
    expect(actions.adminSetFrozenAction).toHaveBeenCalledWith("acc1", false, "");
  });

  it("surfaces a failed freeze's honest error text verbatim", async () => {
    (actions.adminSetFrozenAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ error: "reason is required when freezing" });
    render(<WrappedFreeze accountId="acc1" frozen={false} frozenReason="" />);
    fireEvent.change(screen.getByPlaceholderText(/reason/i), { target: { value: "x" } });
    fireEvent.click(screen.getByRole("button", { name: /freeze account/i }));
    const confirmBtns = await screen.findAllByRole("button", { name: /freeze account/i });
    await act(async () => {
      fireEvent.click(confirmBtns[confirmBtns.length - 1]);
    });
    expect(await screen.findByText("reason is required when freezing")).toBeInTheDocument();
  });
});
