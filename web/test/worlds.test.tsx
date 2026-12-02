import { render, screen, fireEvent, act } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { Worlds } from "@/components/server/Worlds";
import type { ServerWorld, ServerWorldList } from "@/lib/api";

// The actions return the whole list now: the rows alone cannot say which
// world the server will boot when that world is not on disk at all.
const asList = (ws: ServerWorld[], activeMissing = false): ServerWorldList => ({
  worlds: ws,
  activeName: ws.find((w) => w.active)?.name ?? "world",
  activeMissing,
});

const WORLD_ACTIVE: ServerWorld = { name: "world", active: true, hardcore: false, path: "world" };
const WORLD_NETHER: ServerWorld = { name: "world_nether", active: false, hardcore: false, path: "world_nether" };
const WORLD_ACTIVE_HARDCORE: ServerWorld = { name: "world", active: true, hardcore: true, path: "world" };

vi.mock("@/app/actions", () => ({
  listServerWorldsAction: vi.fn(async () => ({ list: asList([WORLD_ACTIVE, WORLD_NETHER]) })),
  setActiveWorldAction: vi.fn(async () => ({ server: { id: "srv1" } })),
  deleteServerWorldAction: vi.fn(async () => ({ list: asList([WORLD_ACTIVE]) })),
  addServerModAction: vi.fn(async () => ({})),
}));

import * as actions from "@/app/actions";

import { ConfirmProvider } from "@/components/ui";

// Default version is the one the branch actually measured (Paper boot log +
// Purpur 1.21.11 build 2568 jar listing) — the only version where the "spark is
// built into your server" line is evidenced.
function Wrapped(props: { id: string; serverType?: string; version?: string; initialWorlds?: ServerWorldList }) {
  return (
    <ConfirmProvider>
      <Worlds
        id={props.id}
        serverType={props.serverType ?? "PAPER"}
        version={props.version ?? "1.21.11"}
        initialWorlds={props.initialWorlds}
      />
    </ConfirmProvider>
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  (actions.listServerWorldsAction as ReturnType<typeof vi.fn>).mockResolvedValue({
    list: asList([WORLD_ACTIVE, WORLD_NETHER]),
  });
});

