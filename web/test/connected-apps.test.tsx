import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

const refresh = vi.fn();
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh }) }));
vi.mock("@/app/actions", () => ({ revokeAppTokenAction: vi.fn() }));

import { ConnectedApps } from "@/components/profile/ConnectedApps";
import { ConfirmProvider } from "@/components/ui";
import { revokeAppTokenAction } from "@/app/actions";

function Wrapped(props: React.ComponentProps<typeof ConnectedApps>) {
  return (
    <ConfirmProvider>
      <ConnectedApps {...props} />
    </ConfirmProvider>
  );
}

const tokens = [
  { id: "t1", clientId: "dev-demo", clientName: "Demo Launcher", prefix: "tta_ab", scopes: ["servers:list"], createdAtUnix: "1751328000", lastUsedAtUnix: "1751587200" },
  { id: "t2", clientId: "dev-cli2", clientName: "Second App", prefix: "tta_cd", scopes: ["servers:list"], createdAtUnix: "1751328000", lastUsedAtUnix: "0" },
];

describe("ConnectedApps (ADR-0084, Profile -> Integrations)", () => {
  it("null -> honest 'couldn't be loaded' state, never a fabricated empty list", () => {
    render(<Wrapped tokens={null} />);
    expect(screen.getByText(/couldn.t be loaded right now/i)).toBeInTheDocument();
  });

  it("empty array -> honest empty state", () => {
    render(<Wrapped tokens={[]} />);
    expect(screen.getByText(/no apps are signed in to your account/i)).toBeInTheDocument();
  });

  it("renders one row per token with name, signed-in date and last-used", () => {
    render(<Wrapped tokens={tokens} />);
    expect(screen.getByText("Demo Launcher")).toBeInTheDocument();
    expect(screen.getByText("Second App")).toBeInTheDocument();
    expect(screen.getAllByText(/never used/i).length).toBe(1);
  });

  // Fix round 1 item 8: "0" is the unpopulated sentinel, never a real
  // timestamp — showing "Signed in 1970-01-01" would be an invented number.
  it("hides the 'Signed in' clause when createdAtUnix is \"0\"", () => {
    render(<Wrapped tokens={[{ id: "t3", clientId: "dev-x", clientName: "No Signed-in Date", prefix: "tta_x", scopes: [], createdAtUnix: "0", lastUsedAtUnix: "0" }]} />);
    expect(screen.queryByText(/signed in/i)).toBeNull();
    expect(screen.getByText(/never used/i)).toBeInTheDocument();
  });

  it("Revoke calls revokeAppTokenAction(id) after confirming, then refreshes", async () => {
    (revokeAppTokenAction as ReturnType<typeof vi.fn>).mockResolvedValue({});
    render(<Wrapped tokens={tokens} />);
    fireEvent.click(screen.getAllByRole("button", { name: /revoke/i })[0]);
    // Confirm dialog appears; find its own confirm button and click it.
    const confirmBtn = await screen.findByRole("button", { name: /^revoke$/i });
    fireEvent.click(confirmBtn);
    await waitFor(() => expect(revokeAppTokenAction).toHaveBeenCalledWith("t1"));
    await waitFor(() => expect(refresh).toHaveBeenCalled());
  });
});
