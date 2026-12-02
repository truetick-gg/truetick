import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

const approve = vi.fn(async (_code: string): Promise<{ error?: string }> => ({}));
vi.mock("@/app/actions", () => ({ approveDeviceCodeAction: (code: string) => approve(code) }));

import { CliAuthPanel } from "@/components/CliAuthPanel";

// The device-authorization form used to float on the body grid, alone on an
// otherwise empty page. It now sits on a .section-card like every other panel
// section — both the form and the "authorized" confirmation that replaces it.
describe("CliAuthPanel — on a card", () => {
  it("renders the form inside a .section-card when the code came in the URL", () => {
    render(<CliAuthPanel code="ABCD-1234" />);
    const code = screen.getByText("ABCD-1234");
    expect(code.closest("section.section-card.block")).not.toBeNull();
    expect(screen.getByRole("button", { name: /authorize this device/i }).closest(".section-card")).not.toBeNull();
  });

  it("renders the manual-code form inside a .section-card too", () => {
    render(<CliAuthPanel />);
    expect(screen.getByLabelText(/authorization code/i).closest("section.section-card")).not.toBeNull();
  });

  it("keeps the success state on a card as well", async () => {
    render(<CliAuthPanel code="ABCD-1234" />);
    fireEvent.click(screen.getByRole("button", { name: /authorize this device/i }));
    await waitFor(() => expect(screen.getByText(/device authorized/i)).toBeTruthy());
    expect(screen.getByText(/device authorized/i).closest("section.section-card")).not.toBeNull();
  });
});
