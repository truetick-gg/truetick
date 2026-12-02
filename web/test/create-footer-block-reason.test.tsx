import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { CreateFooter, type CreateFooterProps } from "@/components/createServer/CreateFooter";

const base: CreateFooterProps = {
  err: "", poolFull: false, waitlist: null, waitlistErr: "", waitlistRegionLabel: "", joining: false,
  onJoinWaitlist: () => {}, gateNotice: false, regionLabel: "North America", accountCap: 0, count: 0,
  atAccountCap: false, canCreate: false, pending: false, submitLabel: "Create server", busyLabel: "Creating…",
};

// UI/UX wave 1 (E): Classic's Create button used to be disabled with no
// reason on screen — derive() computed blockReason, but only Guided printed it.
describe("CreateFooter — why Create is disabled", () => {
  it("prints the block reason next to a disabled button", () => {
    render(<CreateFooter {...base} blockReason="Name your server first." />);
    expect(screen.getByText("Name your server first.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create server" })).toBeDisabled();
  });

  it("prints nothing when no reason is passed", () => {
    render(<CreateFooter {...base} canCreate />);
    expect(screen.queryByText(/first\.|pick another region/i)).toBeNull();
  });
});

// Live QA 2026-09-24: the reason line vanished as soon as a name was typed and
// the Create button jumped up a line under the cursor. Classic keeps the line.
describe("CreateFooter — reason line keeps its place", () => {
  it("renders an empty status line when Classic has no reason", () => {
    render(<CreateFooter {...base} canCreate blockReason="" />);
    expect(screen.getByRole("status")).toBeEmptyDOMElement();
  });
  it("renders no line at all when the caller doesn't use it (Guided)", () => {
    render(<CreateFooter {...base} canCreate />);
    expect(screen.queryByRole("status")).toBeNull();
  });
});
