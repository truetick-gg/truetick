import { describe, it, expect, vi } from "vitest";
import { render } from "@testing-library/react";

// Same convention as test/admin-contributions-page.test.tsx: mock the
// server-only boundary + data layer, render the real async server component.
vi.mock("server-only", () => ({}));
vi.mock("@/lib/session", () => ({
  requireStaff: vi.fn(async () => ({
    accountId: "admin1", email: "admin@x.test", role: "admin", emailVerified: true,
    sessionEpoch: 0, userId: "u-admin", memberRole: "member",
  })),
}));
vi.mock("@/lib/api", () => ({ adminListAssistantThreads: vi.fn() }));

import AdminAssistantPage from "@/app/dashboard/admin/assistant/page";
import { adminListAssistantThreads } from "@/lib/api";

const row = (id: string) => ({
  id, serverId: "srv", accountId: "acc", userId: "u", model: "claude-opus-5-5",
  createdAt: "2026-09-22T10:00:00Z", lastAt: "2026-09-22T10:05:00Z",
  escalated: false, solved: null, costMicros: 1200, messages: 3,
});

describe("admin assistant page", () => {
  // Final review M2: the control plane returns at most the latest 200
  // threads (internal/assistant/handler.go adminThreads). "200 threads"
  // would read as the all-time total once the cap is hit.
  it("labels the count as the latest threads, capped at 200", async () => {
    (adminListAssistantThreads as ReturnType<typeof vi.fn>).mockResolvedValue([row("t1"), row("t2")]);
    const { container } = render(await AdminAssistantPage());
    expect(container.textContent).toMatch(/Latest 2 threads \(up to 200\) · 0 escalated · 0 marked solved/);
  });
});
