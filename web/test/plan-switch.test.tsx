import { render, screen, fireEvent, act } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { PlanSwitch } from "@/components/PlanSwitch";
import { ConfirmProvider } from "@/components/ui";

vi.mock("@/app/actions", () => ({
  setServerPlanAction: vi.fn(async () => ({})),
}));
import * as actions from "@/app/actions";

function Wrapped(props: { id: string; plan: string; running: boolean }) {
  return (
    <ConfirmProvider>
      <PlanSwitch {...props} />
    </ConfirmProvider>
  );
}

beforeEach(() => {
  vi.clearAllMocks();
});

describe("PlanSwitch — metered/flat (regression: byte-identical toggle)", () => {
  it("metered plan renders a single 'Switch plan' button, no 'undefined'", () => {
    render(<Wrapped id="s1" plan="metered" running={false} />);
    expect(screen.getByRole("button", { name: /switch plan/i })).toBeInTheDocument();
    expect(screen.queryByText(/undefined/i)).toBeNull();
  });

  it("flat plan renders a single 'Switch plan' button, no 'undefined'", () => {
    render(<Wrapped id="s1" plan="flat" running={false} />);
    expect(screen.getByRole("button", { name: /switch plan/i })).toBeInTheDocument();
    expect(screen.queryByText(/undefined/i)).toBeNull();
  });

  it("metered plan: confirming the toggle calls setServerPlanAction with 'flat'", async () => {
    render(<Wrapped id="s1" plan="metered" running={false} />);
    fireEvent.click(screen.getByRole("button", { name: /switch plan/i }));
    // Two "Switch plan" buttons now exist: the original trigger (still in the
    // DOM behind the modal) and the confirm dialog's primary button — the
    // dialog's is the last one rendered.
    const confirmBtns = await screen.findAllByRole("button", { name: /switch plan/i });
    const confirmBtn = confirmBtns[confirmBtns.length - 1];
    await act(async () => {
      fireEvent.click(confirmBtn);
    });
    expect(actions.setServerPlanAction).toHaveBeenCalledWith("s1", "flat");
  });

  it("flat plan: confirming the toggle calls setServerPlanAction with 'metered'", async () => {
    render(<Wrapped id="s1" plan="flat" running={false} />);
    fireEvent.click(screen.getByRole("button", { name: /switch plan/i }));
    // Two "Switch plan" buttons now exist: the original trigger (still in the
    // DOM behind the modal) and the confirm dialog's primary button — the
    // dialog's is the last one rendered.
    const confirmBtns = await screen.findAllByRole("button", { name: /switch plan/i });
    const confirmBtn = confirmBtns[confirmBtns.length - 1];
    await act(async () => {
      fireEvent.click(confirmBtn);
    });
    expect(actions.setServerPlanAction).toHaveBeenCalledWith("s1", "metered");
  });

  it("metered plan: button disabled while running", () => {
    render(<Wrapped id="s1" plan="metered" running={true} />);
    expect(screen.getByRole("button", { name: /switch plan/i })).toBeDisabled();
  });
});

describe("PlanSwitch — free (bug fix: was 'Switch plan' toggling silently to flat, body read 'from undefined')", () => {
  it("renders BOTH upgrade targets, not a binary toggle, and never 'undefined'", () => {
    render(<Wrapped id="s1" plan="free" running={false} />);
    expect(screen.getByRole("button", { name: /switch to metered/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /switch to flat/i })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^switch plan$/i })).toBeNull();
    expect(screen.queryByText(/undefined/i)).toBeNull();
  });

  it("both upgrade buttons disabled while running", () => {
    render(<Wrapped id="s1" plan="free" running={true} />);
    expect(screen.getByRole("button", { name: /switch to metered/i })).toBeDisabled();
    expect(screen.getByRole("button", { name: /switch to flat/i })).toBeDisabled();
  });

  it("clicking 'Switch to Metered' and confirming calls setServerPlanAction with 'metered'", async () => {
    render(<Wrapped id="s1" plan="free" running={false} />);
    fireEvent.click(screen.getByRole("button", { name: /switch to metered/i }));
    // Confirm dialog body must name the real source plan (Free), never "undefined".
    expect(await screen.findByText(/from free to metered/i)).toBeInTheDocument();
    const confirmBtn = screen.getByRole("button", { name: /switch plan/i });
    await act(async () => {
      fireEvent.click(confirmBtn);
    });
    expect(actions.setServerPlanAction).toHaveBeenCalledWith("s1", "metered");
  });

  it("clicking 'Switch to Flat 24/7' and confirming calls setServerPlanAction with 'flat'", async () => {
    render(<Wrapped id="s1" plan="free" running={false} />);
    fireEvent.click(screen.getByRole("button", { name: /switch to flat/i }));
    expect(await screen.findByText(/from free to flat/i)).toBeInTheDocument();
    const confirmBtn = screen.getByRole("button", { name: /switch plan/i });
    await act(async () => {
      fireEvent.click(confirmBtn);
    });
    expect(actions.setServerPlanAction).toHaveBeenCalledWith("s1", "flat");
  });
});
