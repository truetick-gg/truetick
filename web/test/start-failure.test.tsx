import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

// StartFailure imports the server action module; stub it out for jsdom.
vi.mock("@/app/actions", () => ({ startServerAction: async () => ({}) }));

import { StartFailure } from "@/components/StartFailure";

describe("StartFailure", () => {
  it("does not promise auto-retry for an unbaked first boot", () => {
    // While unfunded, the bake worker never retries (ADR-0020), and the
    // component can't know funding — so it must state the fact, not a promise.
    render(<StartFailure serverId="s1" state="hibernated" startError="boom" baked={false} />);
    expect(screen.getByText(/first boot attempt failed/i)).toBeInTheDocument();
    expect(screen.queryByText(/retry on the next join/i)).toBeNull();
  });

  it("keeps the wake-retry copy for baked servers (default)", () => {
    render(<StartFailure serverId="s1" state="hibernated" startError="boom" />);
    expect(screen.getByText(/retry on the next join/i)).toBeInTheDocument();
  });

  it("labels an install failure an install log, not a crash log", () => {
    const { getByText, queryByText } = render(
      <StartFailure serverId="s1" state="hibernated" startError="boom" code="plugin_file_not_found" summary="AuthMe Reloaded has no CurseForge file" />,
    );
    expect(getByText("Show install log")).toBeTruthy();
    expect(queryByText("Show crash log")).toBeNull();
  });
});
