import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";

// Version pinning end to end through the real action module: @/lib/api is the
// only mock, so what ModsManager sends is what the control plane would get.
// projectnova (2026-09-24) is the case: Pixelmon's fix shipped as a beta, the
// unpinned install kept landing on the buggy release, and the panel had no way
// to choose.

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
}));
vi.mock("@/lib/api", () => {
  class ApiError extends Error {
    constructor(public status: number, msg: string) { super(msg); }
  }
  return {
    ApiError,
    getServer: vi.fn(async () => ({
      id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "",
      state: "hibernated", type: "NEOFORGE", version: "1.21.1",
    })),
    adminListServers: vi.fn(async () => []),
    addServerMod: vi.fn(async () => ({})),
    removeServerMod: vi.fn(async () => ({})),
    listModVersions: vi.fn(async () => ({ versions: [], partial: false })),
    searchProjects: vi.fn(async () => ({
      hits: [{ platform: "MODRINTH", id: "emotecraft", slug: "emotecraft", name: "Emotecraft", iconUrl: "", description: "" }],
      degraded: false,
    })),
    browseProjects: vi.fn(async () => ({ hits: [] })),
  };
});
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
const refresh = vi.fn();
vi.mock("next/navigation", () => ({ redirect: vi.fn(), useRouter: () => ({ refresh }) }));

import { addServerMod, listModVersions, ApiError } from "@/lib/api";
import { ModsManager, PRERELEASE_ONLY_MARKER } from "@/components/ModsManager";

const PIXELMON_BUILDS = [
  { id: "tY57GRtu", number: "9.4.1", type: "beta", publishedUnix: 1790000000 },
  { id: "LqFrsWa8", number: "9.3.16", type: "release", publishedUnix: 1777000000 },
];
const mods = [
  { source: "modrinth", projectId: "59ZceYlU", name: "Pixelmon", versionSpec: "" },
  { source: "upload", projectId: "mods/own.jar", name: "own.jar", versionSpec: "" },
];

function renderManager(rows = mods) {
  return render(<ModsManager serverId="s1" serverType="NEOFORGE" version="1.21.1" mods={rows} cfEnabled={false} canUpload />);
}
const optionTexts = (select: HTMLElement) => within(select).getAllByRole("option").map(o => o.textContent);

beforeEach(() => {
  vi.clearAllMocks();
  (listModVersions as ReturnType<typeof vi.fn>).mockResolvedValue({ versions: PIXELMON_BUILDS, partial: false });
});

