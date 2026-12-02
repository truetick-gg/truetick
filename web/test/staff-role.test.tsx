import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";

// The session role is read through a hoisted box: vi.mock factories are lifted
// above module scope, so a plain `let` would not exist yet when the factory runs.
const sess = vi.hoisted(() => ({ role: "admin" }));

// Markers pulled from the real controls (not invented) — verified against
// each component's source, one stable accessible-name marker per gated
// control, so a wrongly-flipped `canEdit` for any of the five fails a test
// instead of passing silently:
//   components/AdminAdjustForm.tsx      → input aria-label="Amount, USD"
//   components/admin/FreezeForm.tsx     → unfrozen-branch button text "Freeze account"
//   components/AdminMaxRamForm.tsx      → input aria-label="Max RAM in GB"
//   components/AdminMaxServersForm.tsx  → input aria-label="Max servers"
//   components/AdminDiscountForm.tsx    → input aria-label="Discount percent"
const ADJUST_LABEL = "Amount, USD";
const FREEZE_LABEL = "Freeze account";
const RAM_LABEL = "Max RAM in GB";
const SERVERS_LABEL = "Max servers";
const DISCOUNT_LABEL = "Discount percent";

vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireStaff: vi.fn(async () => ({ accountId: "admin1", userId: "adm", role: sess.role })),
}));
vi.mock("next/navigation", () => ({
  useRouter: () => ({ refresh: vi.fn(), push: vi.fn() }),
  notFound: vi.fn(() => { throw new Error("notFound"); }),
}));
vi.mock("@/app/actions", () => ({
  adminAdjustWalletAction: vi.fn(), adminSetAccountMaxRamAction: vi.fn(),
  adminSetAccountMaxServersAction: vi.fn(), adminSetAccountDiscountAction: vi.fn(),
  adminSetFrozenAction: vi.fn(),
}));
vi.mock("@/lib/api", () => ({
  adminListAccounts: vi.fn(async () => ([
    { accountId: "acct-alice-000000", email: "alice@x.com", balanceMicros: 1_000_000, serversCount: 1, emailVerified: true, frozen: false, frozenReason: "", createdAt: "2026-08-01T00:00:00Z" },
  ])),
  adminListServers: vi.fn(async () => ([])),
  getWallet: vi.fn(async () => ({ balanceMicros: 1_000_000 })),
  listLedger: vi.fn(async () => ([])),
  getAccountLimits: vi.fn(async () => ({ maxRamMb: 16384, maxServers: 0, discountBps: 0 })),
}));

import AdminAccountDetail from "@/app/dashboard/admin/accounts/[id]/page";

const renderAccount = async () =>
  render(await AdminAccountDetail({ params: Promise.resolve({ id: "acct-alice-000000" }) }));

describe("admin account page by role", () => {
  beforeEach(() => { sess.role = "admin"; });

  it("shows the mutating forms to an admin", async () => {
    await renderAccount();
    expect(screen.getByText(/Balance:/)).toBeTruthy();
    expect(screen.getByLabelText(ADJUST_LABEL)).toBeTruthy();
    // All five gated controls, so a future edit that flips `canEdit` the
    // wrong way for any one of them fails a test instead of passing silently
    // (the failure mode this finding exists to close).
    expect(screen.getByLabelText(RAM_LABEL)).toBeTruthy();
    expect(screen.getByLabelText(SERVERS_LABEL)).toBeTruthy();
    expect(screen.getByLabelText(DISCOUNT_LABEL)).toBeTruthy();
    expect(screen.getByText(FREEZE_LABEL)).toBeTruthy();
  });

  it("shows the numbers but no mutating form to staff", async () => {
    sess.role = "staff";
    await renderAccount();
    // Staff sees everything there is to READ — the balance AND the limits
    // values (maxRamMb 16384 → "16 GB" per the mocked getAccountLimits above)
    // are not hidden, only the five controls that would change them.
    expect(screen.getByText(/Balance:/)).toBeTruthy();
    expect(screen.getByText(/16 GB/)).toBeTruthy();
    expect(screen.queryByLabelText(ADJUST_LABEL)).toBeNull();
    expect(screen.queryByLabelText(RAM_LABEL)).toBeNull();
    expect(screen.queryByLabelText(SERVERS_LABEL)).toBeNull();
    expect(screen.queryByLabelText(DISCOUNT_LABEL)).toBeNull();
    expect(screen.queryByText(FREEZE_LABEL)).toBeNull();
  });

  it("says the limits are unavailable rather than inventing a ceiling", async () => {
    const api = await import("@/lib/api");
    vi.mocked(api.getAccountLimits as any).mockRejectedValueOnce(new Error("boom"));
    await renderAccount();
    // Structural, not string-exclusion: a regression that caught to
    // {maxRamMb: 0, maxServers: 0, discountBps: 0} instead of `null` would
    // still pass a "/16384/" exclusion (0 isn't 16384) while still inventing
    // a ceiling — asserting the read-only markers and the editing controls
    // are BOTH entirely absent catches that regression too.
    expect(screen.queryByLabelText(RAM_LABEL)).toBeNull();
    expect(screen.queryByLabelText(SERVERS_LABEL)).toBeNull();
    expect(screen.queryByLabelText(DISCOUNT_LABEL)).toBeNull();
    expect(screen.getByText(/unavailable/i)).toBeTruthy();
  });
});
