import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act, within } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ usePathname: () => "/dashboard" }));

// Same stub shape as the rest of the client-render suite (admin-ops-ui.test.tsx):
// app/actions.ts pulls in "server-only"-guarded modules through its import chain.
vi.mock("@/app/actions", () => ({
  switchAccountAction: vi.fn(async () => ({})),
}));

import { DashboardNav } from "@/components/DashboardNav";
import * as actions from "@/app/actions";

type Acct = { accountId: string; name: string; role: string };

const OWNER: Acct = { accountId: "acct-1", name: "owner@example.com", role: "owner" };
const SECOND: Acct = { accountId: "acct-2", name: "acme", role: "member" };

function renderNav(over: Partial<Parameters<typeof DashboardNav>[0]> = {}) {
  const logoutAction = vi.fn();
  render(
    <DashboardNav
      adminHref={null}
      isOwner={true}
      canEarn={true}
      balance="$1078.46"
      email="owner@example.com"
      accounts={[OWNER]}
      activeAccountId="acct-1"
      logoutAction={logoutAction}
      {...over}
    />,
  );
  return { logoutAction };
}

// The menu is closed on mount, so every "is X in the menu" assertion has to open
// it first. Returns the menu element so assertions can be scoped inside it —
// scoping matters for Servers/Wallet, which must live in the BAR, not the menu.
function openMenu(): HTMLElement {
  fireEvent.click(screen.getByRole("button", { name: /account menu/i }));
  return screen.getByRole("menu");
}

beforeEach(() => vi.clearAllMocks());

describe("DashboardNav — bar", () => {
  it("keeps the bar to Servers + Wallet for an owner", () => {
    renderNav();
    const bar = screen.getByRole("navigation");
    // Everything that used to sit in the flat row and overflowed it.
    for (const gone of ["Members", "API keys", "Earn", "Profile", "Help", "Log out"]) {
      expect(within(bar).queryByRole("link", { name: gone })).toBeNull();
    }
    expect(within(bar).getByRole("link", { name: "Servers" })).toBeTruthy();
    expect(within(bar).getByRole("link", { name: /Wallet · \$1078\.46/ })).toBeTruthy();
  });

  it("hides Wallet from a member — the wallet page 404s them", () => {
    renderNav({ isOwner: false, balance: "" });
    expect(screen.queryByRole("link", { name: /Wallet/ })).toBeNull();
    expect(screen.getByRole("link", { name: "Servers" })).toBeTruthy();
  });

  it("renders exactly one Log out control", () => {
    renderNav();
    const menu = openMenu();
    // The old nav shipped two: .nav-logout-m for the burger dropdown and
    // .nav-logout-d for the bar, each hidden at the other's width.
    expect(screen.getAllByText("Log out")).toHaveLength(1);
    expect(within(menu).getByRole("menuitem", { name: "Log out" })).toBeTruthy();
  });
});

describe("DashboardNav — account menu gates", () => {
  it("points a reviewer's Admin entry at the queue, not the Overview that 404s them", () => {
    renderNav({ adminHref: "/dashboard/admin/contributions" });
    const menu = openMenu();
    const admin = within(menu).getByRole("menuitem", { name: "Admin" });
    expect(admin.getAttribute("href")).toBe("/dashboard/admin/contributions");
  });

  it("gives an owner+admin every entry", () => {
    renderNav({ adminHref: "/dashboard/admin" });
    const menu = openMenu();
    for (const label of ["Profile", "Members", "API keys", "Earn", "Admin", "Help"]) {
      expect(within(menu).getByRole("menuitem", { name: label })).toBeTruthy();
    }
  });

  it("withholds owner-only and admin-only entries from a member", () => {
    renderNav({ isOwner: false, adminHref: null, balance: "" });
    const menu = openMenu();
    for (const gone of ["Members", "API keys", "Admin"]) {
      expect(within(menu).queryByRole("menuitem", { name: gone })).toBeNull();
    }
    // Earn is requireMemberOf(..., "member") on the API side, so a member must
    // still be able to reach it — the wallet page it used to hang off 404s them.
    expect(within(menu).getByRole("menuitem", { name: "Earn" })).toBeTruthy();
    expect(within(menu).getByRole("menuitem", { name: "Profile" })).toBeTruthy();
    expect(within(menu).getByRole("menuitem", { name: "Help" })).toBeTruthy();
  });

  // The bar's Wallet chip is CSS-hidden below 520px and this row is revealed at
  // the same width, so the entry is reachable at every width and the balance is
  // never truncated. jsdom applies no media queries, so both are in the tree
  // here; what the test can hold is that the menu row exists and is owner-gated
  // exactly like the chip.
  it("carries a Wallet row for an owner, with the balance intact", () => {
    renderNav();
    const row = within(openMenu()).getByRole("menuitem", { name: /Wallet/ });
    expect(row.getAttribute("href")).toBe("/dashboard/wallet");
    expect(row.textContent).toContain("$1078.46");
  });

  it("withholds the Wallet row from a member", () => {
    renderNav({ isOwner: false, balance: "" });
    expect(within(openMenu()).queryByRole("menuitem", { name: /Wallet/ })).toBeNull();
  });

  it("shows Admin to an admin who is not an owner", () => {
    renderNav({ isOwner: false, adminHref: "/dashboard/admin", balance: "" });
    expect(within(openMenu()).getByRole("menuitem", { name: "Admin" })).toBeTruthy();
  });

  it("keeps Help pointing at the standalone help site with its analytics event", () => {
    renderNav();
    const help = within(openMenu()).getByRole("menuitem", { name: "Help" });
    expect(help.getAttribute("href")).toBe("/help");
    expect(help.getAttribute("target")).toBe("_blank");
    expect(help.getAttribute("data-umami-event")).toBe("help-nav");
  });
});