describe("Worlds", () => {
  it("renders worlds with the active badge", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    expect(screen.getByText("world")).toBeTruthy();
    expect(screen.getByText("world_nether")).toBeTruthy();
    // The active badge chip should appear for the active world ("Active" text in the chip)
    expect(screen.getAllByText(/active/i).length).toBeGreaterThanOrEqual(1);
  });

  it("calls setActiveWorldAction when 'Set active' is clicked on world_nether", async () => {
    (actions.setActiveWorldAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      server: { id: "srv1" },
    });
    // After setActive, re-fetch worlds
    (actions.listServerWorldsAction as ReturnType<typeof vi.fn>)
      .mockResolvedValueOnce({ list: asList([WORLD_ACTIVE, WORLD_NETHER]) }) // initial load
      .mockResolvedValueOnce({ list: asList([{ name: "world", active: false, hardcore: false, path: "world" }, { name: "world_nether", active: true, hardcore: false, path: "world_nether" }]) }); // after set

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    const setActiveBtn = screen.getByRole("button", { name: /set active.*world_nether/i });
    await act(async () => {
      fireEvent.click(setActiveBtn);
    });

    expect(actions.setActiveWorldAction).toHaveBeenCalledWith("srv1", "world_nether");
  });

  it("calls deleteServerWorldAction via confirm on Delete button", async () => {
    (actions.deleteServerWorldAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      list: asList([WORLD_ACTIVE]),
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    const deleteBtn = screen.getByRole("button", { name: /delete.*world_nether/i });
    await act(async () => {
      fireEvent.click(deleteBtn);
    });

    // confirm dialog should appear; click the danger confirm button
    const confirmBtns = screen.getAllByRole("button", { name: /delete world/i });
    // The confirm button is the last one (dialog action), or use the danger-styled one
    const confirmBtn = confirmBtns[confirmBtns.length - 1];
    await act(async () => {
      fireEvent.click(confirmBtn);
    });

    expect(actions.deleteServerWorldAction).toHaveBeenCalledWith("srv1", "world_nether");
  });

  // R-N4 B7: the confirm tells the truth — the files are saved first — and a
  // deletion that outlives the request says it started, not that it failed.
  it("says the files are saved first, and shows a deletion that is still running as started", async () => {
    (actions.deleteServerWorldAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ pending: true });
    await act(async () => {
      render(<Wrapped id="srv1" />);
    });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /delete.*world_nether/i }));
    });
    expect(screen.getByText(/saved first as a “Before world deletion” backup, kept for 72 hours/)).toBeTruthy();
    expect(screen.queryByText(/cannot be undone/i)).toBeNull();
    const confirmBtns = screen.getAllByRole("button", { name: /delete world/i });
    await act(async () => {
      fireEvent.click(confirmBtns[confirmBtns.length - 1]);
    });
    expect(screen.getByRole("status").textContent).toMatch(/Deletion started/);
    expect(screen.getByText("world_nether")).toBeTruthy(); // still listed until it finishes
    // While it runs, the row offers nothing: Set active on it would point the
    // server at a world being deleted (B7a review, I2).
    expect((screen.getByRole("button", { name: /set active world_nether/i }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: /delete world_nether/i }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("Spark button is HIDDEN on PAPER — Paper bundles spark already", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" serverType="PAPER" version="1.21.11" />);
    });

    expect(screen.queryByRole("button", { name: /install spark/i })).toBeNull();
    // and the tab says what to do instead of offering a no-op install
    expect(screen.getByText(/built into your server/i)).toBeTruthy();
  });

  // The bundled-spark claim is evidenced at ONE version: a Paper 1.21.11 boot
  // log and a Purpur 1.21.11 build-2568 jar listing. The panel offers versions
  // far below that (web/lib/minecraft.ts FALLBACK_VERSIONS goes to 1.16.5), and
  // telling a 1.18.2 owner to run /spark earns them "Unknown command".
  it.each(["1.18.2", "1.20.4"])(
    "does NOT claim spark is bundled on PAPER %s — below the version we measured",
    async (version) => {
      await act(async () => {
        render(<Wrapped id="srv1" serverType="PAPER" version={version} />);
      });

      expect(screen.queryByRole("button", { name: /install spark/i })).toBeNull();
      expect(screen.queryByText(/built into your server/i)).toBeNull();
      // Instead: the statement we DID measure and which holds at every version —
      // the Modrinth project has no plugin build — plus where to actually get it.
      expect(screen.getByText(/spark\.lucko\.me/i)).toBeTruthy();
      expect(screen.getByText(/no Paper\/Bukkit build/i)).toBeTruthy();
    },
  );

  // A sentinel is not a version we read. LATEST resolves at container start, so
  // it is not evidence FOR the bundled claim (nor against it — the copy says so).
  it("does NOT claim spark is bundled when the version is the LATEST sentinel", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" serverType="PURPUR" version="LATEST" />);
    });

    expect(screen.queryByRole("button", { name: /install spark/i })).toBeNull();
    expect(screen.queryByText(/built into your server/i)).toBeNull();
  });

  // Purpur has its own evidence (jar listing, build 2568), so it gets the claim
  // at the measured version too — the copy covers both cores deliberately.
  it("claims the bundled profiler on PURPUR 1.21.11, where we measured it", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" serverType="PURPUR" version="1.21.11" />);
    });

    expect(screen.queryByRole("button", { name: /install spark/i })).toBeNull();
    expect(screen.getByText(/built into your server/i)).toBeTruthy();
  });

  it("calls addServerModAction with spark projectId on FABRIC, where the Modrinth project has a build", async () => {
    (actions.addServerModAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({});

    await act(async () => {
      render(<Wrapped id="srv1" serverType="FABRIC" />);
    });

    const sparkBtn = screen.getByRole("button", { name: /install spark/i });
    await act(async () => {
      fireEvent.click(sparkBtn);
    });

    // The ref is the project ID now, not the slug: server_mods is keyed by the
    // ref the panel sends, and this tab sending "spark" while the catalog sends
    // the hit's id puts ONE project on TWO rows — which aborts itzg's init
    // before Java starts (yew-smp, 2026-08-28 and again 2026-08-29).
    // l6YH9Als verified against api.modrinth.com/v2/project/spark 2026-08-29.
    expect(actions.addServerModAction).toHaveBeenCalledWith(
      "srv1",
      expect.objectContaining({ source: "modrinth", projectId: "l6YH9Als" }),
    );
  });

  it("Multiverse button is HIDDEN when serverType is FORGE", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" serverType="FORGE" />);
    });

    expect(screen.queryByRole("button", { name: /install multiverse/i })).toBeNull();
  });

  it("Multiverse button is SHOWN when serverType is PAPER", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" serverType="PAPER" />);
    });

    expect(screen.getByRole("button", { name: /install multiverse/i })).toBeTruthy();
  });

  it("recommended plugins section is hidden entirely when serverType is VANILLA", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" serverType="VANILLA" />);
    });

    // Spark button should NOT be visible for vanilla
    expect(screen.queryByRole("button", { name: /install spark/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /install multiverse/i })).toBeNull();
    // The whole section is gone, so neither spark line may appear either. This
    // assertion is load-bearing now that the bundled claim is a separate branch
    // from the button: asserting only "no buttons" would stay green if VANILLA
    // started telling owners their server bundles a Bukkit profiler it cannot
    // even load.
    expect(screen.queryByText(/built into your server/i)).toBeNull();
    expect(screen.queryByText(/spark\.lucko\.me/i)).toBeNull();
  });

  it("shows Empty when there are no worlds", async () => {
    (actions.listServerWorldsAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      list: asList([]),
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    expect(screen.getByText(/no worlds/i)).toBeTruthy();
  });

  // ListServerWorlds reads every world's level.dat through the (possibly
  // remote) agent node — not a cheap call. The page already pays that cost
  // once; this pins that Worlds does not pay it again on mount.
  describe("initialWorlds — skip the mount fetch only when the page already fetched", () => {
    it("does NOT call listServerWorldsAction on mount when initialWorlds is supplied, and renders straight from it", async () => {
      await act(async () => {
        render(<Wrapped id="srv1" initialWorlds={asList([WORLD_ACTIVE, WORLD_NETHER])} />);
      });

      expect(screen.getByText("world")).toBeTruthy();
      expect(screen.getByText("world_nether")).toBeTruthy();
      expect(actions.listServerWorldsAction).not.toHaveBeenCalled();
    });

    it("DOES call listServerWorldsAction on mount when initialWorlds is absent (the page's own fetch failed)", async () => {
      await act(async () => {
        render(<Wrapped id="srv1" />);
      });

      expect(screen.getByText("world")).toBeTruthy();
      expect(screen.getByText("world_nether")).toBeTruthy();
      expect(actions.listServerWorldsAction).toHaveBeenCalledWith("srv1");
    });
  });

  // web/lib/api.ts's deleteServerWorld mapper once dropped `hardcore` on the
  // floor (fixed alongside this test) — a real customer-facing regression:
  // deleting ANY linked world silently stripped the "hardcore" chip off every
  // remaining world, including the active one, until the owner reloaded by
  // hand. These pin the chip both on first render and across the one action
  // (delete) that replaces the whole worlds array with a fresh server response.
  describe("hardcore chip", () => {
    it("shows the hardcore chip for a world whose hardcore flag is true", async () => {
      (actions.listServerWorldsAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
        list: asList([WORLD_ACTIVE_HARDCORE, WORLD_NETHER]),
      });

      await act(async () => {
        render(<Wrapped id="srv1" />);
      });

      expect(screen.getByText("hardcore")).toBeTruthy();
    });

    it("keeps the hardcore chip on the surviving world after a delete returns the refreshed list", async () => {
      (actions.listServerWorldsAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
        list: asList([WORLD_ACTIVE_HARDCORE, WORLD_NETHER]),
      });
      // The refreshed list a real (fixed) deleteServerWorld response carries:
      // world_nether is gone, and the surviving active world's hardcore flag
      // must still be true — this is exactly the field the bug dropped.
      (actions.deleteServerWorldAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
        list: asList([WORLD_ACTIVE_HARDCORE]),
      });

      await act(async () => {
        render(<Wrapped id="srv1" />);
      });

      expect(screen.getByText("hardcore")).toBeTruthy();

      const deleteBtn = screen.getByRole("button", { name: /delete.*world_nether/i });
      await act(async () => {
        fireEvent.click(deleteBtn);
      });
      const confirmBtns = screen.getAllByRole("button", { name: /delete world/i });
      await act(async () => {
        fireEvent.click(confirmBtns[confirmBtns.length - 1]);
      });

      expect(screen.queryByText("world_nether")).toBeNull();
      // The bug: this would fail here (chip gone) even though the active
      // world itself was never touched by the delete.
      expect(screen.getByText("hardcore")).toBeTruthy();
    });
  });
});
