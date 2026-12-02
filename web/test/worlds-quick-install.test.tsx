import { render, screen, fireEvent, act } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { Worlds } from "@/components/server/Worlds";
import type { ServerMod, ServerWorld, ServerWorldList } from "@/lib/api";

// The Worlds tab offers two one-click installs (Multiverse-Core on Paper/Purpur,
// spark elsewhere). Both write a row into server_mods keyed by the ref the panel
// sends — so the ref has to be the SAME one the catalog sends (ModsManager passes
// the hit's `id`), and the button must not be offered for a plugin that is already
// there. yew-smp died twice on exactly this: the catalog had installed
// Multiverse-Core as 3wmN97b8, this tab added it again as "multiverse-core", and
// itzg aborted the whole modrinth batch before Java started (2026-08-28, and again
// 2026-08-29 after the first row was removed by hand).

const asList = (ws: ServerWorld[]): ServerWorldList => ({
  worlds: ws,
  activeName: ws.find((w) => w.active)?.name ?? "world",
  activeMissing: false,
});

const WORLD_ACTIVE: ServerWorld = { name: "world", active: true, hardcore: false, path: "world" };

vi.mock("@/app/actions", () => ({
  listServerWorldsAction: vi.fn(async () => ({ list: asList([WORLD_ACTIVE]) })),
  setActiveWorldAction: vi.fn(async () => ({ server: { id: "srv1" } })),
  deleteServerWorldAction: vi.fn(async () => ({ list: asList([WORLD_ACTIVE]) })),
  addServerModAction: vi.fn(async () => ({})),
}));

import * as actions from "@/app/actions";
import { ConfirmProvider } from "@/components/ui";

const mod = (projectId: string): ServerMod => ({ source: "modrinth", projectId, name: "", versionSpec: "" });

function Wrapped(props: { serverType?: string; installedMods?: ServerMod[] }) {
  return (
    <ConfirmProvider>
      <Worlds
        id="srv1"
        serverType={props.serverType ?? "PAPER"}
        version="1.21.11"
        initialWorlds={asList([WORLD_ACTIVE])}
        installedMods={props.installedMods}
      />
    </ConfirmProvider>
  );
}

const addMock = () => actions.addServerModAction as ReturnType<typeof vi.fn>;

beforeEach(() => {
  vi.clearAllMocks();
  (actions.listServerWorldsAction as ReturnType<typeof vi.fn>).mockResolvedValue({
    list: asList([WORLD_ACTIVE]),
  });
  addMock().mockResolvedValue({});
});

describe("Worlds quick-install identity", () => {
  it("installs Multiverse-Core under the same project id the catalog sends", async () => {
    await act(async () => {
      render(<Wrapped />);
    });

    await act(async () => {
      fireEvent.click(screen.getByLabelText("Install Multiverse-Core"));
    });

    // 3wmN97b8 is the canonical Modrinth id (slug multiverse-core), verified
    // against api.modrinth.com/v2/project/multiverse-core on 2026-08-29.
    expect(addMock()).toHaveBeenCalledWith("srv1", {
      source: "modrinth",
      projectId: "3wmN97b8",
      name: "Multiverse-Core",
    });
  });

  it("installs spark under the same project id the catalog sends", async () => {
    await act(async () => {
      render(<Wrapped serverType="FABRIC" />);
    });

    await act(async () => {
      fireEvent.click(screen.getByLabelText("Install Spark"));
    });

    // l6YH9Als, verified against api.modrinth.com/v2/project/spark 2026-08-29.
    expect(addMock()).toHaveBeenCalledWith("srv1", {
      source: "modrinth",
      projectId: "l6YH9Als",
      name: "Spark",
    });
  });

  it("offers no second install when Multiverse-Core is already installed by id", async () => {
    await act(async () => {
      render(<Wrapped installedMods={[mod("3wmN97b8")]} />);
    });

    expect(screen.queryByLabelText("Install Multiverse-Core")).toBeNull();
    expect(screen.getByTestId("multiverse-installed")).toBeTruthy();
  });

  it("offers no second install when the installed row is keyed by slug", async () => {
    // Historical rows carry the slug: this tab wrote them itself until this fix,
    // and prod still holds slug-keyed rows for other projects ("chunky").
    await act(async () => {
      render(<Wrapped installedMods={[mod("multiverse-core")]} />);
    });

    expect(screen.queryByLabelText("Install Multiverse-Core")).toBeNull();
    expect(screen.getByTestId("multiverse-installed")).toBeTruthy();
  });

  it("offers no second spark install when spark is already installed by slug", async () => {
    await act(async () => {
      render(<Wrapped serverType="FABRIC" installedMods={[mod("spark")]} />);
    });

    expect(screen.queryByLabelText("Install Spark")).toBeNull();
    expect(screen.getByTestId("spark-installed")).toBeTruthy();
  });

  it("still offers the install when only an unrelated plugin is installed", async () => {
    await act(async () => {
      render(<Wrapped installedMods={[mod("fALzjamp")]} />);
    });

    expect(screen.getByLabelText("Install Multiverse-Core")).toBeTruthy();
    expect(screen.queryByTestId("multiverse-installed")).toBeNull();
  });
});
