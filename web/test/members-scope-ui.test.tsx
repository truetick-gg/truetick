import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { CreateInviteForm } from "@/components/CreateInviteForm";
import { MemberRow } from "@/components/MemberRow";
import { InviteRow } from "@/components/InviteRow";

// Task 8 data layer (web/lib/api.ts) + server actions (web/app/actions.ts) are
// already done; this suite covers only the owner-facing UI added on top:
// scoped invites and the per-server access matrix on the members page
// (ADR-0077). Same mock convention as test/members-page.test.tsx.
vi.mock("@/app/actions", () => ({
  createInviteAction: vi.fn(async () => ({ token: "t" })),
  setMemberServersAction: vi.fn(async () => ({})),
  removeMemberAction: vi.fn(async () => ({})),
  setMemberRoleAction: vi.fn(async () => ({})),
}));

const servers = [{ id: "srv-a", hostname: "abyss" }, { id: "srv-b", hostname: "aldersmp" }];

describe("invite scope UI", () => {
  it("offers a whole-account / selected-servers choice", () => {
    render(<CreateInviteForm servers={servers} />);
    expect(screen.getByLabelText(/whole account/i)).toBeTruthy();
    expect(screen.getByLabelText(/selected servers/i)).toBeTruthy();
  });

  it("shows a checkbox per server once the scoped option is picked", async () => {
    const user = userEvent.setup();
    render(<CreateInviteForm servers={servers} />);
    await user.click(screen.getByLabelText(/selected servers/i));
    expect(screen.getByLabelText("abyss")).toBeTruthy();
    expect(screen.getByLabelText("aldersmp")).toBeTruthy();
  });

  it("disables submit in scoped mode until at least one server is picked", async () => {
    const user = userEvent.setup();
    render(<CreateInviteForm servers={servers} />);
    await user.type(screen.getByLabelText(/email to invite/i), "friend@example.test");
    await user.click(screen.getByLabelText(/selected servers/i));
    expect(screen.getByRole("button", { name: /send invite/i })).toBeDisabled();
    await user.click(screen.getByLabelText("abyss"));
    expect(screen.getByRole("button", { name: /send invite/i })).toBeEnabled();
  });
});

describe("member row scope", () => {
  it("names the servers a limited member reaches — never a bare count of nothing", () => {
    render(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-2", email: "h@example.test", role: "limited", serverIds: ["srv-a"] }}
          isSelf={false} isLastOwner={false} servers={servers}
        />
      </tbody></table>,
    );
    expect(screen.getByText(/abyss/)).toBeTruthy();
    expect(screen.queryByText(/aldersmp/)).toBeNull();
  });

  it("says plainly when a limited member reaches nothing yet", () => {
    render(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-3", email: "n@example.test", role: "limited", serverIds: [] }}
          isSelf={false} isLastOwner={false} servers={servers}
        />
      </tbody></table>,
    );
    expect(screen.getByText(/no servers yet/i)).toBeTruthy();
  });

  it("shows whole-account reach for owner and member, not an empty scope", () => {
    render(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-4", email: "m@example.test", role: "member", serverIds: [] }}
          isSelf={false} isLastOwner={false} servers={servers}
        />
      </tbody></table>,
    );
    expect(screen.getByText(/all servers/i)).toBeTruthy();
  });

  it("does not offer a scope editor for owner/member rows — they have no scope", () => {
    render(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-5", email: "o@example.test", role: "owner", serverIds: [] }}
          isSelf={false} isLastOwner={false} servers={servers}
        />
      </tbody></table>,
    );
    expect(screen.queryByRole("button", { name: /edit access/i })).toBeNull();
    expect(screen.getByRole("button", { name: /limit to servers/i })).toBeTruthy();
  });

  it("offers a way back from limited to member, and a way in from member/owner", () => {
    render(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-6", email: "l@example.test", role: "limited", serverIds: [] }}
          isSelf={false} isLastOwner={false} servers={servers}
        />
      </tbody></table>,
    );
    expect(screen.getByRole("button", { name: /make member/i })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /make owner/i })).toBeNull();
  });

  it("re-syncs the picker from fresh server state instead of silently reverting someone else's save", async () => {
    const user = userEvent.setup();
    const memberProps = { isSelf: false, isLastOwner: false, servers };
    const { rerender } = render(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-7", email: "s@example.test", role: "limited", serverIds: ["srv-a"] }}
          {...memberProps}
        />
      </tbody></table>,
    );
    await user.click(screen.getByRole("button", { name: /edit access/i }));
    expect((screen.getByLabelText("abyss") as HTMLInputElement).checked).toBe(true);
    expect((screen.getByLabelText("aldersmp") as HTMLInputElement).checked).toBe(false);

    // The page revalidates on every successful action on this screen — this
    // simulates another owner (or another tab) having just saved a different
    // scope for the same member while this editor sat open.
    rerender(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-7", email: "s@example.test", role: "limited", serverIds: ["srv-b"] }}
          {...memberProps}
        />
      </tbody></table>,
    );
    expect((screen.getByLabelText("abyss") as HTMLInputElement).checked).toBe(false);
    expect((screen.getByLabelText("aldersmp") as HTMLInputElement).checked).toBe(true);
  });
});

