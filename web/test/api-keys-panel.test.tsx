import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({
  createApiKeyAction: vi.fn(), revokeApiKeyAction: vi.fn(),
}));

import { ApiKeysPanel } from "@/components/ApiKeysPanel";

const active = { id: "k1", name: "develop", prefix: "ttk_3NA2D", scopes: ["servers:read"], createdAtUnix: 1751328000, lastUsedAtUnix: 1751328000, revoked: false };
const revoked = { id: "k2", name: "test", prefix: "ttk_mLSG", scopes: ["servers:read"], createdAtUnix: 1751587200, lastUsedAtUnix: 0, revoked: true };

// The API keys screen printed its create form and both key tables straight on
// the body grid (live prod screenshot, 2026-09-01: twinkle cells showing
// through the rows). Each section now sits on the same .block surface the
// rest of the panel uses.
describe("ApiKeysPanel — sections on cards", () => {
  it("wraps Create key, Active keys and Revoked in separate .section-card blocks", () => {
    const { container } = render(<ApiKeysPanel keys={[active, revoked]} />);
    expect(container.querySelectorAll("section.section-card.block").length).toBe(3);
    const create = screen.getByLabelText(/key name/i).closest(".section-card");
    const act = screen.getByText("develop").closest(".section-card");
    const rev = screen.getByText("test").closest(".section-card");
    expect(create).not.toBeNull();
    expect(act).not.toBeNull();
    expect(rev).not.toBeNull();
    expect(create).not.toBe(act);
    expect(act).not.toBe(rev);
  });

  it("keeps the counts in the card titles", () => {
    render(<ApiKeysPanel keys={[active, revoked]} />);
    expect(screen.getByRole("heading", { level: 2, name: "Create key" })).toHaveClass("card-h");
    expect(screen.getByRole("heading", { level: 2, name: "Active keys (1)" })).toHaveClass("card-h");
    expect(screen.getByRole("heading", { level: 2, name: "Revoked (1)" })).toHaveClass("card-h");
  });

  it("renders only the Create card when there are no keys at all", () => {
    const { container } = render(<ApiKeysPanel keys={[]} />);
    expect(container.querySelectorAll("section.section-card").length).toBe(1);
    expect(screen.queryByRole("heading", { name: /active keys/i })).toBeNull();
  });
});
