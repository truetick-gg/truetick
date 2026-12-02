import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

// Same convention as test/earn-page.test.tsx / test/admin-server-page.test.tsx:
// mock the server-only boundary + data layer, render the real async server
// component with `render(await Page())`. The row-actions client component
// imports reviewContributionAction from app/actions — stub the whole module
// so the real actions.ts (next/headers etc.) never loads in this render-only test.
vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  // Page now gates on requireAdminShell() (ADR-0082: reviewer also reaches
  // this page), not requireStaff() — the mock must supply the export the
  // page actually imports.
  requireAdminShell: vi.fn(async () => ({
    accountId: "admin1", email: "admin@x.test", role: "admin", emailVerified: true,
    sessionEpoch: 0, userId: "u-admin", memberRole: "member",
  })),
}));
vi.mock("@/lib/api", () => ({ adminListContributions: vi.fn() }));
vi.mock("@/app/actions", () => ({ reviewContributionAction: vi.fn() }));

import AdminContributionsPage from "@/app/dashboard/admin/contributions/page";
import { adminListContributions } from "@/lib/api";
import { requireAdminShell } from "@/lib/session";

const pendingRow = {
  id: "c1", kind: "post", url: "https://example.test/post-1", note: "great writeup",
  status: "pending", rewardMicros: 5_000_000, rejectReason: "", createdAtUnix: 1_700_000_000,
  accountId: "acct7",
};