describe("invite row scope", () => {
  it("shows whole-account reach for a member/owner invite", () => {
    render(
      <table><tbody>
        <InviteRow invite={{ token: "t-1", email: "a@example.test", role: "member", serverIds: [] }} servers={servers} />
      </tbody></table>,
    );
    expect(screen.getByText(/all servers/i)).toBeTruthy();
  });

  it("names the one server a limited invite is scoped to, and not the other", () => {
    render(
      <table><tbody>
        <InviteRow invite={{ token: "t-2", email: "b@example.test", role: "limited", serverIds: ["srv-a"] }} servers={servers} />
      </tbody></table>,
    );
    expect(screen.getByText(/abyss/)).toBeTruthy();
    expect(screen.queryByText(/aldersmp/)).toBeNull();
  });

  it("says plainly when a limited invite carries no scope", () => {
    render(
      <table><tbody>
        <InviteRow invite={{ token: "t-3", email: "c@example.test", role: "limited", serverIds: [] }} servers={servers} />
      </tbody></table>,
    );
    expect(screen.getByText(/no servers yet/i)).toBeTruthy();
  });
});

// ADR-0085: the account holder (whose home account this is) can't be removed
// or demoted by a co-owner — the API refuses, so the row offers nothing.
describe("account holder row", () => {
  it("offers no remove / role controls on the holder's row and labels it", () => {
    render(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-h", email: "holder@example.test", role: "owner", serverIds: [], accountHolder: true }}
          isSelf={false} isLastOwner={false} servers={servers}
        />
      </tbody></table>,
    );
    expect(screen.queryByRole("button", { name: /remove/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /make member/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /limit to servers/i })).toBeNull();
    expect(screen.getByText(/account holder/i)).toBeTruthy();
  });

  it("still offers them on a co-owner's row", () => {
    render(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-c", email: "co@example.test", role: "owner", serverIds: [], accountHolder: false }}
          isSelf={false} isLastOwner={false} servers={servers}
        />
      </tbody></table>,
    );
    expect(screen.getByRole("button", { name: /remove/i })).toBeTruthy();
    expect(screen.queryByText(/account holder/i)).toBeNull();
  });
});

describe("account holder demoted before ADR-0085", () => {
  it("offers only Make owner", () => {
    render(
      <table><tbody>
        <MemberRow
          member={{ userId: "u-d", email: "demoted@example.test", role: "limited", serverIds: [], accountHolder: true }}
          isSelf={false} isLastOwner={false} servers={servers}
        />
      </tbody></table>,
    );
    expect(screen.getByRole("button", { name: /make owner/i })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /remove/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /make member/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /edit access/i })).toBeNull();
  });
});
