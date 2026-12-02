import { describe, it, expect, vi, beforeEach } from "vitest";

// `@/app/actions` imports `@/lib/api` which starts with `import "server-only"` —
// stub that guard so the module loads under vitest (pattern mirrors
// backup-actions.test.ts / file-mutation-actions.test.ts).
vi.mock("server-only", () => ({}));

vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true,
  })),
}));

// Mock the api module: control getServer so the private ownedServer() gate in
// actions.ts resolves (there is no exported `ownedServer` to mock directly —
// it's an internal ownership check, same as backup-actions.test.ts), and
// track browseProjects calls.
const api = {
  getServer: vi.fn(async () => ({
    id: "srv1", accountId: "acc1", hostname: "h", container: "c", addr: "",
    state: "stopped", type: "PAPER", version: "1.21",
  })),
  adminListServers: vi.fn(async () => []),
  browseProjects: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, msg = "") { super(msg); } },
};
vi.mock("@/lib/api", () => api);

vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));

describe("browseProjectsAction", () => {
  beforeEach(() => vi.clearAllMocks());

  // The whole point of browse: no query at all. searchProjectsAction bails on
  // anything shorter than two characters, which is exactly what made the empty
  // box an empty screen — browse must not inherit that guard.
  it("asks upstream with no query and an empty category", async () => {
    api.browseProjects.mockResolvedValue({
      hits: [{ platform: "MODRINTH", id: "chunky", slug: "chunky", name: "Chunky", usedHere: true }],
    });
    const { browseProjectsAction } = await import("@/app/actions");

    const r = await browseProjectsAction("srv1", "", "MODRINTH");

    expect(r.hits?.[0].usedHere).toBe(true);
    expect(api.browseProjects).toHaveBeenCalledWith("", "MODRINTH", "PAPER", "1.21");
  });

  it("names Modrinth when browse fails instead of a blanket error", async () => {
    api.browseProjects.mockRejectedValue(new Error("boom"));
    const { browseProjectsAction } = await import("@/app/actions");

    const r = await browseProjectsAction("srv1", "management", "MODRINTH");

    expect(r.hits).toBeUndefined();
    expect(r.error).toMatch(/Modrinth/);
  });
});
