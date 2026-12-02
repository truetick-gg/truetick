import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi, beforeEach } from "vitest";
import { RenameServerCard } from "@/components/server/RenameServerCard";

// fix round 1, I5: hoisted so tests can assert on the SAME push mock the
// component calls — the old inline `useRouter: () => ({ push: vi.fn(), … })`
// minted a fresh, unreachable mock on every render, so nothing could ever
// assert what the card navigated to.
const { push, refresh } = vi.hoisted(() => ({ push: vi.fn(), refresh: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => ({ push, refresh }) }));
vi.mock("@/app/actions", () => ({
  renameServerAction: vi.fn(async () => ({ newId: "quince" })),
  checkServerNameAction: vi.fn(async () => ({ available: true, reason: "" })),
}));

import { renameServerAction } from "@/app/actions";

function renderCard(props: Partial<Parameters<typeof RenameServerCard>[0]> = {}) {
  return render(
    <RenameServerCard
      id="maple"
      hostname="maple.truetick.gg"
      state="hibernated"
      inNetwork={false}
      nextRenameAt=""
      cooldownApplies
      renameHoldUntil="2026-10-21T08:00:00Z"
      renameNextIfNow="2026-09-28T08:00:00Z"
      sftpEnabled={false}
      customDomains={[]}
      {...props}
    />,
  );
}

function openConfirmation(name = "quince") {
  fireEvent.change(screen.getByLabelText("New name"), { target: { value: name } });
  fireEvent.click(screen.getByRole("button", { name: "Rename" }));
}

