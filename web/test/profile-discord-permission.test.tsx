import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import type { ComponentProps } from "react";

// Task 10 honesty defect (sibling of test/profile-wallet-permission.test.tsx):
// IntegrationsPane used to render whatever `discordLinked` boolean it was
// handed, including the fabricated `false` a denied GetDiscordLinkStatus call
// used to produce — which read as "Not linked" and offered a "Generate link
// code" button (createDiscordLinkCodeAction), an action that role's own API
// call would refuse too. discordLinked=null must never render "Not linked",
// and must not offer the link/unlink form — only an honest "why" line.

vi.mock("server-only", () => ({}));
vi.mock("@/app/actions", () => ({
  changePasswordAction: vi.fn(async () => ({})),
  requestEmailChangeAction: vi.fn(async () => ({})),
}));
// ConnectedApps (rendered inside the Integrations pane, ADR-0084) calls
// useRouter() unconditionally — this test never mounts a Next app router.
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

import { ProfileRail } from "@/components/profile/ProfileRail";
import { ConfirmProvider } from "@/components/ui";

function Wrapped(props: Partial<ComponentProps<typeof ProfileRail>>) {
  return (
    <ConfirmProvider>
      <ProfileRail
        email="limited@x.com"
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
        {...props}
      />
    </ConfirmProvider>
  );
}

function openIntegrations() {
  fireEvent.click(screen.getByText("Integrations"));
}

describe("ProfileRail — Discord linked vs unknown/denied (task 10)", () => {
  it("a confirmed denial explains why, never claims 'Not linked'", () => {
    render(<Wrapped discordLinked={null} discordDenied={true} />);
    openIntegrations();
    expect(screen.getByText(/only the account owner and members can manage/i)).toBeInTheDocument();
    expect(screen.queryByText(/^not linked$/i)).toBeNull();
    expect(screen.queryByText(/generate link code/i)).toBeNull();
  });

  it("an unknown failure says it couldn't load — no permission claim, no false 'not linked'", () => {
    render(<Wrapped discordLinked={null} discordDenied={false} />);
    openIntegrations();
    expect(screen.getByText(/couldn.?t be loaded/i)).toBeInTheDocument();
    expect(screen.queryByText(/only the account owner/i)).toBeNull();
    expect(screen.queryByText(/^not linked$/i)).toBeNull();
    expect(screen.queryByText(/generate link code/i)).toBeNull();
  });

  it("a real 'not linked' read still offers the link flow", () => {
    render(<Wrapped discordLinked={false} discordDenied={false} />);
    openIntegrations();
    expect(screen.getByText("Not linked")).toBeInTheDocument();
    expect(screen.getByText(/generate link code/i)).toBeInTheDocument();
  });

  it("a real 'linked' read still offers Unlink", () => {
    render(<Wrapped discordLinked={true} discordDenied={false} />);
    openIntegrations();
    expect(screen.getByText("Linked")).toBeInTheDocument();
    expect(screen.getByText(/unlink/i)).toBeInTheDocument();
  });
});
