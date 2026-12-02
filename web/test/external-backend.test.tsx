import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { ExternalBackend } from "@/components/dashboard/ExternalBackend";

vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({ setExternalBackendAction: async () => ({}) }));

describe("ExternalBackend", () => {
  it("enabled: shows the public dial address and the honest public-exposure note", () => {
    render(
      <ExternalBackend
        serverId="eb"
        plan="flat"
        engine="PAPER"
        enabled
        address="203.0.113.9:33000"
        modpackManaged={false}
      />,
    );
    expect(screen.getByText(/203\.0\.113\.9:33000/)).toBeTruthy();
    // honesty: the copy must state the port is public + the secret is the gate.
    expect(screen.getByText(/public/i)).toBeTruthy();
    expect(screen.getByText(/secret/i)).toBeTruthy();
  });

  it("enabled + address unknown: shows the pending explainer, never a blank copy control", () => {
    const { container } = render(
      <ExternalBackend serverId="eb" plan="flat" engine="PAPER" enabled address="" modpackManaged={false} />,
    );
    expect(screen.getByText(/Dial address pending/i)).toBeTruthy();
    // No copy control at all for an empty address — CopyChip renders
    // <button class="chip-copy">; assert it's simply absent rather than
    // asserting on its (empty) text, which would pass vacuously.
    expect(container.querySelector(".chip-copy")).toBeNull();
  });

  it("non-paper: control is disabled with a reason, not hidden silently", () => {
    render(
      <ExternalBackend serverId="eb" plan="flat" engine="VANILLA" enabled={false} address="" modpackManaged={false} />,
    );
    expect(screen.getByText(/Paper/i)).toBeTruthy();
    expect(screen.queryByText(/33000/)).toBeNull();
  });

  it("modpack-managed: control is disabled with the Paper/Purpur reason even on a Paper engine", () => {
    render(
      <ExternalBackend serverId="eb" plan="flat" engine="PAPER" enabled={false} address="" modpackManaged />,
    );
    expect(screen.getByText(/Paper/i)).toBeTruthy();
    expect(screen.queryByText(/33000/)).toBeNull();
    expect(screen.queryByRole("button", { name: /enable external backend/i })).toBeNull();
  });

  it("metered: control is disabled with the flat-only reason", () => {
    render(
      <ExternalBackend serverId="eb" plan="metered" engine="PAPER" enabled={false} address="" modpackManaged={false} />,
    );
    expect(screen.getByText(/flat/i)).toBeTruthy();
  });
});
