import { render } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { StatusChip } from "@/components/ui/StatusChip";

describe("StatusChip", () => {
  it("renders start_failed as Failed to start", () => {
    const { container } = render(<StatusChip state="start_failed" />);
    expect(container.textContent).toContain("Failed to start");
  });
  it("flags a hibernated server that has a start error", () => {
    const { container } = render(<StatusChip state="hibernated" startError="boom" />);
    expect(container.textContent).toContain("last start failed");
  });
  it("plain hibernated is just Sleeping", () => {
    const { container } = render(<StatusChip state="hibernated" />);
    expect(container.textContent).toContain("Sleeping");
    expect(container.textContent).not.toContain("last start failed");
  });

  // task-15, live QA 2026-08-15: baked_at is generic (set on ANY server's
  // first successful start), so a fresh VELOCITY proxy reads hibernated+
  // !baked exactly like a fresh game server — without a type check it
  // inherited "Preparing world…", a promise about a process a proxy (no
  // world, no world tick) doesn't have.
  it("a proxy is never told its world is being prepared", () => {
    const { queryByText, getByText } = render(
      <StatusChip state="hibernated" baked={false} serverType="VELOCITY" />
    );
    expect(queryByText(/Preparing world/i)).toBeNull();
    expect(getByText(/Sleeping/i)).toBeInTheDocument();
  });

  it("a proxy with a failed first boot still surfaces the failure honestly, not as world-prep", () => {
    const { queryByText, getByText } = render(
      <StatusChip state="hibernated" baked={false} startError="boom" serverType="VELOCITY" />
    );
    expect(queryByText(/Preparing world/i)).toBeNull();
    expect(getByText(/last start failed/i)).toBeInTheDocument();
  });

  it("case-insensitive serverType still counts as a proxy (isProxyType contract)", () => {
    const { queryByText } = render(
      <StatusChip state="hibernated" baked={false} serverType="velocity" />
    );
    expect(queryByText(/Preparing world/i)).toBeNull();
  });
});
