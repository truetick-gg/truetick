import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("server-only", () => ({}));

vi.mock("next/navigation", () => ({
  notFound: vi.fn(() => {
    throw new Error("notFound");
  }),
}));

vi.mock("@/app/actions", () => ({
  approveDeviceCodeAction: vi.fn(),
  approveAppDeviceAction: vi.fn(),
  denyAppDeviceAction: vi.fn(),
}));

vi.mock("@/lib/api", () => ({
  getDeviceGrant: vi.fn(),
  ApiError: class ApiError extends Error { constructor(public status: number, m: string) { super(m); } },
}));

vi.mock("@/lib/ratelimit", () => ({
  rateLimit: vi.fn(() => ({ ok: true, retryAfterMs: 0 })),
}));

let session = {
  accountId: "acc1", email: "member@x.com", role: "user", emailVerified: true,
  sessionEpoch: 0, userId: "u1", memberRole: "member",
};
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => session),
}));

import CliAuthPage from "@/app/dashboard/cli-auth/page";
import { getDeviceGrant, ApiError } from "@/lib/api";

function sp(code?: string) {
  return Promise.resolve(code === undefined ? {} : { code });
}

describe("dashboard/cli-auth page (ADR-0084)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    session = {
      accountId: "acc1", email: "member@x.com", role: "user", emailVerified: true,
      sessionEpoch: 0, userId: "u1", memberRole: "member",
    };
  });

  it("a malformed code renders an honest message, no API call, for any role", async () => {
    const el = await CliAuthPage({ searchParams: sp("!!!!") });
    render(el);
    expect(screen.getByText(/doesn.t look right/i)).toBeInTheDocument();
    expect(getDeviceGrant).not.toHaveBeenCalled();
  });

  // Fix round 1 item 6: ruling #3 says the owner's manual-entry CLI flow must
  // not dead-end just because the URL's code didn't survive normalization.
  it("a malformed code still offers the owner the manual-entry CLI form under the message", async () => {
    session.memberRole = "owner";
    const el = await CliAuthPage({ searchParams: sp("!!!!") });
    render(el);
    expect(screen.getByText(/doesn.t look right/i)).toBeInTheDocument();
    expect(screen.getByText("Authorize CLI Device")).toBeInTheDocument();
    expect(getDeviceGrant).not.toHaveBeenCalled();
  });

  it("a malformed code does NOT offer the manual-entry form to a non-owner", async () => {
    const el = await CliAuthPage({ searchParams: sp("!!!!") });
    render(el);
    expect(screen.queryByText("Authorize CLI Device")).toBeNull();
  });

  it("a valid app-grant code shows the consent screen to a non-owner member", async () => {
    (getDeviceGrant as ReturnType<typeof vi.fn>).mockResolvedValue({ clientId: "dev-demo", clientName: "Demo Launcher", homepageUrl: "", scopes: ["servers:list"] });
    const el = await CliAuthPage({ searchParams: sp("ABCD-1234") });
    render(el);
    expect(screen.getByText("Sign in to Demo Launcher")).toBeInTheDocument();
    expect(getDeviceGrant).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "ABCD-1234");
  });

  it("normalizes a scruffy code before the lookup (lowercase, no hyphen)", async () => {
    (getDeviceGrant as ReturnType<typeof vi.fn>).mockResolvedValue({ clientId: "dev-demo", clientName: "Demo Launcher", homepageUrl: "", scopes: [] });
    await CliAuthPage({ searchParams: sp("abcd1234") });
    expect(getDeviceGrant).toHaveBeenCalledWith({ account: "acc1", userId: "u1" }, "ABCD-1234");
  });

  it("a CLI code (empty clientId) falls through to notFound() for a non-owner", async () => {
    (getDeviceGrant as ReturnType<typeof vi.fn>).mockResolvedValue({ clientId: "", clientName: "", homepageUrl: "", scopes: [] });
    await expect(CliAuthPage({ searchParams: sp("ABCD-1234") })).rejects.toThrow("notFound");
  });

  it("a CLI code (empty clientId) renders CliAuthPanel for the owner", async () => {
    session.memberRole = "owner";
    (getDeviceGrant as ReturnType<typeof vi.fn>).mockResolvedValue({ clientId: "", clientName: "", homepageUrl: "", scopes: [] });
    const el = await CliAuthPage({ searchParams: sp("ABCD-1234") });
    render(el);
    expect(screen.getByText("Authorize CLI Device")).toBeInTheDocument();
  });

  it("a non-404 lookup failure falls through to the CLI branch (owner-gated) like a CLI code", async () => {
    (getDeviceGrant as ReturnType<typeof vi.fn>).mockRejectedValue(new Error("connection reset"));
    await expect(CliAuthPage({ searchParams: sp("ABCD-1234") })).rejects.toThrow("notFound");
  });

  // Fix round 1 item 7: a CONFIRMED 404 (the code genuinely doesn't exist —
  // expired, already used, never valid) must not read as "you lack
  // permission" (notFound()) to a non-owner who followed a dead app link.
  it("a confirmed 404 renders an honest 'expired or used' message for a non-owner, not notFound()", async () => {
    (getDeviceGrant as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(404, "not found"));
    const el = await CliAuthPage({ searchParams: sp("ABCD-1234") });
    render(el);
    expect(screen.getByText(/expired or was already used/i)).toBeInTheDocument();
  });

  it("a confirmed 404 still falls through to the CLI branch for the owner (ruling #3)", async () => {
    session.memberRole = "owner";
    (getDeviceGrant as ReturnType<typeof vi.fn>).mockRejectedValue(new ApiError(404, "not found"));
    const el = await CliAuthPage({ searchParams: sp("ABCD-1234") });
    render(el);
    expect(screen.getByText("Authorize CLI Device")).toBeInTheDocument();
  });

  it("no code at all: owner sees the manual-entry CLI form", async () => {
    session.memberRole = "owner";
    const el = await CliAuthPage({ searchParams: sp() });
    render(el);
    expect(screen.getByText("Authorize CLI Device")).toBeInTheDocument();
    expect(getDeviceGrant).not.toHaveBeenCalled();
  });

  it("no code at all: non-owner hits notFound()", async () => {
    await expect(CliAuthPage({ searchParams: sp() })).rejects.toThrow("notFound");
  });

  it("an over-budget lookup renders an honest throttle message instead of calling the API", async () => {
    const rl = await import("@/lib/ratelimit");
    (rl.rateLimit as ReturnType<typeof vi.fn>).mockReturnValueOnce({ ok: false, retryAfterMs: 1000 });
    const el = await CliAuthPage({ searchParams: sp("ABCD-1234") });
    render(el);
    // Fix round 1 item 8: identical wording to the actions' own throttle message.
    expect(screen.getByText("Too many attempts. Try again in a few minutes.")).toBeInTheDocument();
    expect(getDeviceGrant).not.toHaveBeenCalled();
  });
});
