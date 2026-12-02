import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

// The seam this file exists for: ADR-0062's gate writes a specific reason
// ("spark has no build for PAPER 1.21.11 — installing it would stop this
// server from starting"), grpc-gateway carries it in the error body, and the
// panel used to throw it away one hop from the screen — answering every 400
// with "This server type can't take that", a false statement about WHICH thing
// failed when the truth was "the upstream has no build for your version".
//
// So the assertion runs end to end through the real action module: mocked
// @/lib/api rejects with a real ApiError carrying a real gateway body, the real
// addServerModAction handles it, and ModsManager renders whatever came out.
// Mocking the action itself would test the mock.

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
      state: "hibernated", type: "PAPER", version: "1.21.11",
    })),
    adminListServers: vi.fn(async () => []),
    addServerMod: vi.fn(async () => ({})),
    removeServerMod: vi.fn(async () => ({})),
    searchProjects: vi.fn(async () => ({
      hits: [{ platform: "MODRINTH", id: "spark", slug: "spark", name: "spark", iconUrl: "", description: "profiler" }],
      degraded: false,
    })),
    // ModCatalog's on-mount browse effect (Task 6) calls this through the real
    // action module even though this file's tests never exercise browse
    // directly. Without a mock here the mount effect throws, the action
    // swallows it, and ModsManager renders the "Modrinth didn't answer" error
    // block for the whole test — masking the gate-message assertions below
    // behind an error state the test never intended to put on screen.
    browseProjects: vi.fn(async () => ({ hits: [] })),
  };
});

vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn(), useRouter: () => ({ refresh: vi.fn() }) }));

import { addServerModAction } from "@/app/actions";
import { addServerMod, ApiError } from "@/lib/api";
import { ModsManager } from "@/components/ModsManager";

// What grpc-gateway actually puts on the wire for a FailedPrecondition: the
// status body is JSON, and `message` is the sentence internal/api wrote.
const GATE_MESSAGE = "spark has no build for PAPER 1.21.11 — installing it would stop this server from starting";
const gatewayBody = (code: number, message: string) => JSON.stringify({ code, message, details: [] });

beforeEach(() => {
  vi.clearAllMocks();
});

describe("addServerModAction surfaces the API's own reason", () => {
  it("uses the gateway message for a 400 (FailedPrecondition)", async () => {
    (addServerMod as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new ApiError(400, gatewayBody(9, GATE_MESSAGE)),
    );
    const r = await addServerModAction("s1", { source: "modrinth", projectId: "spark", name: "Spark" });
    expect(r.error).toBe(GATE_MESSAGE);
  });

  // Unavailable -> 503. This is the fail-closed path: the customer must be told
  // we could not check and that retrying is the move, not "your server type
  // can't take that".
  it("uses the gateway message for a 503 (Unavailable)", async () => {
    const msg = "could not check compatibility right now — try again in a minute";
    (addServerMod as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new ApiError(503, gatewayBody(14, msg)),
    );
    const r = await addServerModAction("s1", { source: "modrinth", projectId: "spark" });
    expect(r.error).toBe(msg);
  });

  // NotFound -> 404 (the gate's ErrNotFound mapping).
  it("uses the gateway message for a 404 (NotFound)", async () => {
    const msg = "nosuchthing was not found on modrinth";
    (addServerMod as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new ApiError(404, gatewayBody(5, msg)),
    );
    const r = await addServerModAction("s1", { source: "modrinth", projectId: "nosuchthing" });
    expect(r.error).toBe(msg);
  });

  // No usable message in the body (an empty message, a non-JSON proxy error
  // page): the generic fallback stands rather than an empty red line.
  it("falls back to a generic message when the body carries none", async () => {
    (addServerMod as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(400, "<html>502 Bad Gateway</html>"));
    const r = await addServerModAction("s1", { source: "modrinth", projectId: "spark" });
    expect(r.error).toBeTruthy();
    expect(r.error).not.toContain("<html>");
  });
});

describe("ModsManager renders the API's reason, not a generic one", () => {
  it("puts the gate's sentence on screen when an add is refused", async () => {
    (addServerMod as ReturnType<typeof vi.fn>).mockRejectedValueOnce(
      new ApiError(400, gatewayBody(9, GATE_MESSAGE)),
    );
    render(<ModsManager serverId="s1" serverType="PAPER" mods={[]} cfEnabled={false} canUpload={true} />);

    // Let ModCatalog's on-mount browse settle before asserting anything else.
    // Guards against the exact defect this file had: without a browseProjects
    // mock, that browse throws, and the whole component sits in the
    // "Modrinth didn't answer" error block regardless of what happens below.
    // The gate-message assertions further down asserted only on unrelated
    // text, so they kept passing while silently exercising that wrong state.
    await waitFor(() => {});
    expect(screen.queryByText(/Modrinth didn't answer/i)).toBeNull();

    fireEvent.change(screen.getByPlaceholderText(/^Search/), { target: { value: "spark" } });
    // The search box debounces on a real 350ms timer before it calls
    // searchProjectsAction. waitFor's 1000ms default is normally plenty of
    // margin, but under full-suite parallel load (many vitest workers
    // contending for the CPU) that margin has been observed to run out —
    // the known flake here (passes in isolation, intermittently fails under
    // full-suite load). A generous explicit timeout buys back that margin
    // without resorting to fake timers, which this file deliberately avoids
    // so the debounce itself stays exercised for real.
    // Wait for the button to be ENABLED, not just present: ModCatalog paints
    // the hits while its search transition is still pending (busy), and a
    // click on the disabled Add is dropped — no add, no gate message. Same
    // wait as mod-catalog.test.tsx.
    await waitFor(() => expect(screen.getByRole("button", { name: "Add" })).toBeEnabled(), { timeout: 5000 });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));

    // Same full-suite-load margin as the Add button above: this waitFor timed
    // out at ~1.4 s in CI (develop 47dba690) with the default 1000 ms.
    await waitFor(() => expect(screen.getByText(GATE_MESSAGE)).toBeInTheDocument(), { timeout: 5000 });
    expect(screen.queryByText(/This server type can't take that/i)).toBeNull();
  });
});
