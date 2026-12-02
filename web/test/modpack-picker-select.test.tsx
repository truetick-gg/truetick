import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor, act } from "@testing-library/react";
import { ModpackPicker } from "@/components/ModpackPicker";

const hit = { platform: "MODRINTH", id: "proj-atm10", slug: "atm10", name: "All The Mods 10", downloads: 1 };
const searchModpacksAction = vi.hoisted(() => vi.fn(async (_q: string, _p: string) => ({ hits: [hit] })));
const getModpackVersionsAction = vi.hoisted(() => vi.fn(async (_p: string, _r: string) => ({
  versions: [{ id: "v2", name: "2.0", mcVersion: "1.21.1", loader: "neoforge" }, { id: "v1", name: "1.0", mcVersion: "1.21.1", loader: "neoforge" }],
})));
vi.mock("@/app/actions", () => ({ searchModpacksAction, getModpackVersionsAction }));

describe("ModpackPicker selection reporting", () => {
  beforeEach(() => { searchModpacksAction.mockClear(); getModpackVersionsAction.mockClear(); });

  it("reports pick, then the first version once versions load", async () => {
    const onSelect = vi.fn();
    render(<ModpackPicker cfEnabled={false} onSelect={onSelect} />);
    fireEvent.change(screen.getByPlaceholderText("Search packs…"), { target: { value: "atm" } });
    fireEvent.click(await screen.findByText("All The Mods 10"));
    expect(onSelect).toHaveBeenLastCalledWith({ platform: "MODRINTH", ref: "proj-atm10", version: "", title: "All The Mods 10" });
    await waitFor(() => expect(onSelect).toHaveBeenLastCalledWith({ platform: "MODRINTH", ref: "proj-atm10", version: "v2", title: "All The Mods 10" }));
  });

  it("a keystroke emits null synchronously", async () => {
    const onSelect = vi.fn();
    render(<ModpackPicker cfEnabled={false} onSelect={onSelect} />);
    const input = screen.getByPlaceholderText("Search packs…");
    fireEvent.change(input, { target: { value: "atm" } });
    fireEvent.click(await screen.findByText("All The Mods 10"));
    fireEvent.change(input, { target: { value: "other" } });
    expect(onSelect).toHaveBeenLastCalledWith(null);
  });

  // Final review C2: a version load still in flight when the user clears the
  // pick (new keystroke, platform switch) must not re-select the old pack.
  function deferVersions() {
    let release: () => void = () => {};
    const gate = new Promise<void>(r => { release = r; });
    getModpackVersionsAction.mockImplementationOnce(async () => {
      await gate;
      return { versions: [{ id: "v2", name: "2.0", mcVersion: "1.21.1", loader: "neoforge" }] };
    });
    return () => act(async () => { release(); await gate; await new Promise(r => setTimeout(r, 0)); });
  }

  it("a keystroke before the versions land keeps the selection cleared", async () => {
    const release = deferVersions();
    const onSelect = vi.fn();
    render(<ModpackPicker cfEnabled={false} onSelect={onSelect} />);
    const input = screen.getByPlaceholderText("Search packs…");
    fireEvent.change(input, { target: { value: "atm" } });
    fireEvent.click(await screen.findByText("All The Mods 10"));
    fireEvent.change(input, { target: { value: "other" } });
    expect(onSelect).toHaveBeenLastCalledWith(null);
    await release();
    expect(onSelect).toHaveBeenLastCalledWith(null);
    expect(screen.queryByText(/Selected:/)).toBeNull();
  });

  it("a platform switch before the versions land keeps the selection cleared", async () => {
    const release = deferVersions();
    const onSelect = vi.fn();
    render(<ModpackPicker cfEnabled onSelect={onSelect} />);
    fireEvent.change(screen.getByPlaceholderText("Search packs…"), { target: { value: "atm" } });
    fireEvent.click(await screen.findByText("All The Mods 10"));
    fireEvent.change(screen.getByRole("combobox", { name: /platform/i }), { target: { value: "CURSEFORGE" } });
    expect(onSelect).toHaveBeenLastCalledWith(null);
    await release();
    expect(onSelect).toHaveBeenLastCalledWith(null);
  });

  it("an unmounted picker never reports a late version load", async () => {
    const release = deferVersions();
    const onSelect = vi.fn();
    const { unmount } = render(<ModpackPicker cfEnabled={false} onSelect={onSelect} />);
    fireEvent.change(screen.getByPlaceholderText("Search packs…"), { target: { value: "atm" } });
    fireEvent.click(await screen.findByText("All The Mods 10"));
    const calls = onSelect.mock.calls.length;
    unmount();
    await release();
    expect(onSelect).toHaveBeenCalledTimes(calls);
  });

  it("renders no hidden inputs when a parent owns the selection", () => {
    const { container } = render(<ModpackPicker cfEnabled={false} onSelect={() => {}} />);
    expect(container.querySelector('input[type="hidden"]')).toBeNull();
  });

  it("keeps its own hidden inputs without onSelect (old behaviour)", () => {
    const { container } = render(<ModpackPicker cfEnabled={false} />);
    expect(container.querySelector('input[name="modpackRef"]')).not.toBeNull();
  });

  it("initialSelection restores the pack and its version without searching", async () => {
    const onSelect = vi.fn();
    render(<ModpackPicker cfEnabled={false} onSelect={onSelect} initialSelection={{ platform: "MODRINTH", ref: "proj-atm10", version: "v1", title: "All The Mods 10" }} />);
    expect(screen.getByText(/Selected:/)).toBeInTheDocument();
    expect(screen.getByText("All The Mods 10")).toBeInTheDocument();
    await waitFor(() => expect((screen.getByRole("combobox") as HTMLSelectElement).value).toBe("v1"));
    expect(searchModpacksAction).not.toHaveBeenCalled();
    expect(getModpackVersionsAction).toHaveBeenCalledWith("MODRINTH", "proj-atm10");
  });
});
