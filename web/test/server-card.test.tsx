import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { ServerCard } from "@/components/ServerCard";
import type { Server } from "@/lib/api";

const baseServer: Server = {
  id: "srv-1",
  accountId: "acc-1",
  hostname: "play.example.com",
  container: "mc_srv-1",
  addr: "127.0.0.1:25565",
  state: "running",
  plan: "metered",
  type: "PAPER",
  version: "1.21",
  ramMb: 2048,
  wakeOnJoin: true,
  bedrockCrossplay: false,
  moving: false,
  canMoveToNodeWithRoom: false,
  moveSizeMb: 0,
  nextRenameAt: "",
  previousNames: [],
  renameHoldUntil: "",
  renameNextIfNow: "",
  renaming: false,
  renameAvailable: false,
};

describe("ServerCard region display", () => {
  it("shows nodeLabel when present", () => {
    render(
      <ServerCard
        s={{ ...baseServer, nodeLabel: "North America (Canada)", region: "ca-east" }}
      />
    );
    expect(screen.getByText(/North America \(Canada\)/)).toBeInTheDocument();
  });

  it("falls back to region code when nodeLabel is absent", () => {
    render(
      <ServerCard
        s={{ ...baseServer, nodeLabel: undefined, region: "eu-west" }}
      />
    );
    expect(screen.getByText(/eu-west/)).toBeInTheDocument();
  });

  it("shows no extra segment when both region and nodeLabel are absent (legacy server)", () => {
    const { container } = render(
      <ServerCard
        s={{ ...baseServer, nodeLabel: undefined, region: undefined }}
      />
    );
    // The meta span must not contain a stray " · " beyond the two expected separators
    // (core · ram · plan — exactly 2 " · " occurrences)
    const spans = container.querySelectorAll("span");
    const metaText = Array.from(spans)
      .map((el) => el.textContent ?? "")
      .find((t) => t.includes("PAPER"));
    expect(metaText).toBeDefined();
    // Should be "PAPER 1.21 · 2048 MB · metered" — no extra " · "
    const bulletCount = (metaText!.match(/ · /g) ?? []).length;
    expect(bulletCount).toBe(2);
  });
});

describe("ServerCard plan display", () => {
  it("renders plan=\"free\" lowercase, same style as metered/flat (no separate capitalized treatment)", () => {
    const { container } = render(<ServerCard s={{ ...baseServer, plan: "free" }} />);
    const spans = container.querySelectorAll("span");
    const metaText = Array.from(spans)
      .map((el) => el.textContent ?? "")
      .find((t) => t.includes("PAPER"));
    expect(metaText).toBeDefined();
    expect(metaText).toContain("free");
    expect(metaText).not.toContain("Free");
  });
});
