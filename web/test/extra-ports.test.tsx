import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import { ExtraPorts } from "@/components/server/ExtraPorts";

vi.mock("@/app/actions", () => ({
  addServerPortAction: vi.fn(async () => ({})),
  removeServerPortAction: vi.fn(async () => ({})),
}));

const voicePort = { slot: 0, proto: "udp", containerPort: 24454, hostPort: 27600, label: "Voice" };

describe("ExtraPorts", () => {
  it("offers the form on metered and states that traffic cannot wake the server", () => {
    render(<ExtraPorts id="s1" plan="metered" state="hibernated" hostname="x.truetick.gg" ports={[]} />);
    expect(screen.getByRole("button", { name: /add port/i })).toBeTruthy();
    expect(screen.getByText(/can't wake a sleeping server/i)).toBeTruthy();
  });

  it("marks a port closed while a metered server sleeps", () => {
    render(<ExtraPorts id="s1" plan="metered" state="hibernated" hostname="x.truetick.gg" ports={[voicePort]} />);
    expect(screen.getByText(/closed · server asleep/i)).toBeTruthy();
  });

  it("reports server state, not a binding claim, while the server runs", () => {
    render(<ExtraPorts id="s1" plan="metered" state="running" hostname="x.truetick.gg" ports={[voicePort]} />);
    expect(screen.getByText(/^server running$/i)).toBeTruthy();
  });

  it("marks a port closed without claiming sleep in other states", () => {
    render(<ExtraPorts id="s1" plan="metered" state="start_failed" hostname="x.truetick.gg" ports={[voicePort]} />);
    expect(screen.getByText(/closed · server isn't running/i)).toBeTruthy();
  });

  it("marks a port closed (not asleep) while a flat server is stopped by its owner", () => {
    render(<ExtraPorts id="s1" plan="flat" state="hibernated" hostname="x.truetick.gg" ports={[voicePort]} />);
    expect(screen.getByText(/closed · server stopped/i)).toBeTruthy();
  });

  it("hides the Geyser preset on metered and keeps it on flat", () => {
    const { unmount } = render(
      <ExtraPorts id="s1" plan="metered" state="running" hostname="x.truetick.gg" ports={[]} />,
    );
    expect(screen.queryByRole("button", { name: /^geyser$/i })).toBeNull();
    unmount();

    render(<ExtraPorts id="s1" plan="flat" state="running" hostname="x.truetick.gg" ports={[]} />);
    expect(screen.getByRole("button", { name: /^geyser$/i })).toBeTruthy();
  });

  it("shows derived host port + proto for flat servers", () => {
    render(
      <ExtraPorts id="s1" plan="flat" state="running" hostname="x.truetick.gg"
        ports={[{ slot: 0, proto: "udp", containerPort: 19132, hostPort: 27601, label: "Geyser" }]} />,
    );
    expect(screen.getByText(/27601/)).toBeTruthy();
    expect(screen.getByText(/udp/i)).toBeTruthy();
  });

  it("blocks the free plan with a paid-plan explainer", () => {
    render(<ExtraPorts id="s1" plan="free" state="hibernated" hostname="x.truetick.gg" ports={[]} />);
    expect(screen.getByText(/paid plan/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /add port/i })).toBeNull();
  });

  it("shows the in-plugin port and the auto-wire note for the voice port", () => {
    render(
      <ExtraPorts id="s1" plan="flat" state="running" hostname="s1.truetick.gg"
        ports={[{ slot: 0, proto: "udp", containerPort: 24454, hostPort: 27700, label: "Voice" }]} />,
    );
    expect(screen.getByText(/in-plugin port 24454/)).toBeTruthy();
    expect(screen.getByText(/we set this in Simple Voice Chat's config on the next start/i)).toBeTruthy();
  });

  it("shows the in-plugin port for a non-voice row without claiming we wire it", () => {
    render(
      <ExtraPorts id="s1" plan="flat" state="running" hostname="s1.truetick.gg"
        ports={[{ slot: 0, proto: "tcp", containerPort: 8100, hostPort: 28200, label: "Web-map" }]} />,
    );
    expect(screen.getByText(/in-plugin port 8100/)).toBeTruthy();
    expect(screen.queryByText(/wired into Simple Voice Chat's config/i)).toBeNull();
  });

  it("does not claim the auto-wire for a tcp/24454 row (backend requires udp)", () => {
    render(
      <ExtraPorts id="s1" plan="flat" state="running" hostname="s1.truetick.gg"
        ports={[{ slot: 0, proto: "tcp", containerPort: 24454, hostPort: 27701, label: "Voice" }]} />,
    );
    expect(screen.getByText(/in-plugin port 24454/)).toBeTruthy();
    expect(screen.queryByText(/wired into Simple Voice Chat's config/i)).toBeNull();
  });
});
