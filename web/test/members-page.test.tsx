import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

// Same convention as test/earn-page.test.tsx: mock the server-only boundary
// and the data layer, render the real async page. The point of a page-level
// test here is the WRAPPER, which no component test can see: the Members page
// used to print its invite form and both tables straight onto the body grid,
// the one panel screen (with API keys and CLI auth) that did not sit on the
// .block surface Profile and the server page use.
vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireSession: vi.fn(async () => ({
    accountId: "acc1", email: "owner@x.y", role: "user", emailVerified: true,
    sessionEpoch: 0, userId: "u1", memberRole: "owner",
  })),
}));
vi.mock("next/navigation", () => ({ notFound: vi.fn(() => { throw new Error("notFound"); }) }));
vi.mock("@/app/actions", () => ({
  createInviteAction: vi.fn(), removeMemberAction: vi.fn(), setMemberRoleAction: vi.fn(),
  revokeInviteAction: vi.fn(), resendInviteAction: vi.fn(),
}));
vi.mock("@/lib/api", () => ({
  listMembers: vi.fn(async () => [
    { userId: "u1", email: "owner@x.y", role: "owner", serverIds: [] },
    { userId: "u2", email: "friend@x.y", role: "member", serverIds: [] },
  ]),
  listInvites: vi.fn(async () => [
    { token: "t1", email: "new@x.y", role: "member", serverIds: [], createdAt: "2026-09-01T00:00:00Z", expiresAt: "2026-09-08T00:00:00Z" },
  ]),
  listServers: vi.fn(async () => []),
  listAccountAudit: vi.fn(async () => [
    { actorUserId: "u1", actorEmail: "owner@x.y", actorKind: "user", action: "member.remove", targetUserId: "u3", targetEmail: "gone@x.y", detail: "owner", createdAt: "2026-09-28T10:00:00Z" },
  ]),
}));

import MembersPage from "@/app/dashboard/members/page";

function cardOf(el: HTMLElement | null): HTMLElement | null {
  return el?.closest(".section-card") ?? null;
}

describe("Members page — every section sits on a card", () => {
  it("wraps Invite, Members, Pending invites and Recent changes in four .section-card blocks", async () => {
    const { container } = render(await MembersPage());
    const cards = container.querySelectorAll("section.section-card.block");
    expect(cards.length).toBe(4);
    // The invite form, the members table and the invites table each live in
    // their own card — and in different cards.
    const invite = cardOf(screen.getByLabelText(/email to invite/i));
    const members = cardOf(screen.getByText("friend@x.y"));
    const pending = cardOf(screen.getByText("new@x.y"));
    expect(invite).not.toBeNull();
    expect(members).not.toBeNull();
    expect(pending).not.toBeNull();
    expect(invite).not.toBe(members);
    expect(members).not.toBe(pending);
    const history = cardOf(screen.getByText(/removed gone@x\.y/));
    expect(history).not.toBeNull();
    expect(history).not.toBe(members);
  });

  it("titles the cards with the counts the old bare headings carried", async () => {
    render(await MembersPage());
    expect(screen.getByRole("heading", { level: 2, name: "Invite" })).toHaveClass("card-h");
    expect(screen.getByRole("heading", { level: 2, name: "Members (2)" })).toHaveClass("card-h");
    expect(screen.getByRole("heading", { level: 2, name: "Pending invites (1)" })).toHaveClass("card-h");
    expect(screen.getByRole("heading", { level: 2, name: "Recent changes" })).toHaveClass("card-h");
  });

  // The viewer is u1 (the session below), so their own removal reads "You".
  it("tells who removed whom, with the time", async () => {
    render(await MembersPage());
    expect(screen.getByText("You removed gone@x.y (was owner)")).toBeTruthy();
    expect(screen.getByText("2026-09-28 10:00 UTC")).toBeTruthy();
  });

  // A failed read must not draw an empty history — that reads as "nobody
  // removed anyone", the exact question this section answers.
  it("says the history couldn't be loaded instead of showing it empty", async () => {
    const api = await import("@/lib/api");
    vi.mocked(api.listAccountAudit).mockRejectedValueOnce(new Error("timeout"));
    render(await MembersPage());
    expect(screen.getByText(/Couldn.t load the history/)).toBeTruthy();
    expect(screen.queryByText(/Nothing recorded yet/)).toBeNull();
  });

  it("leaves nothing but the page title and intro outside the cards", async () => {
    const { container } = render(await MembersPage());
    const main = container.querySelector("main") as HTMLElement;
    // Direct children of <main>: h1, intro <p>, and the card stack — no bare
    // <section>/<table>/<form> on the body grid.
    for (const child of Array.from(main.children)) {
      expect(["H1", "P", "DIV"]).toContain(child.tagName);
    }
    expect(main.querySelector(":scope > table, :scope > form, :scope > section:not(.section-card)")).toBeNull();
  });
});
