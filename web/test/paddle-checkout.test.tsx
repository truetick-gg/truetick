import { describe, it, expect, vi, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

const open = vi.fn();
vi.mock("@paddle/paddle-js", () => ({
  initializePaddle: vi.fn().mockResolvedValue({ Checkout: { open } }),
}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
const createCheckoutAction = vi.fn();
vi.mock("@/app/actions", () => ({
  createCheckoutAction: (usd: number) => createCheckoutAction(usd),
}));

afterEach(() => { vi.unstubAllEnvs(); open.mockClear(); createCheckoutAction.mockReset(); });

function stubPaddleEnv() {
  vi.stubEnv("NEXT_PUBLIC_PADDLE_CLIENT_TOKEN", "tok");
}

describe("PaddleCheckout", () => {
  it("preset chip prefills the amount input; submit opens overlay with transactionId", async () => {
    stubPaddleEnv();
    createCheckoutAction.mockResolvedValue({ transactionId: "txn_50" });
    const { PaddleCheckout } = await import("@/components/PaddleCheckout");
    render(<PaddleCheckout email="a@x.com" />);
    fireEvent.click(await screen.findByRole("button", { name: "$50" }));
    const submit = screen.getByRole("button", { name: "Add $50" });
    await waitFor(() => expect((submit as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(submit);
    await waitFor(() => expect(open).toHaveBeenCalledTimes(1));
    expect(createCheckoutAction).toHaveBeenCalledWith(50);
    expect(open).toHaveBeenCalledWith(expect.objectContaining({ transactionId: "txn_50" }));
  });

  it("typed custom amount flows through to the action", async () => {
    stubPaddleEnv();
    createCheckoutAction.mockResolvedValue({ transactionId: "txn_37" });
    const { PaddleCheckout } = await import("@/components/PaddleCheckout");
    render(<PaddleCheckout email="a@x.com" />);
    const input = await screen.findByLabelText(/amount/i);
    fireEvent.change(input, { target: { value: "37" } });
    const submit = screen.getByRole("button", { name: "Add $37" });
    await waitFor(() => expect((submit as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(submit);
    await waitFor(() => expect(createCheckoutAction).toHaveBeenCalledWith(37));
  });

  it.each([["4"], ["101"], ["10.5"], [""]])("invalid amount %s disables submit and never calls the action", async (val) => {
    stubPaddleEnv();
    const { PaddleCheckout } = await import("@/components/PaddleCheckout");
    render(<PaddleCheckout email="a@x.com" />);
    const input = await screen.findByLabelText(/amount/i);
    fireEvent.change(input, { target: { value: val } });
    const submit = screen.getByRole("button", { name: /add/i });
    await waitFor(() => expect((submit as HTMLButtonElement).disabled).toBe(true));
    expect(createCheckoutAction).not.toHaveBeenCalled();
  });

  it("shows the action's error inline and does not open the overlay", async () => {
    stubPaddleEnv();
    createCheckoutAction.mockResolvedValue({ error: "Could not start checkout." });
    const { PaddleCheckout } = await import("@/components/PaddleCheckout");
    render(<PaddleCheckout email="a@x.com" />);
    const input = await screen.findByLabelText(/amount/i);
    fireEvent.change(input, { target: { value: "10" } });
    const submit = screen.getByRole("button", { name: "Add $10" });
    await waitFor(() => expect((submit as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(submit);
    expect(await screen.findByRole("alert")).toHaveTextContent(/could not start/i);
    expect(open).not.toHaveBeenCalled();
  });

  it("valid prefillUsd auto-opens the overlay exactly once (ref-guarded)", async () => {
    stubPaddleEnv();
    createCheckoutAction.mockResolvedValue({ transactionId: "txn_20" });
    const { PaddleCheckout } = await import("@/components/PaddleCheckout");
    const { rerender } = render(<PaddleCheckout email="a@x.com" prefillUsd={20} />);
    await waitFor(() => expect(open).toHaveBeenCalledTimes(1));
    expect(createCheckoutAction).toHaveBeenCalledWith(20);
    rerender(<PaddleCheckout email="a@x.com" prefillUsd={20} />);
    await waitFor(() => expect((screen.getByRole("button", { name: /add/i }) as HTMLButtonElement).disabled).toBe(false));
    expect(open).toHaveBeenCalledTimes(1);
  });

  it("out-of-bounds prefillUsd does not auto-open", async () => {
    stubPaddleEnv();
    const { PaddleCheckout } = await import("@/components/PaddleCheckout");
    render(<PaddleCheckout email="a@x.com" prefillUsd={101} />);
    await waitFor(() => expect((screen.getByRole("button", { name: /add/i }) as HTMLButtonElement).disabled).toBe(false));
    expect(createCheckoutAction).not.toHaveBeenCalled();
    expect(open).not.toHaveBeenCalled();
  });

  it("shows a payments-unavailable message when Paddle fails to init", async () => {
    const { initializePaddle } = await import("@paddle/paddle-js");
    vi.mocked(initializePaddle).mockRejectedValueOnce(new Error("blocked"));
    stubPaddleEnv();
    const { PaddleCheckout } = await import("@/components/PaddleCheckout");
    render(<PaddleCheckout email="a@x.com" />);
    expect(await screen.findByText(/payments unavailable/i)).toBeInTheDocument();
  });

  it("shows the honest amount-bounds copy (honesty-invariant regression)", async () => {
    stubPaddleEnv();
    const { PaddleCheckout } = await import("@/components/PaddleCheckout");
    render(<PaddleCheckout email="a@x.com" />);
    expect(await screen.findByText(/\$5–\$100, whole dollars/)).toBeInTheDocument();
  });
});
