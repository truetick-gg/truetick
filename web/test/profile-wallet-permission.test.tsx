import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import type { ComponentProps } from "react";

// Item 2 of the member-gate final fix wave: profile/page.tsx used to swallow
// EVERY getWallet() failure (403, a 408 timeout, a connection refusal during
// deploy) into the same `wallet: null`, and ProfileRail read that as "denied"
// — telling an OWNER who merely hit a five-second blip that they may not see
// their own refundable balance, inside their own delete-account dialog. Rule
// 5: never state a cause you have not established. balanceDenied must be true
// ONLY for a confirmed 403; any other failure must render an honest
// "couldn't load" state that says nothing about why.

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  changePasswordAction: vi.fn(async () => ({})),
  requestEmailChangeAction: vi.fn(async () => ({})),
}));

import { ProfileRail } from "@/components/profile/ProfileRail";
import { ConfirmProvider } from "@/components/ui";

function Wrapped(props: Partial<ComponentProps<typeof ProfileRail>>) {
  return (
    <ConfirmProvider>
      <ProfileRail
        email="owner@x.com"
        accountId="acc1"
        role="user"
        emailVerified={true}
        serverCount={2}
        balanceMicros={null}
        balanceDenied={false}
        discordLinked={false}
        discordDenied={false}
        discordInvite="https://discord.gg/x"
        botInvite="https://discord.gg/bot"
        referralCode=""
        referralInvitedCount={0}
        referralEarnedMicros={0}
        appTokens={[]}
        {...props}
      />
    </ConfirmProvider>
  );
}

function openBilling() {
  fireEvent.click(screen.getByText("Billing"));
}
function openDangerDialog() {
  fireEvent.click(screen.getByText("Danger"));
  fireEvent.click(screen.getByRole("button", { name: /delete account/i }));
}

describe("ProfileRail — wallet permission vs unknown-failure (final-fix item 2)", () => {
  it("BillingPane: a confirmed 403 says only the owner can see the balance", () => {
    render(<Wrapped balanceMicros={null} balanceDenied={true} />);
    openBilling();
    expect(screen.getByText(/only the account owner can see the balance/i)).toBeInTheDocument();
  });

  it("BillingPane: an unknown failure says the balance couldn't be loaded — no reason claimed", () => {
    render(<Wrapped balanceMicros={null} balanceDenied={false} />);
    openBilling();
    expect(screen.queryByText(/only the account owner/i)).toBeNull();
    expect(screen.getByText(/couldn.?t be loaded|unavailable/i)).toBeInTheDocument();
  });

  it("DangerPane: a confirmed 403 says only the owner can see the amount", () => {
    render(<Wrapped balanceMicros={null} balanceDenied={true} />);
    openDangerDialog();
    // Both the pane's own paragraph and the confirm dialog's consequence
    // list item carry the phrase — either surface proves the claim.
    expect(screen.getAllByText(/only the account owner can see the amount/i).length).toBeGreaterThan(0);
  });

  it("DangerPane: an unknown failure never claims a permission the owner may actually have", () => {
    render(<Wrapped balanceMicros={null} balanceDenied={false} />);
    openDangerDialog();
    expect(screen.queryAllByText(/only the account owner/i).length).toBe(0);
    expect(screen.getAllByText(/couldn.?t be loaded/i).length).toBeGreaterThan(0);
  });

  it("a real balance is shown regardless of balanceDenied", () => {
    render(<Wrapped balanceMicros={5_000_000} balanceDenied={false} />);
    openBilling();
    expect(screen.getByText("$5.00")).toBeInTheDocument();
  });
});
