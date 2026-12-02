import { describe, it, expect } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { render, screen } from "@testing-library/react";
import { BlockByteStrip, CLOSING_DAY, BLOCKBYTE_CODE, BLOCKBYTE_URL } from "@/components/BlockByteStrip";

// The closing strip (founder, 2026-11-10): the day TrueTick closes, what to do
// before it, and the host that set up a code for people moving on. It sits
// where the EMERALD strip sat.
describe("the BlockByte strip", () => {
  it("names the closing day, the backups, the host and the code", () => {
    render(<BlockByteStrip />);
    const s = screen.getByRole("status");
    expect(s).toHaveTextContent(`TrueTick closes on ${CLOSING_DAY}.`);
    expect(s).toHaveTextContent("Download your worlds from your server's Backups before then.");
    expect(s).toHaveTextContent(`BlockByte gives TrueTick customers a discount with the code ${BLOCKBYTE_CODE} at blockbyte.host.`);
  });

  it("links to BlockByte's own site", () => {
    render(<BlockByteStrip />);
    expect(BLOCKBYTE_URL).toBe("https://blockbyte.host/");
    expect(screen.getByRole("link", { name: "blockbyte.host" })).toHaveAttribute("href", BLOCKBYTE_URL);
  });

  // The size of the discount is BlockByte's to set and change; a number here
  // would be one nothing in this repo can trace (hard rule 5).
  it("prints no size for the discount", () => {
    render(<BlockByteStrip />);
    expect(screen.getByRole("status").textContent).not.toMatch(/\d\s?%|\bpercent\b/i);
  });

  it("closes on the day the free period ends in the control plane", () => {
    const go = readFileSync(resolve(__dirname, "../../cmd/controlplane/main.go"), "utf8");
    expect(go).toContain("api.SignupCompUntil = time.Date(2026, 12, 1, 23, 59, 59, 0, time.UTC)");
    expect(CLOSING_DAY).toBe("December 1, 2026");
  });

  it("is on the marketing pages, in the panel and on /signup", () => {
    for (const f of ["app/(marketing)/layout.tsx", "app/dashboard/layout.tsx", "app/signup/page.tsx"]) {
      expect(readFileSync(resolve(__dirname, "..", f), "utf8")).toContain("<BlockByteStrip />");
    }
  });
});
