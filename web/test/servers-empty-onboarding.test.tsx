import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { ServersEmptyOrList } from "@/components/dashboard/ServersEmptyOrList";

vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
// ServersEmptyOrList renders SwitchAccountButton, a client component that
// calls a server action; the real module is server-only.
const { switchAccountAction } = vi.hoisted(() => ({ switchAccountAction: vi.fn(async () => ({})) }));
vi.mock("@/app/actions", () => ({ switchAccountAction }));

// UI/UX wave 1 (B): a brand-new account's first screen used to open with
// billing rules. It now says how to get from here to playing, and names the
// wallet balance the account actually has — read from GetWallet by the page,
// never a hard-coded "$1 credit" (signupCreditMicros is config and can be 0).
describe("servers empty state — first-run path", () => {
  it("lists the three steps from nothing to playing", () => {
    render(<ServersEmptyOrList servers={[]} canCreate />);
    const steps = screen.getAllByRole("listitem").map((li) => li.textContent);
    expect(steps).toHaveLength(3);
    expect(steps[0]).toMatch(/^Create a server/);
    expect(steps[1]).toMatch(/^Press Start/);
    expect(steps[2]).toMatch(/^Join from Minecraft/);
  });

  it("names the real wallet balance when the page could read it", () => {
    render(<ServersEmptyOrList servers={[]} canCreate balance="$1.00" />);
    expect(screen.getByText("Wallet balance: $1.00")).toBeInTheDocument();
  });

  it("says nothing about the balance when it couldn't be read", () => {
    render(<ServersEmptyOrList servers={[]} canCreate />);
    expect(screen.queryByText(/Wallet balance/)).toBeNull();
  });

  it("shows no steps to someone who can't create a server", () => {
    render(<ServersEmptyOrList servers={[]} canCreate={false} balance="$1.00" />);
    expect(screen.queryAllByRole("listitem")).toHaveLength(0);
    expect(screen.queryByText(/Wallet balance/)).toBeNull();
  });
});

// Live QA 2026-09-24: the billing rules sat above the steps, so the first
// thing a new user read was billing, not how to get to playing.
describe("servers empty state — order", () => {
  it("puts the steps before the billing rules", () => {
    const { container } = render(<ServersEmptyOrList servers={[]} canCreate />);
    const html = container.innerHTML;
    expect(html.indexOf("empty-steps")).toBeGreaterThan(-1);
    expect(html.indexOf("empty-steps")).toBeLessThan(html.indexOf("GB-hour"));
  });
});

// cedarsmp, 2026-09-28: a member landing in their own empty account read it as
// "I got kicked". The empty state names the other accounts with a switch.
describe("servers empty state — other accounts", () => {
  it("names each other account with a Switch that calls the switcher's action", async () => {
    render(<ServersEmptyOrList servers={[]} canCreate otherAccounts={[{ accountId: "acc-cedar", name: "host@x.com" }]} />);
    expect(screen.getByText(/You also have access to/)).toBeTruthy();
    expect(screen.getByText("host@x.com")).toBeTruthy();
    screen.getByRole("button", { name: "Switch" }).click();
    await vi.waitFor(() => expect(switchAccountAction).toHaveBeenCalledWith("acc-cedar"));
  });

  it("says nothing about other accounts when there are none", () => {
    render(<ServersEmptyOrList servers={[]} canCreate otherAccounts={[]} />);
    expect(screen.queryByText(/You also have access to/)).toBeNull();
  });
});
