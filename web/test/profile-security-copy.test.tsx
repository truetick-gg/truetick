import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";

// ADR-0084 final review I4: an email change bumps the session epoch
// (ApplyEmailChange in internal/store/query.sql) — browser sessions only.
// Connected apps (tta_) and API keys survive it, so "signs out all devices"
// was false once app tokens existed.

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  changePasswordAction: vi.fn(async () => ({})),
  requestEmailChangeAction: vi.fn(async () => ({})),
}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

import { ProfileRail } from "@/components/profile/ProfileRail";
import { ConfirmProvider } from "@/components/ui";

function renderSecurity() {
  render(
    <ConfirmProvider>
      <ProfileRail
        email="me@x.com"
        accountId="acc1"
        role="user"
        emailVerified={true}
        serverCount={1}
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
      />
    </ConfirmProvider>,
  );
  fireEvent.click(screen.getByText("Security"));
}

describe("ProfileRail — Security copy (ADR-0084)", () => {
  it("never claims an email change signs out all devices", () => {
    renderSecurity();
    expect(screen.queryByText(/signs out all devices/i)).toBeNull();
  });

  it("says an email change signs out browser sessions and leaves connected apps signed in", () => {
    renderSecurity();
    const line = screen.getByText(/we email a confirmation link to the new address/i);
    expect(line.textContent).toMatch(/browser sessions/i);
    expect(line.textContent).toMatch(/connected apps/i);
  });
});
