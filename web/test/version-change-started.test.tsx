import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor, act } from "@testing-library/react";

// R-N4 B8: a version change snapshots the server's files first ("Before
// version change", 72 hours). On a large server that outlasts the request: the
// API answers 504 and finishes on its own. The panel says it started — not
// "Could not change version", which was false — and the Audit tab has how it
// ended. A wait the panel itself gave up on (408) is not called a failure
// either.

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "a@b.c", role: "user", emailVerified: true, userId: "u1",
  })),
}));
const api = {
  getServer: vi.fn(async () => ({ id: "s1", accountId: "acc1", hostname: "h", container: "c", addr: "", state: "hibernated" })),
  updateServerVersion: vi.fn(),
  adminListServers: vi.fn(async () => []),
  adminSetServerVersion: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, msg: string) { super(msg); } },
};
vi.mock("@/lib/api", () => api);
vi.mock("next/cache", () => ({ revalidatePath: vi.fn() }));
vi.mock("next/headers", () => ({ cookies: vi.fn(async () => ({ get: vi.fn(), set: vi.fn() })) }));
vi.mock("next/navigation", () => ({ redirect: vi.fn(), useRouter: () => ({ refresh: vi.fn() }) }));

describe("updateServerVersionAction", () => {
  beforeEach(() => vi.clearAllMocks());

  it("reports a change still saving the files as started", async () => {
    api.updateServerVersion.mockRejectedValueOnce(new api.ApiError(504, JSON.stringify({ code: 4, message: "version change still running; the server will be usable once it finishes" })));
    const { updateServerVersionAction } = await import("@/app/actions");
    expect(await updateServerVersionAction("s1", "PAPER", "1.21.4")).toEqual({ pending: true });
  });

  it("does not call a change the panel stopped waiting for a failure", async () => {
    api.updateServerVersion.mockRejectedValueOnce(new api.ApiError(408, "timeout"));
    const { updateServerVersionAction } = await import("@/app/actions");
    const r = await updateServerVersionAction("s1", "PAPER", "1.21.4");
    expect(r.error).toMatch(/may still be running/);
    expect(r.error).toMatch(/Audit tab/);
  });

  it("still passes the API's refusal through", async () => {
    api.updateServerVersion.mockRejectedValueOnce(new api.ApiError(400, JSON.stringify({ code: 9, message: "could not take the safety snapshot of the current files before changing the version — nothing was changed; try again" })));
    const { updateServerVersionAction } = await import("@/app/actions");
    expect((await updateServerVersionAction("s1", "PAPER", "1.21.4")).error).toMatch(/nothing was changed/);
  });
});

describe("adminSetVersionAction", () => {
  it("reports a change still saving the files as started, not as an error", async () => {
    const { requireSession } = await import("@/lib/session");
    (requireSession as ReturnType<typeof vi.fn>).mockResolvedValueOnce({ accountId: "adm", email: "a@b.c", role: "admin", emailVerified: true, userId: "u9" });
    api.adminSetServerVersion.mockRejectedValueOnce(new api.ApiError(504, JSON.stringify({ code: 4, message: "version change still running; the server will be usable once it finishes" })));
    const { adminSetVersionAction } = await import("@/app/actions");
    expect(await adminSetVersionAction("s1", "PAPER", "1.21.4")).toEqual({ pending: true });
  });
});

describe("VersionChange", () => {
  it("shows a change still saving the files as started", async () => {
    vi.resetModules();
    vi.doMock("@/app/actions", () => ({ updateServerVersionAction: vi.fn(async () => ({ pending: true })) }));
    const { VersionChange } = await import("@/components/VersionChange");
    const { ConfirmProvider } = await import("@/components/ui");
    render(
      <ConfirmProvider>
        <VersionChange id="s1" type="PAPER" version="1.21.4" blocked={false} modpackManaged={false} versions={["1.21.5", "1.21.4"]} />
      </ConfirmProvider>,
    );
    fireEvent.change(screen.getAllByRole("combobox")[1], { target: { value: "1.21.5" } });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /apply/i }));
    });
    await waitFor(() => expect(screen.getByText(/^Version change started/)).toBeInTheDocument());
    expect(screen.queryByText(/Saved\. Applies on next start/)).toBeNull();
    vi.doUnmock("@/app/actions");
  });
});
