import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import { DiscordCommunity } from "@/components/DiscordCommunity";

vi.mock("@/app/actions", () => ({
  createGuildLinkCodeAction: vi.fn(async () => ({})),
  unbindGuildServerAction: vi.fn(async () => ({})),
}));

const unbound = { bound: false, guildId: "", bridgeChannelId: "", whitelistRoleIds: [], broken: false };

describe("DiscordCommunity invite step", () => {
  it("links the invite so step 2 is clickable, not just prose", () => {
    const invite = "https://discord.com/oauth2/authorize?client_id=1&permissions=3136&integration_type=0&scope=bot+applications.commands";
    render(<DiscordCommunity serverId="s1" binding={unbound} botInvite={invite} />);
    const link = screen.getByRole("link", { name: /invite the bot/i });
    expect(link.getAttribute("href")).toBe(invite);
  });

  it("keeps the step as plain text when no invite is configured", () => {
    render(<DiscordCommunity serverId="s1" binding={unbound} botInvite="" />);
    expect(screen.queryByRole("link", { name: /invite the bot/i })).toBeNull();
    expect(screen.getByText(/invite the bot to your discord server/i)).toBeTruthy();
  });
});
