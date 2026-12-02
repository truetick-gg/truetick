import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { CreateServerForm } from "@/components/CreateServerForm";
import type { Region } from "@/lib/api";

const createServerAction = vi.hoisted(() => vi.fn(async (_prev: unknown, _form: FormData) => ""));
vi.mock("@/app/actions", () => ({
  createServerAction,
  searchModpacksAction: async () => ({ hits: [] }),
  getModpackVersionsAction: async () => ({ versions: [] }),
  waitlistStatusAction: async () => ({ onList: false, position: 0, region: "na" }),
  joinFreeWaitlistAction: async () => ({}),
}));

const cap = { coresUsable: 4, coresUsed: 0, ramUsableMb: 16384, ramUsedMb: 0, activeServers: 0, cpusPerServer: 1, maxServersPerAccount: 5, diskFreeMb: 0, diskTotalMb: 0, cpuTiers: [] };
const na: Region = { region: "na", label: "North America", available: true, capacity: cap, freeAvailable: true };
const advanced = () => screen.getByRole("button", { name: /world & advanced/i });

describe("Classic — rules in World & advanced", () => {
  beforeEach(() => createServerAction.mockClear());

  it("offers game mode, difficulty and hardcore; submits them; counts what's set", async () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[na]} />);
    fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "survival" } });
    fireEvent.click(advanced());
    fireEvent.change(screen.getByLabelText(/game mode/i), { target: { value: "creative" } });
    expect(screen.getByLabelText(/hardcore/i)).toHaveAccessibleDescription(/one life, difficulty locked to Hard/);
    fireEvent.click(screen.getByLabelText(/hardcore/i));
    expect((screen.getByLabelText(/difficulty/i) as HTMLSelectElement).value).toBe("hard");
    expect((screen.getByLabelText(/difficulty/i) as HTMLSelectElement).disabled).toBe(true);
    expect(advanced()).toHaveTextContent("· 3 set");
    fireEvent.click(screen.getByRole("button", { name: /create server/i }));
    await waitFor(() => expect(createServerAction).toHaveBeenCalled());
    const form = createServerAction.mock.calls[0][1] as FormData;
    expect(form.get("gamemode")).toBe("creative");
    expect(form.get("difficulty")).toBe("hard");
    expect(form.get("hardcore")).toBe("true");
    expect(form.get("pvp")).toBeNull();
  });

  it("proxy hides the rules fields and submits none", async () => {
    render(<CreateServerForm cap={cap} cfEnabled={false} regions={[na]} />);
    fireEvent.change(screen.getByLabelText(/hostname/i), { target: { value: "hub" } });
    fireEvent.click(screen.getByRole("button", { name: /proxy/i }));
    fireEvent.click(advanced());
    expect(screen.queryByLabelText(/game mode/i)).toBeNull();
    // A proxy has no world of its own (derive().locks.world) — Seed/World type
    // must not be offered either, since draftFields() never submits them for
    // a proxy (review fix round 1: they were rendered and counted in setCount
    // but silently dropped from the submitted FormData).
    expect(screen.queryByLabelText(/seed/i)).toBeNull();
    expect(screen.queryByLabelText(/world type/i)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /create server/i }));
    await waitFor(() => expect(createServerAction).toHaveBeenCalled());
    const form = createServerAction.mock.calls[0][1] as FormData;
    expect(form.get("type")).toBe("VELOCITY");
    expect(form.get("gamemode")).toBeNull();
  });

  it("exactly one input per submitted name (no duplicate hidden fields)", () => {
    const { container } = render(<CreateServerForm cap={cap} cfEnabled={false} regions={[na]} />);
    for (const n of ["plan", "region", "ramMb", "hostname", "type", "version"]) {
      expect(container.querySelectorAll(`[name="${n}"]`).length).toBe(1);
    }
  });
});
