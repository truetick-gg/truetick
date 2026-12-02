import { describe, expect, it, vi, beforeEach } from "vitest";

vi.mock("server-only", () => ({}));

beforeEach(() => {
  vi.resetModules();
  vi.unstubAllGlobals();
});

function stubFetch(payload: unknown) {
  const fn = vi.fn().mockResolvedValue({ ok: true, json: async () => payload, text: async () => "" });
  vi.stubGlobal("fetch", fn);
  return fn;
}

describe("mods & catalog api client", () => {
  it("searchModpacks maps hits and coerces downloads", async () => {
    const fetchMock = stubFetch({
      hits: [{ platform: "MODRINTH", id: "abc", slug: "adrenaline", name: "Adrenaline", iconUrl: "i", description: "d", downloads: "12345" }],
    });
    const { searchModpacks } = await import("@/lib/api");
    const hits = await searchModpacks("adren", "MODRINTH");
    expect(hits).toEqual([{ platform: "MODRINTH", id: "abc", slug: "adrenaline", name: "Adrenaline", iconUrl: "i", description: "d", downloads: 12345 }]);
    expect(String(fetchMock.mock.calls[0][0])).toContain("/v1/catalog/modpacks?");
  });

  it("listServerMods maps entries", async () => {
    stubFetch({ mods: [{ source: "modrinth", projectId: "sodium", name: "Sodium", versionSpec: "" }] });
    const { listServerMods } = await import("@/lib/api");
    const mods = await listServerMods("s1", { account: "owner1", userId: "user-1" });
    expect(mods).toEqual([{ source: "modrinth", projectId: "sodium", name: "Sodium", versionSpec: "" }]);
  });

  it("listServerMods carries the install verdict and its checked-at timestamp", async () => {
    stubFetch({
      mods: [{ source: "modrinth", projectId: "emotecraft", name: "Emotecraft", versionSpec: "", installState: "prerelease_only", checkedAtUnix: "1756000000" }],
    });
    const { listServerMods } = await import("@/lib/api");
    const mods = await listServerMods("s1", { account: "owner1", userId: "user-1" });
    expect(mods[0].installState).toBe("prerelease_only");
    expect(mods[0].checkedAtUnix).toBe(1756000000);
  });

  it("listServerMods leaves a never-checked entry's verdict fields undefined, not a falsy 0/empty string", async () => {
    // The wire's zero value (installState: "", checkedAtUnix: "0", or the
    // field omitted entirely) must not render as a real timestamp/date.
    stubFetch({ mods: [{ source: "modrinth", projectId: "sodium", name: "Sodium", versionSpec: "", installState: "", checkedAtUnix: "0" }] });
    const { listServerMods } = await import("@/lib/api");
    const mods = await listServerMods("s1", { account: "owner1", userId: "user-1" });
    expect(mods[0].installState).toBeUndefined();
    expect(mods[0].checkedAtUnix).toBeUndefined();
  });

  it("toServer carries modpack fields", async () => {
    stubFetch({ id: "s1", hostname: "h", container: "c", addr: "", state: "installing",
      modpackPlatform: "MODRINTH", modpackRef: "adrenaline", modpackVersion: "v1", installError: "" });
    const { getServer } = await import("@/lib/api");
    const s = await getServer("s1", { account: "owner1", userId: "user-1" });
    expect(s.modpackPlatform).toBe("MODRINTH");
    expect(s.state).toBe("installing");
  });
});

describe("pinned build label", () => {
  it("listServerMods carries versionLabel when the API sends one", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({
      mods: [{ source: "modrinth", projectId: "59ZceYlU", name: "Pixelmon", versionSpec: "tY57GRtu", versionLabel: "9.4.1" }],
    }), { status: 200 })));
    const { listServerMods } = await import("@/lib/api");
    const mods = await listServerMods("s1", { account: "owner1", userId: "user-1" });
    expect(mods[0].versionLabel).toBe("9.4.1");
    expect(mods[0].versionSpec).toBe("tY57GRtu");
  });
});
