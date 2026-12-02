import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

// Page-level renders of the admin screens whose tables and forms sat straight
// on the body grid (live prod screenshots, 2026-09-01): Accounts, Servers,
// Fleet's node table, Promos, and the account drill-down. Overview, Analytics
// and Contributions already drew .block cards; these now match them.
vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({ requireStaff: vi.fn(async () => ({ accountId: "admin1", userId: "adm", role: "admin" })) }));
vi.mock("next/navigation", () => ({
  useRouter: () => ({ refresh: vi.fn(), push: vi.fn() }),
  notFound: vi.fn(() => { throw new Error("notFound"); }),
}));
vi.mock("@/app/actions", () => ({
  adminCreatePromoAction: vi.fn(), adminDisablePromoAction: vi.fn(), adminDeletePromoAction: vi.fn(),
  adminAdjustWalletAction: vi.fn(), adminSetAccountMaxRamAction: vi.fn(), adminSetAccountMaxServersAction: vi.fn(),
  adminSetFrozenAction: vi.fn(),
}));

const accounts = [
  { accountId: "acct-alice-000000", email: "alice@x.com", balanceMicros: 1_000_000, serversCount: 1, emailVerified: true, frozen: false, frozenReason: "", createdAt: "2026-08-01T00:00:00Z" },
];
const servers = [
  { server: { id: "s1", hostname: "alice-smp", state: "running", accountId: "acct-alice-000000", container: "c1", addr: "127.0.0.1:25565" }, ownerEmail: "alice@x.com", tps: 20, mspt: 12, players: 2, live: true, tpsSource: "TPS_SOURCE_CORE" },
];
vi.mock("@/lib/api", () => ({
  adminListAccounts: vi.fn(async () => accounts),
  adminListServers: vi.fn(async () => servers),
  adminListNodes: vi.fn(async () => [
    { id: "eu-1", region: "eu", role: "baseline", state: "active", provider: "manual", costPerHourMicros: 0, serversTotal: 15, runningServers: 3, publicIp: "10.0.0.1", provisionedAtUnix: 0 },
  ]),
  adminFleetSpend: vi.fn(async () => ({ enabled: false, runRateMicrosPerHour: 0, projectedMonthMicros: 0, budgetCapMicrosMonth: 0, activeBurstNodes: 0, totalNodes: 1 })),
  adminListPromos: vi.fn(async () => [
    { code: "CYPRESSSMP", used: 2, maxUses: 50, source: "cypress-smp", amountMicros: 5_000_000, expiresAtUnix: 1795000000, disabled: false },
  ]),
  getWallet: vi.fn(async () => ({ balanceMicros: 1_000_000 })),
  listLedger: vi.fn(async () => [
    { id: "l1", ts: "2026-09-01T16:17:00Z", kind: "topup", amountMicros: 5_000_000, note: "" },
  ]),
  getAccountLimits: vi.fn(async () => ({ maxRamMb: 16384, maxServers: 0 })),
}));

import AdminAccounts from "@/app/dashboard/admin/accounts/page";
import AdminServers from "@/app/dashboard/admin/servers/page";
import AdminFleet from "@/app/dashboard/admin/fleet/page";
import AdminPromosPage from "@/app/dashboard/admin/promos/page";
import AdminAccountDetail from "@/app/dashboard/admin/accounts/[id]/page";
import { metadata as contributionsMeta } from "@/app/dashboard/admin/contributions/page";

const card = (el: Element | null) => el?.closest("section.section-card.block") ?? null;

describe("admin screens — tables and forms on cards", () => {
  it("Accounts: the table sits on a section card", async () => {
    render(await AdminAccounts());
    expect(card(screen.getByText("alice@x.com"))).not.toBeNull();
  });

  it("Servers: the table sits on a section card", async () => {
    render(await AdminServers());
    expect(card(screen.getByText("alice-smp"))).not.toBeNull();
  });

  it("Fleet: the node table sits on a section card, the autoscaling notice stays a block", async () => {
    render(await AdminFleet());
    expect(card(screen.getByText("eu-1"))).not.toBeNull();
    expect(screen.getByText(/autoscaling disabled/i).closest(".block")).not.toBeNull();
  });

  it("Promos: create form and code table on two cards, titled in the Admin · pattern", async () => {
    render(await AdminPromosPage());
    expect(screen.getByRole("heading", { level: 1, name: "Admin · Promos" })).toBeTruthy();
    const create = card(screen.getByRole("button", { name: /^create$/i }));
    const table = card(screen.getByText("CYPRESSSMP"));
    expect(create).not.toBeNull();
    expect(table).not.toBeNull();
    expect(create).not.toBe(table);
  });

  it("Contributions: the tab title matches the Admin · h1", () => {
    expect(contributionsMeta.title).toBe("Admin · Contributions");
  });

  it("Account detail: limits/wallet forms, servers and ledger on three cards", async () => {
    render(await AdminAccountDetail({ params: Promise.resolve({ id: "acct-alice-000000" }) }));
    const forms = card(screen.getByText(/Balance:/));
    const srv = card(screen.getByText("alice-smp"));
    const ledger = card(document.querySelector("table.ledger-table"));
    expect(forms).not.toBeNull();
    expect(srv).not.toBeNull();
    expect(ledger).not.toBeNull();
    expect(forms).not.toBe(srv);
    expect(srv).not.toBe(ledger);
  });
});
