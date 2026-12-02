import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

// Task 10 (ADR-0077): the "limited" member's own panel must never offer an
// action the API will refuse for that role, and must never fetch (or render)
// data it isn't allowed to read. Owner-only routes (wallet/members/api-keys/
// cli-auth) already 404 a non-owner — nothing to add there. What's covered
// here:
//   1. dashboard/page.tsx's empty state (ServersEmptyOrList) doesn't invite
//      server creation for this role.
//   2. servers/[id]/page.tsx's fetch/render gating, via the small pure
//      functions it was extracted into (web/lib/limitedMemberView.ts) — that
//      page is an async Server Component and can't be rendered directly in
//      vitest (see web/lib/moveOffer.ts's own doc comment for the same
//      precedent on this exact file).
// The profile/page.tsx Discord-link-status honesty fix (a defect this task
// also covers, not role-scoped the same way) has its own two test files,
// mirroring the existing wallet-denial pair: test/profile-page-discord-
// denied.test.ts (page wiring) and test/profile-discord-permission.test.tsx
// (IntegrationsPane rendering) — kept separate because vi.mock is hoisted
// file-wide, and this file's @/lib/api / @/lib/session stay real (only
// server-only/next-navigation need stubbing), which would conflict with the
// fixed fake session/api those two files need.

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

describe("dashboard/page.tsx — ServersEmptyOrList (limited member sees no create action)", () => {
  it("does not offer server creation to a limited member", async () => {
    const { ServersEmptyOrList } = await import("@/components/dashboard/ServersEmptyOrList");
    render(<ServersEmptyOrList servers={[]} canCreate={false} />);
    expect(screen.queryByText(/create your first server/i)).toBeNull();
    expect(screen.getByText(/ask the account owner/i)).toBeTruthy();
  });

  it("still offers it to a member", async () => {
    const { ServersEmptyOrList } = await import("@/components/dashboard/ServersEmptyOrList");
    render(<ServersEmptyOrList servers={[]} canCreate={true} />);
    expect(screen.getByText(/create your first server/i)).toBeTruthy();
  });

  it("hides the 'New server' action on the non-empty list too, without touching the owner/member view", async () => {
    const { ServersEmptyOrList } = await import("@/components/dashboard/ServersEmptyOrList");
    const servers = [{ id: "s1", hostname: "smp", state: "hibernated", ramMb: 2048 }] as any;

    const { unmount } = render(<ServersEmptyOrList servers={servers} canCreate={false} />);
    expect(screen.queryByText(/new server/i)).toBeNull();
    unmount();

    render(<ServersEmptyOrList servers={servers} canCreate={true} />);
    expect(screen.getByText(/new server/i)).toBeTruthy();
  });
});

describe("web/lib/limitedMemberView.ts — ownerScopedFetch", () => {
  it("skips the fetch for a limited member and resolves null", async () => {
    const { ownerScopedFetch } = await import("@/lib/limitedMemberView");
    const fetcher = vi.fn(async () => ({ ok: true }));
    const result = await ownerScopedFetch("limited", fetcher);
    expect(fetcher).not.toHaveBeenCalled();
    expect(result).toBeNull();
  });

  it("still fetches for a member", async () => {
    const { ownerScopedFetch } = await import("@/lib/limitedMemberView");
    const fetcher = vi.fn(async () => ({ ok: true }));
    const result = await ownerScopedFetch("member", fetcher);
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(result).toEqual({ ok: true });
  });

  it("still fetches for an owner", async () => {
    const { ownerScopedFetch } = await import("@/lib/limitedMemberView");
    const fetcher = vi.fn(async () => ({ ok: true }));
    await ownerScopedFetch("owner", fetcher);
    expect(fetcher).toHaveBeenCalledTimes(1);
  });
});

describe("web/lib/limitedMemberView.ts — showsNetworkTab", () => {
  it("hides the Network tab from a limited viewer of a proxy server", async () => {
    const { showsNetworkTab } = await import("@/lib/limitedMemberView");
    expect(showsNetworkTab(true, "limited")).toBe(false);
  });

  it("shows the Network tab to a member viewing a proxy server", async () => {
    const { showsNetworkTab } = await import("@/lib/limitedMemberView");
    expect(showsNetworkTab(true, "member")).toBe(true);
  });

  it("shows the Network tab to an owner viewing a proxy server", async () => {
    const { showsNetworkTab } = await import("@/lib/limitedMemberView");
    expect(showsNetworkTab(true, "owner")).toBe(true);
  });

  it("never shows it on a non-proxy server, regardless of role", async () => {
    const { showsNetworkTab } = await import("@/lib/limitedMemberView");
    expect(showsNetworkTab(false, "owner")).toBe(false);
    expect(showsNetworkTab(false, "limited")).toBe(false);
  });
});

// Review round 2, Important #1: GetFreeUsage (requireMemberOf(..., "member"))
// refuses a "limited" caller exactly like GetWallet/GetAccountLimits/
// ListNetworks, and the server-detail page fired it unconditionally for any
// free-plan server regardless of role. Pins the combined (plan, role) gate
// the same shape as showsNetworkTab above.
describe("web/lib/limitedMemberView.ts — shouldFetchFreeUsage", () => {
  it("does not fetch for a limited member even on a free-plan server", async () => {
    const { shouldFetchFreeUsage } = await import("@/lib/limitedMemberView");
    expect(shouldFetchFreeUsage("free", "limited")).toBe(false);
  });

  it("fetches for a member on a free-plan server", async () => {
    const { shouldFetchFreeUsage } = await import("@/lib/limitedMemberView");
    expect(shouldFetchFreeUsage("free", "member")).toBe(true);
  });

  it("fetches for an owner on a free-plan server", async () => {
    const { shouldFetchFreeUsage } = await import("@/lib/limitedMemberView");
    expect(shouldFetchFreeUsage("free", "owner")).toBe(true);
  });

  it("never fetches for a non-free plan, regardless of role", async () => {
    const { shouldFetchFreeUsage } = await import("@/lib/limitedMemberView");
    expect(shouldFetchFreeUsage("metered", "owner")).toBe(false);
    expect(shouldFetchFreeUsage(undefined, "owner")).toBe(false);
    expect(shouldFetchFreeUsage("metered", "limited")).toBe(false);
  });
});

