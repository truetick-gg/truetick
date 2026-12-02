import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

// vi.mock factories are hoisted above plain `const` declarations, so a bare
// `const browseProjectsAction = vi.fn()` referenced inside the factory below
// would hit the TDZ ("cannot access before initialization"). vi.hoisted()
// hoists this initializer together with vi.mock so both run in the right order.
const { browseProjectsAction, searchProjectsAction } = vi.hoisted(() => ({
  browseProjectsAction: vi.fn(),
  searchProjectsAction: vi.fn(),
}));
vi.mock("@/app/actions", () => ({ browseProjectsAction, searchProjectsAction }));

import { ModCatalog } from "@/components/ModCatalog";

function search(q: string) {
  fireEvent.change(screen.getByPlaceholderText(/^Search/), { target: { value: q } });
}

describe("ModCatalog", () => {
  beforeEach(() => {
    browseProjectsAction.mockReset();
    searchProjectsAction.mockReset();
    browseProjectsAction.mockResolvedValue({ hits: [{ platform: "MODRINTH", id: "chunky", name: "Chunky", description: "pregen" }] });
  });

  // The defect this feature exists to fix.
  it("shows plugins before the user types anything", async () => {
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(screen.getByText("Chunky")).toBeTruthy());
    expect(browseProjectsAction).toHaveBeenCalledWith("s1", "", "MODRINTH");
  });

  it("re-browses when a category chip is picked", async () => {
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    // Wait for the initial browse to actually settle (not just for the mock to
    // have been invoked) — the category button is disabled while its own
    // transition is pending, so clicking it too early is a silent no-op.
    // Wait on that button's own disabled state rather than on a hit title:
    // the titles render a beat before the transition ends, so the title was
    // the wrong signal and this test lost the race under a loaded suite.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: /economy/i })).not.toBeDisabled(),
    );
    fireEvent.click(screen.getByRole("button", { name: /economy/i }));
    await waitFor(() => expect(browseProjectsAction).toHaveBeenCalledWith("s1", "economy", "MODRINTH"));
  });

  // The badge is a claim about our own fleet. It must appear only where the
  // flag is set — a badge on everything is the same lie as a badge on nothing.
  it("badges only the hits the backend flagged", async () => {
    browseProjectsAction.mockResolvedValue({ hits: [
      { platform: "MODRINTH", id: "chunky", name: "Chunky", usedHere: true },
      { platform: "MODRINTH", id: "obscure", name: "Obscure", usedHere: false },
    ] });
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(screen.getByText("Obscure")).toBeTruthy());
    expect(screen.getAllByText(/used on other servers here/i)).toHaveLength(1);
  });

  // Fix (post-review): ModsManager used to clear the whole hit list on a
  // successful add — wrong for browse (the rest of the category shouldn't
  // vanish), but dropping it silently left an added plugin re-addable with
  // an enabled button. The right fix marks the specific row instead.
  // Realistic casing on purpose: ProjectHit.platform is upper-case
  // ("MODRINTH") and ModsManager.add() sends `source: h.platform.toLowerCase()`,
  // so the installed set here is built the same lower-cased way a fixture
  // with mismatched casing would not catch the bug this guards against.
  it("marks an already-installed hit and disables its Add button", async () => {
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false}
      alternatives={[]} installed={new Set(["modrinth" + "chunky"])} />);
    await waitFor(() => expect(screen.getByText("Chunky")).toBeTruthy());
    const btn = screen.getByRole("button", { name: "Installed" });
    expect(btn).toBeDisabled();
    expect(screen.queryByRole("button", { name: "Add" })).toBeNull();
  });

  // The other half of the same guarantee: marking everything installed would
  // be the same class of lie as marking nothing.
  it("leaves a hit that isn't installed addable", async () => {
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false}
      alternatives={[]} installed={new Set()} />);
    // Wait on the button's own state, not on the title: the title renders as
    // soon as the search resolves, but Add stays disabled a beat longer.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Add" })).not.toBeDisabled(),
    );
    expect(screen.queryByRole("button", { name: "Installed" })).toBeNull();
  });

  // Live DEV QA (2026-08-10): server_mods.project_id does not always hold the
  // Modrinth project id — production carries historical rows keyed by slug
  // instead ("chunky", "fabric-api", "viaversion"). A hit whose `id` differs
  // from the installed row but whose `slug` matches it must still mark
  // installed, or the same plugin gets a second, differently-keyed row
  // written on click (MODRINTH_PROJECTS then lists it twice, which aborts
  // itzg's init before Java starts).
  it("marks an already-installed hit by slug when the installed row was keyed by slug, not id", async () => {
    browseProjectsAction.mockResolvedValue({ hits: [
      { platform: "MODRINTH", id: "fALzjamp", slug: "chunky", name: "Chunky" },
    ] });
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false}
      alternatives={[]} installed={new Set(["modrinth" + "chunky"])} />);
    await waitFor(() => expect(screen.getByText("Chunky")).toBeTruthy());
    const btn = screen.getByRole("button", { name: "Installed" });
    expect(btn).toBeDisabled();
    expect(screen.queryByRole("button", { name: "Add" })).toBeNull();
  });

  // Same guarantee as the id-only case, restated for slug: matching a slug
  // that isn't actually installed would be the same class of lie as never
  // matching a slug at all.
  it("leaves a hit addable when neither its id nor its slug is installed", async () => {
    browseProjectsAction.mockResolvedValue({ hits: [
      { platform: "MODRINTH", id: "fALzjamp", slug: "chunky", name: "Chunky" },
    ] });
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false}
      alternatives={[]} installed={new Set(["modrinth" + "viaversion"])} />);
    // Wait on the button's own state, not on the title: the title renders as
    // soon as the search resolves, but Add stays disabled a beat longer.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Add" })).not.toBeDisabled(),
    );
    expect(screen.queryByRole("button", { name: "Installed" })).toBeNull();
  });

  // Browse is a Modrinth rail only; the CF rail keeps the search box alone.
  it("offers no categories on the CurseForge rail", async () => {
    render(<ModCatalog serverId="s1" serverType="FORGE" platform="CURSEFORGE" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(screen.queryByRole("button", { name: /economy/i })).toBeNull());
    expect(browseProjectsAction).not.toHaveBeenCalled();
  });

  // Cross-branch review finding: switching the platform selector to CurseForge
  // used to leave the previous Modrinth browse on screen — a Modrinth hit
  // list with a live Add button, shown under a selector reading "CurseForge".
  it("clears a Modrinth browse when the platform switches to CurseForge", async () => {
    const { rerender } = render(
      <ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />,
    );
    await waitFor(() => expect(screen.getByText("Chunky")).toBeTruthy());

    rerender(<ModCatalog serverId="s1" serverType="PAPER" platform="CURSEFORGE" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);

    await waitFor(() => expect(screen.queryByText("Chunky")).toBeNull());
  });

  // Cross-branch review finding: projectFacets (internal/catalog/modrinth.go)
  // only models PAPER/PURPUR/FORGE/NEOFORGE/FABRIC. On anything else — a
  // VELOCITY proxy, say — the upstream facet falls through to a bare
  // "project_type:mod" with no loader filter, so browse would open on mods
  // that cannot run there, and catalog.Checkable (false for unmodelled types)
  // would let AddServerMod's compatibility gate wave the install through.
  it("does not browse on a server type projectFacets doesn't model", async () => {
    render(<ModCatalog serverId="s1" serverType="VELOCITY" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(screen.queryByRole("button", { name: /economy/i })).toBeNull());
    expect(browseProjectsAction).not.toHaveBeenCalled();
  });

  // "returned nothing" and "still loading" used to render the same blank
  // rectangle (hits.length > 0 with no else). This is the path where an
  // untouched box would still look empty even after this feature shipped.
  it("shows an honest empty state when a browse genuinely returns nothing", async () => {
    browseProjectsAction.mockResolvedValue({ hits: [] });
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(browseProjectsAction).toHaveBeenCalled());
    await waitFor(() => expect(screen.getByText(/No plugins found/i)).toBeInTheDocument());
  });

  // The flip side: a rail that never fired a request (unbrowsable, no query
  // typed) must stay genuinely blank rather than claim a search that never
  // happened "found nothing" — that would be its own small dishonesty.
  it("stays blank on an untouched, unbrowsable rail instead of claiming a search found nothing", async () => {
    render(<ModCatalog serverId="s1" serverType="FORGE" platform="CURSEFORGE" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(screen.queryByRole("button", { name: /economy/i })).toBeNull());
    expect(browseProjectsAction).not.toHaveBeenCalled();
    expect(screen.queryByText(/No mods found/i)).toBeNull();
  });

  // Moved from mods-manager.test.tsx: the degraded/healthy/error states are now
  // catalog behavior, not ModsManager behavior — search itself moved here.
  it("labels a degraded result set instead of passing it off as full results", async () => {
    searchProjectsAction.mockResolvedValue({
      hits: [{ platform: "MODRINTH", id: "1u6JkXh5", slug: "worldedit", name: "WorldEdit", iconUrl: "", description: "editor" }],
      degraded: true,
    });
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(browseProjectsAction).toHaveBeenCalled());
    search("worldedit");
    await waitFor(() => expect(screen.getByText("WorldEdit")).toBeInTheDocument());
    expect(screen.getByText(/exact-name match, not full results/i)).toBeInTheDocument();
  });

  it("keeps a healthy result set unlabelled", async () => {
    searchProjectsAction.mockResolvedValue({
      hits: [{ platform: "MODRINTH", id: "1u6JkXh5", slug: "worldedit", name: "WorldEdit", iconUrl: "", description: "editor" }],
      degraded: false,
    });
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(browseProjectsAction).toHaveBeenCalled());
    search("worldedit");
    await waitFor(() => expect(screen.getByText("WorldEdit")).toBeInTheDocument());
    expect(screen.queryByText(/exact-name match/i)).toBeNull();
  });

  // A failed search must not look like an empty catalog.
  it("shows the search error instead of silently emptying the catalog", async () => {
    searchProjectsAction.mockResolvedValue({ hits: [], error: "Modrinth search didn't answer — try again in a minute." });
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(browseProjectsAction).toHaveBeenCalled());
    search("worldedit");
    await waitFor(() => expect(screen.getByText(/didn't answer/)).toBeInTheDocument());
  });

  // Restored after review: the catalog's own error must still name what's
  // still available — this is the one place the UI tells someone "the catalog
  // is out, but you can still upload a .jar or try the other rail," and this
  // whole feature exists because most installs bypassed an unused catalog.
  it("names the caller's alternatives under its own error", async () => {
    browseProjectsAction.mockResolvedValue({ error: "Modrinth didn't answer — try again in a minute." });
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false}
      alternatives={["search CurseForge instead", "upload a .jar"]} installed={new Set()} />);
    await waitFor(() => expect(screen.getByText(/didn't answer/)).toBeInTheDocument());
    expect(screen.getByText(/search CurseForge instead.*upload a \.jar/i)).toBeInTheDocument();
  });

  it("shows no alternatives line when the caller has none to offer", async () => {
    browseProjectsAction.mockResolvedValue({ error: "Modrinth didn't answer — try again in a minute." });
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    await waitFor(() => expect(screen.getByText(/didn't answer/)).toBeInTheDocument());
    expect(screen.queryByText(/Meanwhile you can/i)).toBeNull();
  });
});

// This file's own noun predates the plugin-install-validity feature
// (2026-08-10) and computed the same PAPER/PURPUR-vs-everything-else split
// inline — a fifth copy, found by a repo-wide grep after four others had
// already shipped wrong at least once each. It happened to be correct today,
// which is exactly the risk: a copy nobody is watching, that the next author
// edits independently of web/lib/modKind.ts and gets wrong. Routed through
// modKindFor so there is one source, and these two tests exist because
// neither the placeholder nor the empty-state noun had any coverage before —
// the same gap that let the wrong_kind branch ship wrong elsewhere in this
// feature.
describe("ModCatalog noun (modKindFor)", () => {
  it("says plugins for a PAPER server", () => {
    render(<ModCatalog serverId="s1" serverType="PAPER" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    expect(screen.getByPlaceholderText("Search plugins…")).toBeInTheDocument();
  });

  it("says mods, not plugins, for a FABRIC server — placeholder and empty state alike", async () => {
    browseProjectsAction.mockResolvedValue({ hits: [] });
    render(<ModCatalog serverId="s1" serverType="FABRIC" platform="MODRINTH" onAdd={() => {}} pending={false} alternatives={[]} installed={new Set()} />);
    expect(screen.getByPlaceholderText("Search mods…")).toBeInTheDocument();
    expect(screen.queryByPlaceholderText("Search plugins…")).toBeNull();
    await waitFor(() => expect(browseProjectsAction).toHaveBeenCalled());
    await waitFor(() => expect(screen.getByText(/No mods found/i)).toBeInTheDocument());
  });
});
