import { render } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { ServerSpecLine } from "@/components/server/ServerSpecLine";

describe("ServerSpecLine", () => {
  it("states core, version, RAM, region and plan on one line", () => {
    const { container } = render(
      <ServerSpecLine serverType="PAPER" version="1.21.11" ramMb={14336} region="EU-2 (France)"
        planLabel="Flat 24/7" planSub="fixed monthly" />,
    );
    const text = container.querySelector(".srv-spec")!.textContent!;
    expect(text).toContain("PAPER 1.21.11");
    expect(text).toContain("14 GB");
    expect(text).toContain("EU-2 (France)");
    expect(text).toContain("Flat 24/7");
    expect(text).toContain("fixed monthly");
  });

  it("links into the settings section instead of restating what is editable there", () => {
    const { container } = render(
      <ServerSpecLine serverType="PAPER" version="1.21.11" ramMb={4096} region="NA"
        planLabel="Metered" planSub="pay per play" />,
    );
    const link = container.querySelector(".srv-spec a") as HTMLAnchorElement;
    expect(link.getAttribute("href")).toBe("#section-settings");
  });

  it("omits what it has no reading for instead of printing a placeholder", () => {
    const { container } = render(
      <ServerSpecLine serverType="PAPER" region="NA" planLabel="Metered" planSub="pay per play" />,
    );
    const text = container.querySelector(".srv-spec")!.textContent!;
    expect(text).not.toContain("undefined");
    // The removed Memory tile printed "? MB" for a missing ramMb, which reads
    // as a failed measurement rather than a field we never received.
    expect(text).not.toContain("?");
    expect(text).not.toContain("GB");
  });

  it("names the modpack only for a modpack server", () => {
    const { container, rerender } = render(
      <ServerSpecLine serverType="FABRIC" version="1.20.1" ramMb={8192} region="EU-1"
        planLabel="Metered" planSub="pay per play" />,
    );
    expect(container.querySelector(".srv-spec")!.textContent).not.toContain("@");
    rerender(
      <ServerSpecLine serverType="FABRIC" version="1.20.1" ramMb={8192} region="EU-1"
        planLabel="Metered" planSub="pay per play" modpack="create-above-and-beyond @ 1.4 (modrinth)" />,
    );
    expect(container.querySelector(".srv-spec")!.textContent).toContain("create-above-and-beyond @ 1.4 (modrinth)");
  });

  it("rounds RAM to one decimal the same way the removed tile's GB figures did", () => {
    const { container } = render(
      <ServerSpecLine serverType="PAPER" version="1.21.11" ramMb={10240} region="NA"
        planLabel="Metered" planSub="pay per play" />,
    );
    expect(container.querySelector(".srv-spec")!.textContent).toContain("10 GB");
  });
});