describe("admin contributions review page", () => {
  it("shows remaining program headroom BEFORE any decision, computed from programCapMicros/programUsedMicros", async () => {
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [pendingRow], accountHistory: [], programCapMicros: 300_000_000, programUsedMicros: 250_000_000,
    });
    const { container } = render(await AdminContributionsPage());
    // $50.00 left of the $300.00 cap — visible on initial render, not gated
    // behind clicking Approve/Reject first.
    expect(screen.getByText(/\$50\.00 left/)).toBeTruthy();
    expect(screen.getByText(/\$300\.00 program cap/)).toBeTruthy();
    expect(container.textContent).not.toMatch(/-\$/);
  });

  it("renders a pending row: clickable new-tab link, kind, account, date, note, and the reserved amount", async () => {
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [pendingRow], accountHistory: [], programCapMicros: 300_000_000, programUsedMicros: 0,
    });
    render(await AdminContributionsPage());
    const link = screen.getByText("https://example.test/post-1") as HTMLAnchorElement;
    expect(link.tagName).toBe("A");
    expect(link.getAttribute("href")).toBe("https://example.test/post-1");
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toMatch(/noopener/);
    // "post" also appears inside the URL text ("post-1") — match the kind
    // span specifically via an exact string, not a substring regex.
    expect(screen.getByText("post")).toBeTruthy();
    expect(screen.getByText(/account acct7/)).toBeTruthy();
    expect(screen.getByText("great writeup")).toBeTruthy();
    expect(screen.getByText(/\$5\.00/)).toBeTruthy();
  });

  it("never shows a non-pending contribution in the queue", async () => {
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [
        pendingRow,
        { ...pendingRow, id: "c2", status: "approved", url: "https://example.test/already-approved" },
        { ...pendingRow, id: "c3", status: "rejected", url: "https://example.test/already-rejected" },
      ],
      accountHistory: [], programCapMicros: 300_000_000, programUsedMicros: 0,
    });
    render(await AdminContributionsPage());
    expect(screen.queryByText("https://example.test/already-approved")).toBeNull();
    expect(screen.queryByText("https://example.test/already-rejected")).toBeNull();
  });

  it("shows an honest empty state when nothing is pending", async () => {
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [], accountHistory: [], programCapMicros: 300_000_000, programUsedMicros: 0,
    });
    render(await AdminContributionsPage());
    expect(screen.getByText(/No pending submissions/i)).toBeTruthy();
  });

  // programCapMicros < 0 means the program is switched off (ContributionRates.
  // ProgramCap sentinel, internal/api/service.go) — never a real dollar amount.
  // The page must say so in words and must never print a negative dollar
  // figure computed from arithmetic on the sentinel.
  //
  // Fix-round-1/5, Important 1: the cap gates SUBMISSION, not payout —
  // AdminReviewContribution never reads programCapMicros at all, so a
  // queued row stays fully approvable/payable while the program is off. The
  // old copy ("no approval can be credited right now") was false and stood
  // right next to a live, working Approve button that disproved it. This
  // test pins BOTH true halves and asserts the Approve control for an
  // already-queued row is still live, not merely that some "switched off"
  // text exists somewhere on the page.
  it("says new submissions are closed WITHOUT claiming existing queue rows can't be paid — and leaves Approve live", async () => {
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [pendingRow], accountHistory: [], programCapMicros: -1, programUsedMicros: 0,
    });
    const { container } = render(await AdminContributionsPage());
    expect(container.textContent).not.toMatch(/-\$/);
    expect(container.textContent).toMatch(/switched off/i);
    expect(container.textContent).toMatch(/new submissions are refused/i);
    expect(container.textContent).toMatch(/already in this queue can still be reviewed and paid/i);
    expect(container.textContent).not.toMatch(/no approval can be credited/i);
    // The row's own Approve button/form must still be present and enabled —
    // the copy fix must not have been paired with (or masked) a behavior
    // change that actually blocks payment.
    const approveBtn = screen.getByRole("button", { name: /approve/i });
    expect(approveBtn).toBeTruthy();
    expect((approveBtn as HTMLButtonElement).disabled).toBe(false);
  });

  // Spec §10 promised the reviewer the account's history in the queue, and the
  // page shipped a bare account id instead. That matters here specifically: the
  // duplicate index keys on url_norm, which keeps query parameters it does not
  // recognize (?v=abc&foo=1 is a different key for the same video), so the human
  // reviewer is the NAMED compensating control for a resubmitted link — and a
  // reviewer shown only an opaque id cannot compensate for anything.
  it("shows the submitting account's earlier submissions next to the row under review", async () => {
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [pendingRow],
      accountHistory: [
        pendingRow, // the row under review is in its own account history
        { ...pendingRow, id: "old1", status: "approved", kind: "video", rewardMicros: 30_000_000, url: "https://example.test/old-video" },
        { ...pendingRow, id: "old2", status: "rejected", kind: "post", rewardMicros: 0, url: "https://example.test/old-post" },
        { ...pendingRow, id: "stranger", accountId: "acct-other", status: "approved", url: "https://example.test/not-theirs" },
      ],
      programCapMicros: 300_000_000, programUsedMicros: 0,
    });
    const { container } = render(await AdminContributionsPage());
    expect(container.textContent).toMatch(/other submissions/i);
    expect(container.textContent).toMatch(/approved/i);
    expect(container.textContent).toMatch(/rejected/i);
    expect(container.textContent).toMatch(/paid \$30\.00/);
    // Another account's row must never appear under this one.
    expect(container.textContent).not.toMatch(/acct-other/);
    // The row being reviewed must not be listed as its own "other submission":
    // its $5.00 appears once, as the Reserved line.
    expect(container.textContent!.match(/\$5\.00/g)?.length).toBe(1);
  });

  // An empty history has to mean "nothing else on file", which is only true
  // because AdminListContributions fetches history for every queued account and
  // hard-fails instead of returning a partial list. Rendering nothing at all
  // would leave the reviewer unable to tell "first submission" from "not looked
  // up" — exactly the blind spot this control exists to remove.
  it("says so explicitly when the account has no earlier submissions", async () => {
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [pendingRow], accountHistory: [pendingRow],
      programCapMicros: 300_000_000, programUsedMicros: 0,
    });
    const { container } = render(await AdminContributionsPage());
    expect(container.textContent).toMatch(/other submissions/i);
    expect(container.textContent).toMatch(/this is their first/i);
  });

  // The live tariff is no longer consulted when approving (the clamp was
  // removed): the reserved figure is payable in full, so copy warning that a
  // tariff cut may reduce it would now be false.
  it("states the reserved amount is payable in full, without the stale tariff-cut warning", async () => {
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [pendingRow], accountHistory: [], programCapMicros: 300_000_000, programUsedMicros: 0,
    });
    const { container } = render(await AdminContributionsPage());
    expect(container.textContent).toMatch(/payable in full/i);
    expect(container.textContent).not.toMatch(/lower tariff/i);
  });

  it("clamps remaining headroom to $0.00 rather than a negative figure when the program is already over its cap", async () => {
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [pendingRow], accountHistory: [], programCapMicros: 300_000_000, programUsedMicros: 310_000_000,
    });
    const { container } = render(await AdminContributionsPage());
    expect(container.textContent).not.toMatch(/-\$/);
    expect(screen.getByText(/\$0\.00 left/)).toBeTruthy();
  });

  // Fix-round-1/5, Important 1: canEdit = s.role === "admin" || s.role === "reviewer"
  // (app/dashboard/admin/contributions/page.tsx) is the ONLY line deciding whether the
  // Approve/Reject controls render at all — every test above ran as role: "admin" and
  // none of them would notice `||` flipping to `&&`, a typo in the role string, or a
  // later "cleanup" undoing ADR-0082. These two pin both directions of that decision.
  it("renders the decision controls for a reviewer (ADR-0082)", async () => {
    (requireAdminShell as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "admin1", email: "reviewer@x.test", role: "reviewer", emailVerified: true,
      sessionEpoch: 0, userId: "u-reviewer", memberRole: "member",
    });
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [pendingRow], accountHistory: [], programCapMicros: 300_000_000, programUsedMicros: 0,
    });
    render(await AdminContributionsPage());
    expect(screen.getByRole("button", { name: /approve/i })).toBeTruthy();
  });

  // The half that matters most: staff reads the queue and must never get a
  // decision control — canEdit must stay false for them.
  it("never renders the decision controls for staff — read-only, no decision power", async () => {
    (requireAdminShell as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      accountId: "admin1", email: "staff@x.test", role: "staff", emailVerified: true,
      sessionEpoch: 0, userId: "u-staff", memberRole: "member",
    });
    (adminListContributions as ReturnType<typeof vi.fn>).mockResolvedValue({
      contributions: [pendingRow], accountHistory: [], programCapMicros: 300_000_000, programUsedMicros: 0,
    });
    render(await AdminContributionsPage());
    expect(screen.queryByRole("button", { name: /approve/i })).toBeNull();
  });
});
