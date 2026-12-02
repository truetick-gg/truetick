import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ChangeRegionCard } from "@/components/server/ChangeRegionCard";

// The confirmation only exists after a region is picked — the control is a
// deliberate two-step. Every test that asserts on the confirmation's text has
// to take that step first.
function openConfirmation() {
  fireEvent.click(screen.getByRole("button", { name: "Europe" }));
}

// Every router-using client component in this suite mocks next/navigation
// this same way (e.g. test/external-backend.test.tsx) — jsdom's render() has
// no App Router context to satisfy useRouter() otherwise.
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({ changeServerRegionAction: vi.fn(async () => ({})) }));

const regions = [
  { region: "na", label: "North America", eligible: false, reason: "this server is already in NA" },
  { region: "eu", label: "Europe", eligible: true, reason: "" },
];

// Every render in this suite goes through here so a new prop is added in one
// place. hostname is the server's REAL address (whole-branch review, MINOR 3)
// and custom domains default to "none", the shape almost every server has.
function renderCard(props: Partial<Parameters<typeof ChangeRegionCard>[0]> = {}) {
  return render(
    <ChangeRegionCard
      id="s1"
      hostname="s1.truetick.gg"
      currentRegion="na"
      sizeMb={0}
      regions={regions}
      hasExtraPorts={false}
      hasCustomDomains={false}
      {...props}
    />,
  );
}

describe("ChangeRegionCard", () => {
  it("shows the reason next to a region it cannot move to", () => {
    renderCard();
    expect(screen.getByText(/already in NA/i)).toBeInTheDocument();
  });

  it("names the cost before the owner confirms: downtime, latency, ports", () => {
    renderCard({ sizeMb: 512, hasExtraPorts: true });
    openConfirmation();
    const card = screen.getByTestId("change-region");
    expect(card.textContent).toMatch(/unavailable while its world is copied/i);
    expect(card.textContent).toMatch(/latency/i);
    expect(card.textContent).toMatch(/Bedrock|extra port/i);
  });

  // The honesty invariant as a test (project hard rule 5): we have never
  // measured a cross-ocean copy, so the card must not print a duration. It may
  // print the measured world size and nothing else numeric.
  it("prints no invented minutes", () => {
    renderCard({ sizeMb: 512 });
    openConfirmation();
    expect(screen.getByTestId("change-region").textContent).not.toMatch(/\bminutes?\b|\bseconds?\b|~\s*\d/);
  });

  // 0 means "not measured" on the wire (see the proto comment on
  // move_size_mb). Printing "0 MB" would be a measured-looking zero that is
  // not a measurement — the same class of claim hard rule 5 forbids.
  it("prints no size when the size was not measured", () => {
    renderCard();
    openConfirmation();
    expect(screen.getByTestId("change-region").textContent).not.toMatch(/0\s*MB/i);
  });

  // Fix round 1 (Important): a role="dialog" panel that offers no keyboard
  // way out is worse than SupportWidget.tsx's own dialog, a lighter-stakes
  // panel in this same codebase that already closes on Escape.
  it("closes the confirmation on Escape", () => {
    renderCard();
    openConfirmation();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  // A keyboard user should land inside the panel that just appeared, not
  // back at the top of the page — the confirm button is the sensible target.
  it("moves focus to the confirm button when the panel opens", () => {
    renderCard();
    openConfirmation();
    expect(screen.getByRole("button", { name: "Move to Europe" })).toHaveFocus();
  });

  // MINOR 3: the card printed the literal placeholder "<id>.truetick.gg" at an
  // owner whose real address is on the same screen. The page has the hostname;
  // it is passed in.
  it("names the server's real address, not a placeholder", () => {
    renderCard({ hostname: "coolsmp.truetick.gg" });
    openConfirmation();
    const card = screen.getByTestId("change-region");
    expect(card.textContent).toContain("coolsmp.truetick.gg");
    expect(card.textContent).not.toContain("<id>");
  });

  // IMPORTANT 3: the card says the address does not change, which is true of
  // the platform hostname and not of a custom domain the customer pointed at
  // an A record — internal/api/domains.go hands out the owning NODE's IP for
  // that, and a region change moves the server to a different machine. Nothing
  // repoints a record living in someone else's DNS.
  it("warns that a custom domain's A record will need re-pointing", () => {
    renderCard({ hasCustomDomains: true });
    openConfirmation();
    expect(screen.getByTestId("change-region").textContent).toMatch(/A record/);
  });

  // ...and says nothing about A records to the overwhelming majority who have
  // no custom domain at all. An unconditional warning about something the
  // owner does not have is noise that trains people to skip the list where the
  // real consequences are.
  it("says nothing about custom domains when the server has none", () => {
    renderCard();
    openConfirmation();
    expect(screen.getByTestId("change-region").textContent).not.toMatch(/A record/);
  });
});
