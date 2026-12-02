import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

vi.mock("@/app/actions", () => ({
  setSpendCapAction: vi.fn(async () => ({})),
}));

import SpendCapCard from "@/components/dashboard/SpendCapCard";
import { setSpendCapAction } from "@/app/actions";

describe("SpendCapCard", () => {
  beforeEach(() => vi.clearAllMocks());

  it("renders off with no cap configured, amount picker hidden", () => {
    render(<SpendCapCard capMicros={0} monthSpendMicros={0} />);
    const toggle = screen.getByRole("switch", { name: /cap my monthly metered spend/i });
    expect(toggle).toHaveAttribute("aria-checked", "false");
    expect(screen.queryByLabelText(/cap at/i)).toBeNull();
    expect(screen.getByText(/applies to metered servers/i)).toBeTruthy();
  });

  it("renders on with the configured preset amount selected", () => {
    render(<SpendCapCard capMicros={20_000_000} monthSpendMicros={4_000_000} />);
    const toggle = screen.getByRole("switch", { name: /cap my monthly metered spend/i });
    expect(toggle).toHaveAttribute("aria-checked", "true");
    const select = screen.getByLabelText(/cap at/i) as HTMLSelectElement;
    expect(select.value).toBe("20");
    expect(screen.getByText("$4.00 of $20.00 spent this month")).toBeTruthy();
  });

  it("toggling on saves with the default amount", async () => {
    render(<SpendCapCard capMicros={0} monthSpendMicros={0} />);
    fireEvent.click(screen.getByRole("switch", { name: /cap my monthly metered spend/i }));
    await waitFor(() => {
      expect(setSpendCapAction).toHaveBeenCalledWith({ enabled: true, capUsd: 20 });
    });
  });

  it("toggling off saves with enabled:false", async () => {
    render(<SpendCapCard capMicros={20_000_000} monthSpendMicros={4_000_000} />);
    fireEvent.click(screen.getByRole("switch", { name: /cap my monthly metered spend/i }));
    await waitFor(() => {
      expect(setSpendCapAction).toHaveBeenCalledWith({ enabled: false, capUsd: 20 });
    });
  });

  it("picking a different preset amount saves that amount", async () => {
    render(<SpendCapCard capMicros={20_000_000} monthSpendMicros={4_000_000} />);
    fireEvent.change(screen.getByLabelText(/cap at/i), { target: { value: "50" } });
    await waitFor(() => {
      expect(setSpendCapAction).toHaveBeenCalledWith({ enabled: true, capUsd: 50 });
    });
  });

  it("picking Custom reveals a free-form amount input and does not save until it loses focus", async () => {
    render(<SpendCapCard capMicros={20_000_000} monthSpendMicros={4_000_000} />);
    fireEvent.change(screen.getByLabelText(/cap at/i), { target: { value: "custom" } });
    const customInput = screen.getByLabelText(/custom amount/i) as HTMLInputElement;
    expect(customInput).toBeTruthy();
    expect(setSpendCapAction).not.toHaveBeenCalled();
    fireEvent.change(customInput, { target: { value: "137" } });
    fireEvent.blur(customInput);
    await waitFor(() => {
      expect(setSpendCapAction).toHaveBeenCalledWith({ enabled: true, capUsd: 137 });
    });
  });

  it("rejects a custom amount above $1000 client-side without calling the action", async () => {
    render(<SpendCapCard capMicros={20_000_000} monthSpendMicros={4_000_000} />);
    fireEvent.change(screen.getByLabelText(/cap at/i), { target: { value: "custom" } });
    const customInput = screen.getByLabelText(/custom amount/i) as HTMLInputElement;
    fireEvent.change(customInput, { target: { value: "5000" } });
    fireEvent.blur(customInput);
    await waitFor(() => {
      expect(screen.getByText(/between \$1 and \$1000/i)).toBeTruthy();
    });
    expect(setSpendCapAction).not.toHaveBeenCalled();
  });

  it("shows the honest cap-reached banner when month spend has hit the cap", () => {
    render(<SpendCapCard capMicros={20_000_000} monthSpendMicros={20_000_000} />);
    expect(screen.getByText(/cap reached/i)).toBeTruthy();
    expect(screen.getByText(/sleep until the 1st/i)).toBeTruthy();
  });

  it("does not show the cap-reached banner below the cap", () => {
    render(<SpendCapCard capMicros={20_000_000} monthSpendMicros={19_990_000} />);
    expect(screen.queryByText(/cap reached/i)).toBeNull();
  });

  it("does not show the cap-reached banner when the cap is disabled, even with heavy spend", () => {
    render(<SpendCapCard capMicros={0} monthSpendMicros={50_000_000} />);
    expect(screen.queryByText(/cap reached/i)).toBeNull();
  });
});
