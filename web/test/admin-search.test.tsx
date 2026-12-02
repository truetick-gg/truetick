import { describe, it, expect } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";

import { ServersTable } from "@/components/admin/ServersTable";
import { AccountsTable } from "@/components/admin/AccountsTable";
import type { AdminServer, AdminAccount, Server } from "@/lib/api";

function makeServer(overrides: Partial<Server> & Pick<Server, "id" | "hostname">): Server {
  return {
    container: `c-${overrides.id}`,
    addr: "127.0.0.1:25565",
    state: "running",
    ...overrides,
  } as Server;
}

const serverRows: AdminServer[] = [
  {
    server: makeServer({ id: "s1", hostname: "alice-smp" }),
    ownerEmail: "alice@x.com",
    tps: 20, mspt: 12, players: 2, live: true,
  },
  {
    server: makeServer({ id: "s2", hostname: "bob-creative" }),
    ownerEmail: "bob@y.com",
    tps: 19.8, mspt: 15, players: 0, live: true,
  },
];

const accountRows: AdminAccount[] = [
  { accountId: "acct-alice-000000", email: "alice@x.com", balanceMicros: 1_000_000, serversCount: 1, emailVerified: true, frozen: false, frozenReason: "" },
  { accountId: "acct-bob-000000000", email: "bob@y.com", balanceMicros: 0, serversCount: 1, emailVerified: false, frozen: false, frozenReason: "" },
];

describe("ServersTable", () => {
  it("filters rows by hostname and shows honest empty state", () => {
    render(<ServersTable rows={serverRows} />);
    expect(screen.getByText("alice-smp")).toBeTruthy();
    expect(screen.getByText("bob-creative")).toBeTruthy();

    fireEvent.change(screen.getByPlaceholderText("filter by hostname, owner, or id"), { target: { value: "bob" } });
    expect(screen.queryByText("alice-smp")).toBeNull();
    expect(screen.getByText("bob-creative")).toBeTruthy();

    fireEvent.change(screen.getByPlaceholderText("filter by hostname, owner, or id"), { target: { value: "zzz-no-match" } });
    expect(screen.getByText(/no matches/i)).toBeTruthy();
  });

  // Hygiene: an empty result WITHOUT a filter query means there's genuinely
  // nothing yet — "No matches." implies a search came up empty, which is
  // dishonest when the user never typed anything.
  it("shows 'No servers.' (not 'No matches.') when the list is empty and no query is typed", () => {
    render(<ServersTable rows={[]} />);
    expect(screen.getByText("No servers.")).toBeTruthy();
    expect(screen.queryByText(/no matches/i)).toBeNull();
  });

  it("still shows 'No matches.' once a query filters everything out", () => {
    render(<ServersTable rows={[]} />);
    fireEvent.change(screen.getByPlaceholderText("filter by hostname, owner, or id"), { target: { value: "zzz" } });
    expect(screen.getByText("No matches.")).toBeTruthy();
  });

  // The table must stay horizontally lean (founder feedback 2026-07-13): the
  // disk-quota override form lives on the forensics page, not in every row,
  // and the forensics link is plain text.
  it("renders no inline quota form and an emoji-free forensics link", () => {
    render(<ServersTable rows={serverRows} />);
    expect(screen.queryByLabelText("Disk quota override, GB")).toBeNull();
    expect(screen.getAllByText("forensics").length).toBe(serverRows.length);
    expect(screen.queryByText(/🔍/)).toBeNull();
  });
});

describe("AccountsTable", () => {
  it("filters rows by email and renders honest verified marker", () => {
    render(<AccountsTable accounts={accountRows} />);
    expect(screen.getByText("alice@x.com")).toBeTruthy();
    expect(screen.getByText("bob@y.com")).toBeTruthy();

    // verified/unverified marker: exactly one ✓ (alice) and one — (bob's verified cell)
    const checks = screen.getAllByText("✓");
    expect(checks.length).toBe(1);

    fireEvent.change(screen.getByPlaceholderText("filter by email or account id"), { target: { value: "bob" } });
    expect(screen.queryByText("alice@x.com")).toBeNull();
    expect(screen.getByText("bob@y.com")).toBeTruthy();

    fireEvent.change(screen.getByPlaceholderText("filter by email or account id"), { target: { value: "zzz-no-match" } });
    expect(screen.getByText(/no matches/i)).toBeTruthy();
  });

  it("shows 'No accounts.' (not 'No matches.') when the list is empty and no query is typed", () => {
    render(<AccountsTable accounts={[]} />);
    expect(screen.getByText("No accounts.")).toBeTruthy();
    expect(screen.queryByText(/no matches/i)).toBeNull();
  });

  it("marks a frozen account with a ❄ badge carrying the reason as its tooltip", () => {
    const frozenRows: AdminAccount[] = [
      { accountId: "acct-frozen-0000000", email: "frozen@x.com", balanceMicros: 0, serversCount: 1, emailVerified: true, frozen: true, frozenReason: "chargeback" },
    ];
    render(<AccountsTable accounts={frozenRows} />);
    const badge = screen.getByText(/frozen/i, { selector: "span" });
    expect(badge).toBeTruthy();
    expect(badge.getAttribute("title")).toBe("chargeback");
  });
});