describe("pinning an installed catalog mod", () => {
  it("offers Version on catalog rows only — an uploaded jar has no builds to choose", () => {
    renderManager();
    expect(screen.getAllByRole("button", { name: "Version" })).toHaveLength(1);
  });

  it("lists this server's builds, warns on a beta, and saves the pin through AddServerMod", async () => {
    renderManager();
    fireEvent.click(screen.getByRole("button", { name: "Version" }));
    const select = await screen.findByLabelText("Version of Pixelmon") as HTMLSelectElement;
    expect(listModVersions).toHaveBeenCalledWith("s1", "modrinth", "59ZceYlU", expect.anything());
    const options = within(select).getAllByRole("option").map(o => o.textContent);
    expect(options[0]).toBe("Latest release (not pinned)");
    expect(options[1]).toMatch(/^9\.4\.1 · beta · /);

    fireEvent.change(select, { target: { value: "tY57GRtu" } });
    expect(screen.getByText(/9\.4\.1 is marked beta by its author/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(addServerMod).toHaveBeenCalledWith(
      "s1", { source: "modrinth", projectId: "59ZceYlU", name: "Pixelmon", versionSpec: "tY57GRtu" }, expect.anything(),
    ));
    await waitFor(() => expect(refresh).toHaveBeenCalled());
  });

  it("does not claim anything about a release build", async () => {
    renderManager();
    fireEvent.click(screen.getByRole("button", { name: "Version" }));
    fireEvent.change(await screen.findByLabelText("Version of Pixelmon"), { target: { value: "LqFrsWa8" } });
    expect(screen.queryByText(/marked/)).toBeNull();
  });

  it("shows the API's refusal instead of closing", async () => {
    (addServerMod as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(400, JSON.stringify({ code: 9, message: "Pixelmon has no version \"x\" for NeoForge 1.21.1" })));
    renderManager();
    fireEvent.click(screen.getByRole("button", { name: "Version" }));
    fireEvent.change(await screen.findByLabelText("Version of Pixelmon"), { target: { value: "tY57GRtu" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText(/has no version "x" for NeoForge 1\.21\.1/)).toBeTruthy();
    expect(screen.getByLabelText("Version of Pixelmon")).toBeTruthy();
  });

  it("says so when the project has no builds for this server", async () => {
    (listModVersions as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ versions: [], partial: false });
    renderManager();
    fireEvent.click(screen.getByRole("button", { name: "Version" }));
    expect(await screen.findByText(/has no builds for this server's loader and Minecraft version/)).toBeTruthy();
  });
});

describe("adding a project that only has pre-releases", () => {
  it("turns the refusal into a version choice with no unpinned option", async () => {
    (addServerMod as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(400, JSON.stringify({
      code: 9, message: `Emotecraft has no stable build for NeoForge 1.21.1 — ${PRERELEASE_ONLY_MARKER}, so there is no latest release to install; to run one anyway, choose a specific version`,
    })));
    (listModVersions as ReturnType<typeof vi.fn>).mockResolvedValue({ versions: [{ id: "b1", number: "2.0-beta", type: "beta", publishedUnix: 0 }], partial: false });
    render(<ModsManager serverId="s1" serverType="NEOFORGE" version="1.21.1" mods={[]} cfEnabled={false} canUpload />);
    await waitFor(() => {}); // ModCatalog's on-mount browse
    fireEvent.change(screen.getByPlaceholderText(/^Search/), { target: { value: "emotecraft" } });
    // the search box debounces on a real timer (see mod-add-error-message.test.tsx)
    // enabled, not just present: the hits paint while ModCatalog is still busy,
    // and a click on the disabled Add is dropped (CI flake, 2026-09-25)
    await waitFor(() => expect(screen.getByRole("button", { name: "Add" })).toBeEnabled(), { timeout: 5000 });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));

    const select = await screen.findByLabelText("Version of Emotecraft") as HTMLSelectElement;
    expect(within(select).queryByText(/not pinned/i)).toBeNull();
    expect(select.value).toBe("b1"); // newest build preselected, not an option that cannot start
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(addServerMod).toHaveBeenLastCalledWith(
      "s1", { source: "modrinth", projectId: "emotecraft", name: "Emotecraft", versionSpec: "b1" }, expect.anything(),
    ));
  });
});

describe("picker edge cases (branch review)", () => {
  // M3: a pin stored by version number is the listed build, shown once.
  it("matches a pin by number to its listed build instead of listing it twice", async () => {
    renderManager([{ source: "modrinth", projectId: "59ZceYlU", name: "Pixelmon", versionSpec: "9.3.16" }]);
    fireEvent.click(screen.getByRole("button", { name: "Version" }));
    const select = await screen.findByLabelText("Version of Pixelmon") as HTMLSelectElement;
    await waitFor(() => expect(select.value).toBe("LqFrsWa8"));
    expect(optionTexts(select).filter(t => t?.startsWith("9.3.16"))).toHaveLength(1);
    expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
  });

  // M3: a pin that is not listed stays selectable, says so, and survives
  // looking at another option.
  it("keeps an unlisted pin as an option and explains it", async () => {
    renderManager([{ source: "modrinth", projectId: "59ZceYlU", name: "Pixelmon", versionSpec: "OLDBUILD" }]);
    fireEvent.click(screen.getByRole("button", { name: "Version" }));
    const select = await screen.findByLabelText("Version of Pixelmon") as HTMLSelectElement;
    expect(select.value).toBe("OLDBUILD");
    expect(screen.getByText(/OLDBUILD is pinned but not among the builds listed/)).toBeTruthy();
    fireEvent.change(select, { target: { value: "tY57GRtu" } });
    expect(optionTexts(select)).toContain("OLDBUILD (pinned, not listed)");
  });

  // M2: on Modrinth, "not pinned" means the latest release — not offered when
  // there is none.
  it("does not offer 'not pinned' on Modrinth when every build is a pre-release", async () => {
    (listModVersions as ReturnType<typeof vi.fn>).mockResolvedValue({ versions: [PIXELMON_BUILDS[0]], partial: false });
    renderManager();
    fireEvent.click(screen.getByRole("button", { name: "Version" }));
    const select = await screen.findByLabelText("Version of Pixelmon") as HTMLSelectElement;
    expect(optionTexts(select).some(t => /not pinned/i.test(t ?? ""))).toBe(false);
    await waitFor(() => expect(select.value).toBe("tY57GRtu"));
  });

  it("says when the list is only the newest part", async () => {
    (listModVersions as ReturnType<typeof vi.fn>).mockResolvedValue({ versions: PIXELMON_BUILDS, partial: true });
    renderManager();
    fireEvent.click(screen.getByRole("button", { name: "Version" }));
    expect(await screen.findByText(/has more files for this Minecraft version than were read/)).toBeTruthy();
  });

  // M1: the pinned-add picker belongs to its refusal; a later, different error
  // does not carry it.
  it("drops the pre-release picker when another error replaces the refusal", async () => {
    (addServerMod as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(400, JSON.stringify({
      code: 9, message: `Emotecraft has no stable build for NeoForge 1.21.1 — ${PRERELEASE_ONLY_MARKER}, so there is no latest release to install; to run one anyway, choose a specific version`,
    })));
    const { container } = render(<ModsManager serverId="s1" serverType="NEOFORGE" version="1.21.1" mods={[]} cfEnabled={false} canUpload />);
    await waitFor(() => {});
    fireEvent.change(screen.getByPlaceholderText(/^Search/), { target: { value: "emotecraft" } });
    // enabled, not just present: the hits paint while ModCatalog is still busy,
    // and a click on the disabled Add is dropped (CI flake, 2026-09-25)
    await waitFor(() => expect(screen.getByRole("button", { name: "Add" })).toBeEnabled(), { timeout: 5000 });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    await screen.findByLabelText("Version of Emotecraft");

    // a different error: the uploader refusing a non-jar
    const input = container.querySelector('input[type="file"]') as HTMLInputElement;
    fireEvent.change(input, { target: { files: [new File(["x"], "notes.txt")] } });
    expect(await screen.findByText(/only takes \.jar files/)).toBeTruthy();
    expect(screen.queryByLabelText("Version of Emotecraft")).toBeNull();
  });
});