describe("DashboardNav — account switching", () => {
  it("omits the switcher when there is only one account", () => {
    renderNav();
    const menu = openMenu();
    expect(within(menu).queryByText(/switch account/i)).toBeNull();
    expect(within(menu).queryByRole("menuitemradio")).toBeNull();
  });

  it("lists every membership and marks the active one", () => {
    renderNav({ accounts: [OWNER, SECOND] });
    const rows = within(openMenu()).getAllByRole("menuitemradio");
    expect(rows.map((r) => r.textContent)).toEqual([
      expect.stringContaining("owner@example.com"),
      expect.stringContaining("acme"),
    ]);
    expect(rows[0].getAttribute("aria-checked")).toBe("true");
    expect(rows[1].getAttribute("aria-checked")).toBe("false");
  });

  it("switches to the account that was clicked", async () => {
    renderNav({ accounts: [OWNER, SECOND] });
    const rows = within(openMenu()).getAllByRole("menuitemradio");
    await act(async () => { fireEvent.click(rows[1]); });
    expect(actions.switchAccountAction).toHaveBeenCalledWith("acct-2");
  });

  it("does not re-switch to the account already active", async () => {
    renderNav({ accounts: [OWNER, SECOND] });
    const rows = within(openMenu()).getAllByRole("menuitemradio");
    await act(async () => { fireEvent.click(rows[0]); });
    expect(actions.switchAccountAction).not.toHaveBeenCalled();
  });

  it("surfaces a failed switch inside the menu instead of closing it", async () => {
    vi.mocked(actions.switchAccountAction).mockResolvedValueOnce({ error: "Not a member of that account" });
    renderNav({ accounts: [OWNER, SECOND] });
    const rows = within(openMenu()).getAllByRole("menuitemradio");
    await act(async () => { fireEvent.click(rows[1]); });
    expect(screen.getByRole("menu")).toBeTruthy();
    expect(screen.getByText("Not a member of that account")).toBeTruthy();
  });
});

describe("DashboardNav — menu dismissal", () => {
  it("starts closed and reports its state on the trigger", () => {
    renderNav();
    const trigger = screen.getByRole("button", { name: /account menu/i });
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByRole("menu")).toBeNull();
    fireEvent.click(trigger);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
  });

  it("closes on Escape", () => {
    renderNav();
    openMenu();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("closes on a pointer press outside it", () => {
    renderNav();
    openMenu();
    fireEvent.pointerDown(document.body);
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("stays open on a pointer press inside it", () => {
    renderNav();
    const menu = openMenu();
    fireEvent.pointerDown(menu);
    expect(screen.queryByRole("menu")).toBeTruthy();
  });
});

// Final fix wave, I3. The Earn entry was deliberately left un-gated back when
// "not owner" meant "member" — the Earn RPCs are requireMemberOf(..., "member")
// and a plain member needs a route to the page. ADR-0077 added a third role
// those RPCs refuse, "limited", for whom this was the only menu entry besides
// Profile and it led straight into an error page. canEarn (owner OR member,
// computed in dashboard/layout.tsx) is the gate's real predicate.
describe("DashboardNav — Earn is gated on canEarn, not on isOwner", () => {
  it("hides Earn from a limited member", () => {
    renderNav({ isOwner: false, canEarn: false, balance: "" });
    const menu = openMenu();
    expect(within(menu).queryByRole("menuitem", { name: "Earn" })).toBeNull();
    // The two entries this role legitimately keeps must survive the gate.
    expect(within(menu).getByRole("menuitem", { name: "Profile" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Servers" })).toBeTruthy();
  });

  it("still shows Earn to a plain member — the RPCs accept that role", () => {
    renderNav({ isOwner: false, canEarn: true, balance: "" });
    const menu = openMenu();
    expect(within(menu).getByRole("menuitem", { name: "Earn" })).toBeTruthy();
    // Owner-only neighbours stay hidden: this gate must not have widened.
    expect(within(menu).queryByRole("menuitem", { name: "Members" })).toBeNull();
    expect(within(menu).queryByRole("menuitem", { name: "API keys" })).toBeNull();
  });

  it("still shows Earn to an owner", () => {
    renderNav();
    const menu = openMenu();
    expect(within(menu).getByRole("menuitem", { name: "Earn" })).toBeTruthy();
  });
});
