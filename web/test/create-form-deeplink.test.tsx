import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { CreateServerForm } from "@/components/CreateServerForm";
import type { Region } from "@/lib/api";

// Same mocking pattern as create-form.test.tsx: actions.ts is mocked wholesale
// (server actions can't run under vitest — no server-only context).
const searchModpacksAction = vi.fn(async (_q: string, _platform: string) => ({
  hits: [
    { platform: "MODRINTH", id: "proj-atm10", slug: "atm10", name: "All The Mods 10", downloads: 100 },
  ],
}));
const getModpackVersionsAction = vi.fn(async (_platform: string, _project: string) => ({
  versions: [{ id: "v1", name: "1.0.0", mcVersion: "1.21", loader: "forge" }],
}));

vi.mock("@/app/actions", () => ({
  createServerAction: async () => "",
  searchModpacksAction: (...args: [string, string]) => searchModpacksAction(...args),
  getModpackVersionsAction: (...args: [string, string]) => getModpackVersionsAction(...args),
  // FIX 1.3 (free-funnel review): CreateServerForm now fetches waitlist
  // status unconditionally on mount, not just after a pool-full error.
  waitlistStatusAction: async () => ({ onList: false, position: 0, region: "na" }),
  joinFreeWaitlistAction: async () => ({}),
}));

const cap = { coresUsable: 4, coresUsed: 0, ramUsableMb: 16384, ramUsedMb: 0, activeServers: 0, cpusPerServer: 1, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] };
const regionNA: Region = { region: "na", label: "North America", available: true, capacity: cap, freeAvailable: true };

describe("create form deep-link (?modpack=&platform=)", () => {
  beforeEach(() => vi.clearAllMocks());

  it("starts in modpack mode with the picker's search input prefilled with the slug", async () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} initialModpack={{ slug: "atm10", platform: "modrinth" }} />);
    // Modpack mode is active: the picker's search field is present and prefilled.
    expect(screen.getByPlaceholderText("Search packs…")).toBeTruthy();
    expect(screen.getByDisplayValue("atm10")).toBeInTheDocument();
    // The Modpack preset chip should show as selected.
    expect(screen.getByRole("button", { name: /modpack/i }).className).toMatch(/\bon\b/);
    // Let the deep-link's initial search settle so it doesn't leak a pending
    // state update into the next test.
    await waitFor(() => expect(searchModpacksAction).toHaveBeenCalledWith("atm10", "MODRINTH"));
  });

  it("auto-selects the exact slug match once results arrive (same handler as a click)", async () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} initialModpack={{ slug: "atm10", platform: "modrinth" }} />);
    expect(searchModpacksAction).toHaveBeenCalledWith("atm10", "MODRINTH");
    await waitFor(() => expect(screen.getByText("All The Mods 10")).toBeInTheDocument());
    // Auto-selected → version picker shows up, same as if the user had clicked the hit.
    await waitFor(() => expect(getModpackVersionsAction).toHaveBeenCalledWith("MODRINTH", "proj-atm10"));
  });

  it("defaults to plugins mode without the prop — no picker, no prefilled query", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    expect(screen.queryByPlaceholderText("Search packs…")).toBeNull();
    expect(screen.queryByDisplayValue("atm10")).not.toBeInTheDocument();
    expect(searchModpacksAction).not.toHaveBeenCalled();
  });

  it("manual mode switching still works without initialModpack (no auto-submit, plain click path)", () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.click(screen.getByText("Modpack"));
    expect(screen.getByPlaceholderText("Search packs…")).toBeTruthy();
    expect((screen.getByPlaceholderText("Search packs…") as HTMLInputElement).value).toBe("");
  });

  // Regression: a prior refactor moved the picked-pack clear from the
  // synchronous keystroke handler into the debounced search, leaving the old
  // selection (and its hidden fields) live for up to 350ms after the user
  // starts typing a new query.
  it("clears a picked selection synchronously on the next keystroke, before the debounce fires", async () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} />);
    fireEvent.click(screen.getByText("Modpack"));
    const input = screen.getByPlaceholderText("Search packs…") as HTMLInputElement;
    fireEvent.change(input, { target: { value: "atm" } });
    await waitFor(() => expect(screen.getByText("All The Mods 10")).toBeInTheDocument());
    fireEvent.click(screen.getByText("All The Mods 10"));
    await waitFor(() => expect(screen.getByText(/Selected:/)).toBeInTheDocument());
    const ref = () => container.querySelector('input[name="modpackRef"]') as HTMLInputElement;
    expect(ref().value).toBe("proj-atm10");

    // Type a different query — assert the clear happened immediately,
    // without waiting for (or advancing) the 350ms debounce timer.
    fireEvent.change(input, { target: { value: "something else entirely" } });
    expect(screen.queryByText(/Selected:/)).not.toBeInTheDocument();
    expect(ref().value).toBe("");
  });
});

describe("modpack picker auto-select scoping", () => {
  beforeEach(() => vi.clearAllMocks());

  it("does not auto-select a later manual search result that happens to match the original deep-linked slug", async () => {
    searchModpacksAction.mockImplementation(async (q: string, _platform: string) => {
      if (q === "atm10") return { hits: [] }; // initial deep-link search finds nothing
      // A later, unrelated manual search happens to surface a hit sharing
      // the original deep-linked slug — must NOT auto-select.
      return { hits: [{ platform: "MODRINTH", id: "proj-atm10", slug: "atm10", name: "All The Mods 10", downloads: 100 }] };
    });
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} initialModpack={{ slug: "atm10", platform: "modrinth" }} />);
    await waitFor(() => expect(searchModpacksAction).toHaveBeenCalledWith("atm10", "MODRINTH"));
    expect(screen.queryByText(/Selected:/)).not.toBeInTheDocument();

    const input = screen.getByPlaceholderText("Search packs…") as HTMLInputElement;
    fireEvent.change(input, { target: { value: "totally different query" } });
    await waitFor(() => expect(searchModpacksAction).toHaveBeenCalledWith("totally different query", "MODRINTH"));
    await waitFor(() => expect(screen.getByText("All The Mods 10")).toBeInTheDocument());
    // Results contain the original slug, but this was a manual search — no auto-select.
    expect(getModpackVersionsAction).not.toHaveBeenCalled();
    expect(screen.queryByText(/Selected:/)).not.toBeInTheDocument();
  });

  it("does not auto-select when the requested CurseForge deep link is silently substituted to Modrinth (cfEnabled=false)", async () => {
    searchModpacksAction.mockImplementation(async (_q: string, _platform: string) => ({
      hits: [{ platform: "MODRINTH", id: "proj-forgecraft", slug: "forgecraft", name: "ForgeCraft", downloads: 50 }],
    }));
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[regionNA]} initialModpack={{ slug: "forgecraft", platform: "curseforge" }} />);
    // cfEnabled=false → effective platform falls back to Modrinth for the search itself.
    await waitFor(() => expect(searchModpacksAction).toHaveBeenCalledWith("forgecraft", "MODRINTH"));
    await waitFor(() => expect(screen.getByText("ForgeCraft")).toBeInTheDocument());
    // Exact slug match is present, but the requested platform (CurseForge) was
    // silently substituted — must not auto-select a pack the user didn't ask for.
    expect(getModpackVersionsAction).not.toHaveBeenCalled();
    expect(screen.queryByText(/Selected:/)).not.toBeInTheDocument();
  });
});