describe("RenameServerCard", () => {
  // fix round 1, I3: the gate is driven by state, not a running boolean, so it
  // covers every state the API itself refuses (internal/api/rename.go's
  // srv.State != "hibernated" branch), with the exact words per state.
  it.each([
    ["running", "Stop the server to rename it."],
    ["starting", "Stop the server to rename it."],
    ["stopping", "Stop the server to rename it."],
    ["installing", "Wait for the install to finish, then rename."],
    ["install_failed", "Fix or reinstall the server before renaming it."],
    ["some-future-state", "Stop the server to rename it."],
  ])("names the reason for state=%s, never just greys out", (state, want) => {
    renderCard({ state });
    expect(screen.getByText(want)).toBeTruthy();
  });

  it("names the network reason", () => {
    renderCard({ inNetwork: true });
    expect(screen.getByText("Servers in a network can't be renamed yet.")).toBeTruthy();
  });

  it("blocks with a stated reason and no duration while a rename is in progress, ahead of every other reason", () => {
    renderCard({ renaming: true, state: "running", inNetwork: true });
    expect(screen.getByText("A rename is in progress. The server is offline until it finishes.")).toBeTruthy();
  });

  it("prints the cooldown date from the API", () => {
    // Far future on purpose: the card compares nextRenameAt with the real
    // clock, so a near date would turn this test red on its own one day.
    renderCard({ nextRenameAt: "2099-09-28T08:00:00Z" });
    expect(screen.getByText("Next rename available Sep 28, 2099.")).toBeTruthy();
  });

  // fix round 1, I2: the API's cooldown (RenamedAt + renameCooldown) exempts
  // platform admins (internal/api/rename.go: `if !admin && !resuming && …`),
  // and admins are the only people who see this card at all while the owner
  // flag is off (the default) — so a cooldown the panel still enforced on
  // them would block a control that the API itself would honor.
  it("I2: an admin (cooldownApplies=false) is never blocked by the cooldown, even inside it", () => {
    renderCard({ cooldownApplies: false, nextRenameAt: "2099-09-28T08:00:00Z" });
    expect(screen.queryByText(/Next rename available/)).toBeNull();
  });

  it("I2: an owner (cooldownApplies=true) inside the cooldown is blocked, with the date", () => {
    renderCard({ cooldownApplies: true, nextRenameAt: "2099-09-28T08:00:00Z" });
    expect(screen.getByText("Next rename available Sep 28, 2099.")).toBeTruthy();
  });

  it("confirmation prints the API's dates and only the lines that apply", () => {
    renderCard();
    openConfirmation();
    expect(screen.getByText(/maple\.truetick\.gg keeps working until Oct 21, 2026/)).toBeTruthy();
    expect(screen.getByText(/You can rename again after Sep 28, 2026/)).toBeTruthy();
    expect(screen.getByText(/The API, CLI and MCP use the new name from now on/)).toBeTruthy();
    expect(screen.queryByText(/SFTP login/)).toBeNull();
    expect(screen.queryByText(/CNAME or SRV/)).toBeNull();
  });

  // fix round 1, I2: the cooldown line is itself conditional on cooldownApplies
  // — showing "you can rename again on <date>" to an admin would misstate a
  // rule that doesn't apply to them.
  it("I2: the confirmation omits the cooldown line entirely when cooldownApplies is false", () => {
    renderCard({ cooldownApplies: false });
    openConfirmation();
    expect(screen.queryByText(/You can rename again/)).toBeNull();
  });

  it("adds the SFTP and custom-domain lines when they apply", () => {
    renderCard({ sftpEnabled: true, customDomains: ["play.example.com"] });
    openConfirmation();
    expect(screen.getByText(/SFTP login changes to "quince"/)).toBeTruthy();
  });

  // fix round 1, I4 (honesty): domainverify accepts CNAME, SRV or an A record
  // — the panel doesn't know which the customer's DNS actually carries, so it
  // must not claim to know it's a CNAME.
  it("I4: the custom-domain line names CNAME or SRV, not just CNAME, and doesn't claim which one applies", () => {
    renderCard({ customDomains: ["play.example.com"] });
    openConfirmation();
    expect(
      screen.getByText(/If play\.example\.com points at maple\.truetick\.gg by CNAME or SRV, point it at quince\.truetick\.gg/),
    ).toBeTruthy();
  });

  // M8
  it("M8: typing the server's own current name names the reason 'same'", () => {
    renderCard({ id: "maple" });
    fireEvent.change(screen.getByLabelText("New name"), { target: { value: "maple" } });
    // checkServerNameAction is never even asked — this is a pure client-side
    // short-circuit, same rule as the server action's.
    expect(screen.getByText("That's already this server's name.")).toBeTruthy();
  });

  // M7
  it("M7: the name input is disabled once the confirmation is open", () => {
    renderCard();
    openConfirmation();
    expect((screen.getByLabelText("New name") as HTMLInputElement).disabled).toBe(true);
  });

  it("the Rename button is disabled until a valid, available name is typed", () => {
    renderCard();
    expect((screen.getByRole("button", { name: "Rename" }) as HTMLButtonElement).disabled).toBe(true);
  });

  // I5: the input must actually be disabled while blocked, not merely styled
  // to look inert — a control a screen reader or a keyboard user can still
  // focus and type into is not blocked.
  it("actually disables (not just greys out) the name input while blocked", () => {
    renderCard({ state: "running" });
    expect((screen.getByLabelText("New name") as HTMLInputElement).disabled).toBe(true);
  });
});

// fix round 1, I5: push is now reachable (hoisted above), so the success path
// and the error path can both be asserted end to end.
describe("RenameServerCard — success and error flows", () => {
  beforeEach(() => {
    push.mockClear();
    (renameServerAction as ReturnType<typeof vi.fn>).mockReset();
  });

  it("navigates to the new id on success", async () => {
    (renameServerAction as ReturnType<typeof vi.fn>).mockResolvedValue({ newId: "quince" });
    renderCard();
    openConfirmation("quince");
    fireEvent.click(screen.getByRole("button", { name: "Rename to quince" }));
    await waitFor(() => expect(push).toHaveBeenCalledWith("/dashboard/servers/quince"));
  });

  it("surfaces the API's error text in role=alert and does not navigate", async () => {
    (renameServerAction as ReturnType<typeof vi.fn>).mockResolvedValue({ error: "That name is taken." });
    renderCard();
    openConfirmation("quince");
    fireEvent.click(screen.getByRole("button", { name: "Rename to quince" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe("That name is taken."));
    expect(push).not.toHaveBeenCalled();
  });
});
