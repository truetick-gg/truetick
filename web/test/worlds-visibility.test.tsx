import { render, screen, fireEvent, act } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { Worlds } from "@/components/server/Worlds";
import type { ServerWorldList } from "@/lib/api";

vi.mock("@/app/actions", () => ({
  listServerWorldsAction: vi.fn(async () => ({ list: EMPTY })),
  setActiveWorldAction: vi.fn(async () => ({ server: { id: "srv1" } })),
  deleteServerWorldAction: vi.fn(async () => ({ list: EMPTY })),
  addServerModAction: vi.fn(async () => ({})),
}));

import * as actions from "@/app/actions";
import { ConfirmProvider } from "@/components/ui";

const EMPTY: ServerWorldList = { worlds: [], activeName: "world", activeMissing: false };

function Wrapped(props: { list: ServerWorldList }) {
  return (
    <ConfirmProvider>
      <Worlds id="srv1" serverType="PAPER" version="1.21.11" initialWorlds={props.list} />
    </ConfirmProvider>
  );
}

beforeEach(() => vi.clearAllMocks());

describe("Worlds — what the server will actually boot", () => {
  // lindensmp 2026-08-26: level-name "Spawnss3", directory "SpawnSS3". The server
  // generated an empty world on every start and the panel showed a tidy list
  // of worlds with nothing marked wrong.
  it("warns when the active world is not on disk, and names it", () => {
    render(
      <Wrapped
        list={{
          worlds: [{ name: "SpawnSS3", active: false, hardcore: false, path: "SpawnSS3" }],
          activeName: "Spawnss3",
          activeMissing: true,
        }}
      />,
    );

    const warning = screen.getByTestId("active-world-missing");
    expect(warning.textContent).toContain("Spawnss3");
    // It must say what happens, not merely that something is odd.
    expect(warning.textContent).toMatch(/generate/i);
  });

  it("says nothing when the active world is on disk", () => {
    render(
      <Wrapped
        list={{
          worlds: [{ name: "world", active: true, hardcore: false, path: "world" }],
          activeName: "world",
          activeMissing: false,
        }}
      />,
    );
    expect(screen.queryByTestId("active-world-missing")).toBeNull();
  });
});

describe("Worlds — a world the modpack shipped", () => {
  const LIST: ServerWorldList = {
    worlds: [
      { name: "world", active: true, hardcore: false, path: "world" },
      { name: "The Harpy Express", active: false, hardcore: false, path: "saves/The Harpy Express" },
    ],
    activeName: "world",
    activeMissing: false,
  };

  it("shows where a saves/ world lives, so it stops being invisible", () => {
    render(<Wrapped list={LIST} />);
    const row = screen.getByTestId("world-row-The Harpy Express");
    expect(row.textContent).toContain("saves/");
  });

  it("can activate it — the same Set active control, no file surgery", async () => {
    render(<Wrapped list={LIST} />);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Set active The Harpy Express" }));
    });
    expect(actions.setActiveWorldAction).toHaveBeenCalledWith("srv1", "The Harpy Express");
  });
});
