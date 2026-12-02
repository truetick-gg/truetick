import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen } from "@testing-library/react";

// Pages that act on the ACTIVE account (CLI grant, API keys, wallet, new
// server) name it for a user in more than one account: with login opening the
// last-used account, working in someone else's is the normal state for a
// whole session, and "your account" would be ambiguous.
const { switchAccountAction } = vi.hoisted(() => ({ switchAccountAction: vi.fn(async () => ({})) }));
vi.mock("@/app/actions", () => ({ switchAccountAction }));

import { ActiveAccountNotice } from "@/components/ActiveAccountNotice";

const two = [
  { accountId: "acc-home", name: "joey@x.com" },
  { accountId: "acc-cedar", name: "host@x.com" },
];

describe("ActiveAccountNotice", () => {
  beforeEach(() => vi.clearAllMocks());

  it("names the active account and offers a switch to each other one", async () => {
    render(<ActiveAccountNotice accounts={two} activeAccountId="acc-cedar" lead="The CLI will get a key for" />);
    const note = screen.getByTestId("active-account-notice");
    expect(note.textContent).toMatch(/The CLI will get a key for host@x\.com\./);
    expect(note.textContent).toContain("joey@x.com");
    screen.getByRole("button", { name: "Switch" }).click();
    await vi.waitFor(() => expect(switchAccountAction).toHaveBeenCalledWith("acc-home"));
  });

  it("says nothing for one account, or when the list couldn't be read ([])", () => {
    const { container } = render(<ActiveAccountNotice accounts={[two[1]]} activeAccountId="acc-cedar" lead="x" />);
    expect(container.textContent).toBe("");
    const empty = render(<ActiveAccountNotice accounts={[]} activeAccountId="acc-cedar" lead="x" />);
    expect(empty.container.textContent).toBe("");
  });
});
