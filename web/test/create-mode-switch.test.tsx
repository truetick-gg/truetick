import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import { CreateServerForm } from "@/components/CreateServerForm";
import type { Region } from "@/lib/api";

const createServerAction = vi.hoisted(() => vi.fn(async (_prev: unknown, _form: FormData) => ""));
const searchModpacksAction = vi.hoisted(() => vi.fn(async () => ({ hits: [{ platform: "MODRINTH", id: "proj-atm10", slug: "atm10", name: "All The Mods 10", downloads: 1 }] })));
const getModpackVersionsAction = vi.hoisted(() => vi.fn(async () => ({ versions: [{ id: "v9", name: "9", mcVersion: "1.21.1", loader: "neoforge" }] })));
vi.mock("@/app/actions", () => ({
  createServerAction, searchModpacksAction, getModpackVersionsAction,
  waitlistStatusAction: async () => ({ onList: false, position: 0, region: "na" }),
  joinFreeWaitlistAction: async () => ({}),
}));

const cap = { coresUsable: 4, coresUsed: 0, ramUsableMb: 16384, ramUsedMb: 0, activeServers: 0, cpusPerServer: 1, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] };
const na: Region = { region: "na", label: "North America", available: true, capacity: cap, freeAvailable: true };
const eu: Region = { region: "eu", label: "Europe", available: true, capacity: cap, freeAvailable: false };
const form = (extra: Record<string, unknown> = {}) => <CreateServerForm cap={cap} cfEnabled={false} regions={[na, eu]} latest="26.3" versions={["26.3", "1.21.11"]} {...extra} />;
const guided = () => screen.getByRole("radio", { name: "Guided" });
const classic = () => screen.getByRole("radio", { name: "Classic" });
const entries = (fd: FormData) => Object.fromEntries(Array.from(fd.entries()).map(([k, v]) => [k, String(v)]));

describe("create mode switch", () => {
  beforeEach(() => { createServerAction.mockClear(); window.localStorage.clear(); });
  afterEach(() => vi.restoreAllMocks());

  it("defaults to Classic", () => {
    render(form());
    expect(classic()).toHaveAttribute("aria-checked", "true");
    expect(screen.getByRole("button", { name: /create server/i })).toBeInTheDocument();
    expect(screen.queryByRole("group", { name: /recipes/i })).toBeNull();
  });

  it("remembers Guided across remounts", async () => {
    const { unmount } = render(form());
    fireEvent.click(guided());
    expect(window.localStorage.getItem("tt.createMode")).toBe("guided");
    unmount();
    render(form());
    await waitFor(() => expect(guided()).toHaveAttribute("aria-checked", "true"));
    expect(screen.getByRole("group", { name: /recipes/i })).toBeInTheDocument();
  });

  it("storage that throws: renders Classic and still switches for the session", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("blocked"); });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("blocked"); });
    render(form());
    expect(classic()).toHaveAttribute("aria-checked", "true");
    fireEvent.click(guided());
    expect(screen.getByRole("group", { name: /recipes/i })).toBeInTheDocument();
  });

  it("carries the draft across the switch and submits the same FormData", async () => {
    render(form());
    fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "castle" } });
    fireEvent.click(screen.getByRole("button", { name: /europe/i }));
    fireEvent.change(document.querySelector('input[type="range"]') as HTMLInputElement, { target: { value: "8192" } });
    fireEvent.click(screen.getByRole("button", { name: /create server/i }));
    await waitFor(() => expect(createServerAction).toHaveBeenCalledTimes(1));
    const fromClassic = entries(createServerAction.mock.calls[0][1] as FormData);

    fireEvent.click(guided());
    expect(screen.getByRole("button", { name: /^name:/i })).toHaveTextContent("castle");
    fireEvent.click(screen.getByRole("button", { name: /craft server/i }));
    await waitFor(() => expect(createServerAction).toHaveBeenCalledTimes(2));
    expect(entries(createServerAction.mock.calls[1][1] as FormData)).toEqual(fromClassic);
    expect(fromClassic).toMatchObject({ hostname: "castle", region: "eu", ramMb: "8192" });
  });

  it("rules set in Guided surface in Classic (never submitted invisibly)", () => {
    render(form());
    fireEvent.click(guided());
    fireEvent.click(screen.getByRole("button", { name: /^hardcore/i }));
    fireEvent.click(classic());
    const adv = screen.getByRole("button", { name: /world & advanced/i });
    expect(adv).toHaveTextContent("· 2 set"); // hardcore + difficulty hard
    fireEvent.click(adv);
    expect(screen.getByLabelText(/hardcore/i)).toBeChecked();
  });

  it("Guided craft submits the recipe's rules", async () => {
    render(form());
    fireEvent.click(guided());
    fireEvent.click(screen.getByRole("button", { name: /creative build/i }));
    fireEvent.click(screen.getByRole("button", { name: /^name:/i }));
    fireEvent.change(screen.getByLabelText(/server name/i), { target: { value: "builds" } });
    fireEvent.click(screen.getByRole("button", { name: /craft server/i }));
    await waitFor(() => expect(createServerAction).toHaveBeenCalled());
    expect(entries(createServerAction.mock.calls[0][1] as FormData)).toMatchObject({
      hostname: "builds", type: "PAPER", levelType: "FLAT", gamemode: "creative", difficulty: "peaceful", hardcore: "",
    });
  });

  it("a picked modpack survives the switch", async () => {
    render(form());
    fireEvent.click(screen.getByRole("button", { name: /modpack/i }));
    fireEvent.change(screen.getByPlaceholderText("Search packs…"), { target: { value: "atm" } });
    fireEvent.click(await screen.findByText("All The Mods 10"));
    await waitFor(() => expect((document.querySelector('input[name="modpackVersion"]') as HTMLInputElement).value).toBe("v9"));
    fireEvent.click(guided());
    expect(screen.getByRole("button", { name: /^version:/i })).toHaveTextContent("All The Mods 10");
    expect((document.querySelector('input[name="modpackRef"]') as HTMLInputElement).value).toBe("proj-atm10");
  });

  // Final review I1: modpack mode with no pack used to submit and create Paper.
  it("modpack mode: Create stays disabled until a pack version is chosen", async () => {
    render(form());
    fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "packs" } });
    fireEvent.click(screen.getByRole("button", { name: /modpack/i }));
    expect(screen.getByRole("button", { name: /create server/i })).toBeDisabled();
    fireEvent.click(guided());
    expect(screen.getByText("Pick a modpack and its version.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /craft server/i })).toBeDisabled();
    fireEvent.click(classic());
    fireEvent.change(screen.getByPlaceholderText("Search packs…"), { target: { value: "atm" } });
    fireEvent.click(await screen.findByText("All The Mods 10"));
    await waitFor(() => expect(screen.getByRole("button", { name: /create server/i })).not.toBeDisabled());
  });

  it("the switch is a radiogroup, not buttons (keeps Classic's button queries unambiguous)", () => {
    render(form());
    expect(within(screen.getByRole("radiogroup", { name: /create mode/i })).getAllByRole("radio")).toHaveLength(2);
  });
});
