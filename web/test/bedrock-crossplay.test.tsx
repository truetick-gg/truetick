import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import { BedrockCrossplay } from "@/components/server/BedrockCrossplay";
import { ServerBar } from "@/components/server/ServerBar";

vi.mock("@/app/actions", () => ({
  setBedrockCrossplayAction: vi.fn(async () => ({})),
  // ServerBar (rendered below) now transitively pulls in MoveToRoomButton,
  // which imports moveToNodeWithRoomAction — without this the mock object
  // would be missing it and a future test here that sets moveOffer would
  // fail with a cryptic "not a function" instead of a real assertion
  // (task 6 fix round 1, Minor).
  moveToNodeWithRoomAction: vi.fn(),
}));

// ServerBar also mounts ReadyChime, which refreshes through the app router.
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

describe("BedrockCrossplay", () => {
  it("renders enable CTA on flat when disabled", () => {
    render(
      <BedrockCrossplay
        serverId="s1"
        plan="flat"
        enabled={false}
        bedrockHost="x.truetick.gg"
        bedrockPort={null}
        pendingRestart={false}
      />,
    );
    expect(screen.getByRole("button", { name: /enable bedrock crossplay/i })).toBeTruthy();
    expect(screen.getByText(/let friends on phones and consoles join via bedrock/i)).toBeTruthy();
  });

  it("renders Bedrock address + disable when enabled", () => {
    render(
      <BedrockCrossplay
        serverId="s1"
        plan="flat"
        enabled={true}
        bedrockHost="x.truetick.gg"
        bedrockPort={27601}
        pendingRestart={true}
      />,
    );
    expect(screen.getByText(/x\.truetick\.gg:27601/)).toBeTruthy();
    expect(screen.getByRole("button", { name: /disable/i })).toBeTruthy();
    expect(screen.getByText(/restart to apply/i)).toBeTruthy();
  });

  it("renders honest upsell on metered", () => {
    render(
      <BedrockCrossplay
        serverId="s1"
        plan="metered"
        enabled={false}
        bedrockHost="x.truetick.gg"
        bedrockPort={null}
        pendingRestart={false}
      />,
    );
    expect(screen.getByText(/can.t wake a sleeping server/i)).toBeTruthy();
    expect(screen.getByRole("link", { name: /switch/i })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /enable bedrock crossplay/i })).toBeNull();
  });
});

// The address lines moved from ConnectBar into ServerBar (ADR-0072), which now
// owns both the Java line and the Bedrock one. The component is gone; the
// guarantee this block exists for — a second, UDP-port line appears if and only
// if crossplay is on, and its copy target carries that port — follows it here
// rather than being deleted with the file it used to point at.
describe("ServerBar Bedrock address line", () => {
  const base = {
    id: "s1",
    displayName: "x", hostname: "x.truetick.gg", state: "running", baked: true,
    serverType: "PAPER", transitional: false, costLine: "",
    controls: null, overflow: null,
  };

  it("shows only the Java address line when Bedrock crossplay is disabled", () => {
    const { container } = render(
      <ServerBar {...base} bedrockEnabled={false} bedrockPort={null} />,
    );
    expect(container.querySelectorAll(".sb-addr")).toHaveLength(1);
    expect(container.textContent).toContain("x.truetick.gg:25565");
    expect(screen.queryByText(/bedrock/i)).toBeNull();
  });

  it("shows a second Bedrock host:port line when crossplay is enabled", () => {
    const { container } = render(
      <ServerBar {...base} bedrockEnabled={true} bedrockPort={27601} />,
    );
    expect(container.querySelectorAll(".sb-addr")).toHaveLength(2);
    expect(screen.getByText(/bedrock/i)).toBeTruthy();
    expect(container.textContent).toContain("x.truetick.gg:27601");
    expect(screen.getByRole("button", { name: /copy x\.truetick\.gg:27601/i })).toBeTruthy();
  });
});
