import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("@/lib/links", () => ({ DOCS_URL: "https://docs.truetick.gg", DISCORD_INVITE: "https://discord.gg/example" }));
import { MarketingFooter } from "@/components/landing/MarketingFooter";

// UI/UX audit 2026-09-23 (wave 3): the footer's "Discord" link went to
// /#objections (a landing FAQ block), not to Discord.
describe("MarketingFooter", () => {
  it("Discord goes to the invite, in a new tab", () => {
    render(<MarketingFooter />);
    const a = screen.getByRole("link", { name: /^discord/i });
    expect(a).toHaveAttribute("href", "https://discord.gg/example");
    expect(a).toHaveAttribute("target", "_blank");
    expect(a).toHaveAttribute("rel", expect.stringContaining("noopener"));
  });

  it("the external uptime page is marked as external", () => {
    render(<MarketingFooter />);
    const a = screen.getByRole("link", { name: /^uptime/i });
    expect(a).toHaveAttribute("target", "_blank");
    expect(a.textContent).toContain("↗");
  });
});
