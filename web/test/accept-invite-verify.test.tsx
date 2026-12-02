import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

vi.mock("next/navigation", () => ({ useRouter: () => ({ push: vi.fn(), refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({
  acceptInviteAction: vi.fn(async () => ({ error: "verify your email before accepting an invite" })),
  resendVerificationAction: vi.fn(async () => ({ ok: true })),
}));

import { AcceptInvite } from "@/components/AcceptInvite";

// Review I2: a brand-new signup arriving via the invite is unverified, and the
// API refuses the accept. The raw lowercase API text used to be the whole
// answer; it now says what to do and offers the resend right there.
describe("AcceptInvite — unverified email", () => {
  it("explains the verify step and offers a resend", async () => {
    render(<AcceptInvite token="tok" />);
    fireEvent.click(screen.getByRole("button", { name: "Accept invite" }));
    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent("Verify your email first, then open this invite link again."),
    );
    expect(screen.getByRole("button", { name: /resend/i })).toBeInTheDocument();
  });
});
