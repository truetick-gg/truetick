import { describe, it, expect } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { render, screen } from "@testing-library/react";
import { ShutdownBanner, SHUTDOWN_DAY, SHUTDOWN_REQUESTS_UNTIL } from "@/components/ShutdownBanner";

// The shutdown banner names the same day as the control plane's gate
// (internal/api/shutdown.go ServiceClosesOn) and the shutdown email, and sits
// on both the marketing pages and the panel.
describe("the shutdown banner", () => {
  it("names the day, what is closed and what to do", () => {
    render(<ShutdownBanner />);
    const b = screen.getByRole("status");
    expect(b).toHaveTextContent(`TrueTick is shutting down on ${SHUTDOWN_DAY}.`);
    expect(b).toHaveTextContent("New servers, sign-ups and top-ups are closed.");
    expect(b).toHaveTextContent("Backups");
    expect(b).toHaveTextContent(`support@truetick.gg by ${SHUTDOWN_REQUESTS_UNTIL}`);
    expect(b).toHaveTextContent("Credit you paid for and didn't spend is refundable");
  });

  it("matches the control plane's closing day", () => {
    const go = readFileSync(resolve(__dirname, "../../internal/api/shutdown.go"), "utf8");
    expect(go).toContain(`const ServiceClosesOn = "${SHUTDOWN_DAY}"`);
    expect(go).toContain(`const ServiceRequestsUntil = "${SHUTDOWN_REQUESTS_UNTIL}"`);
  });

  // 2026-11-05: TrueTick stays open (founder) — the shutdown banner came off
  // every surface; the EMERALD strip that replaced it is gone too (test/no-emerald.test.tsx).
  it("is gone from both layouts and /signup", () => {
    for (const f of ["app/(marketing)/layout.tsx", "app/dashboard/layout.tsx", "app/signup/page.tsx"]) {
      expect(readFileSync(resolve(__dirname, "..", f), "utf8")).not.toContain("<ShutdownBanner />");
    }
  });
});
