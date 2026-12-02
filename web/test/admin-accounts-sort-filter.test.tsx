import { describe, it, expect, beforeEach } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { AccountsTable } from "@/components/admin/AccountsTable";
import type { AdminAccount } from "@/lib/api";

const accounts: AdminAccount[] = [
  { accountId: "acct-alice-000000", email: "alice@x.com", balanceMicros: 5_000_000, serversCount: 2, emailVerified: true, frozen: false, frozenReason: "" },
  { accountId: "acct-bob-000000000", email: "bob@y.com", balanceMicros: 1_000_000, serversCount: 1, emailVerified: false, frozen: false, frozenReason: "" },
  { accountId: "acct-carl-00000000", email: "carl@z.com", balanceMicros: 0, serversCount: 0, emailVerified: true, frozen: true, frozenReason: "chargeback" },
];

// createdAt mirrors the wire shape: proto3 JSON encodes Timestamp as an RFC3339
// UTC string. The legacy 'default' account has no user row and can arrive without one.
const dated: AdminAccount[] = [
  { ...accounts[0], createdAt: "2026-07-01T09:00:00Z" },
  { ...accounts[1], createdAt: "2026-07-20T09:00:00Z" },
  { ...accounts[2] },
];

function emails() {
  return screen.getAllByText(/@/).map((e) => e.textContent);
}

beforeEach(() => window.localStorage.clear());

describe("AccountsTable sort + filter", () => {
  it("shows chip counts for All/Unverified/Frozen", () => {
    render(<AccountsTable accounts={accounts} />);
    expect(screen.getByText("All (3)")).toBeTruthy();
    expect(screen.getByText("Unverified (1)")).toBeTruthy();
    expect(screen.getByText("Frozen (1)")).toBeTruthy();
  });

  it("Frozen chip narrows to only the frozen account", () => {
    render(<AccountsTable accounts={accounts} />);
    fireEvent.click(screen.getByText("Frozen (1)"));
    expect(screen.getByText("carl@z.com")).toBeTruthy();
    expect(screen.queryByText("alice@x.com")).toBeNull();
  });

  // Default = newest registration first, which is exactly the order the API
  // returns (AdminListAccounts is ORDER BY a.created_at DESC) and the order this
  // table had before sortable headers existed.
  it("defaults to Registered desc — newest signup first, unknown dates last", () => {
    render(<AccountsTable accounts={dated} />);
    expect(emails()).toEqual(["bob@y.com", "alice@x.com", "carl@z.com"]);
    expect(screen.getByText("Registered ▼")).toBeTruthy();
  });

  it("clicking Registered flips to oldest signup first", () => {
    render(<AccountsTable accounts={dated} />);
    fireEvent.click(screen.getByText(/Registered/));
    expect(emails()).toEqual(["alice@x.com", "bob@y.com", "carl@z.com"]);
  });

  it("renders the registration date, and an honest dash when the API sent none", () => {
    render(<AccountsTable accounts={dated} />);
    expect(screen.getByText("2026-07-20 09:00 UTC")).toBeTruthy();
    expect(screen.getByText("2026-07-01 09:00 UTC")).toBeTruthy();
    expect(screen.getByTitle("registration date not reported by the API")).toBeTruthy();
  });

  it("rows without any registration date keep the API's order", () => {
    render(<AccountsTable accounts={accounts} />);
    expect(emails()).toEqual(["alice@x.com", "bob@y.com", "carl@z.com"]);
  });

  it("clicking Balance sorts ascending; clicking again reverses", () => {
    render(<AccountsTable accounts={accounts} />);
    fireEvent.click(screen.getByText("Balance"));
    expect(emails()).toEqual(["carl@z.com", "bob@y.com", "alice@x.com"]);
    fireEvent.click(screen.getByText(/Balance/));
    expect(emails()).toEqual(["alice@x.com", "bob@y.com", "carl@z.com"]);
  });

  it("persists the chosen chip filter across remounts via localStorage", () => {
    const { unmount } = render(<AccountsTable accounts={accounts} />);
    fireEvent.click(screen.getByText("Unverified (1)"));
    unmount();
    render(<AccountsTable accounts={accounts} />);
    expect(screen.getByText("bob@y.com")).toBeTruthy();
    expect(screen.queryByText("alice@x.com")).toBeNull();
  });
});
