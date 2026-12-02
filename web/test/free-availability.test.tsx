import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { FreeAvailability } from "@/components/landing/FreeAvailability";

// Multi-region honest states (free-page NA-awareness fix, ADR-0044 aftermath):
// the card now receives EVERY free-enabled region (freeSlotsTotal > 0) and
// renders each region's real existence count (freeSlotsOpen/Total) and real
// wake cap (wakeSlots) — all four numbers come straight from
// GetFreeAvailability, nothing is invented or summed away. CTA logic is
// pool-wide: any region with an open slot -> Claim; every region full ->
// waitlist; no free-enabled regions at all -> honest "not available yet".
const EU = { code: "eu", freeSlotsTotal: 2, freeSlotsOpen: 1, wakeSlots: 2 };
const NA = { code: "na", freeSlotsTotal: 2, freeSlotsOpen: 2, wakeSlots: 2 };

describe("FreeAvailability (multi-region)", () => {
  it("renders one honest availability line per free-enabled region", () => {
    render(<FreeAvailability regions={[EU, NA]} />);
    expect(screen.getByText(/EU/)).toBeInTheDocument();
    expect(screen.getByText(/NA/)).toBeInTheDocument();
    expect(screen.getByText(/1 of 2 free servers open/i)).toBeInTheDocument();
    expect(screen.getByText(/2 of 2 free servers open/i)).toBeInTheDocument();
  });

  it("states each region's real wake cap ('up to N awake at once')", () => {
    render(<FreeAvailability regions={[EU, NA]} />);
    expect(screen.getAllByText(/up to 2 awake at once/i).length).toBe(2);
  });

  it("any region open: Claim CTA to /signup?intent=free, no waitlist CTA", () => {
    render(<FreeAvailability regions={[{ ...EU, freeSlotsOpen: 0 }, NA]} />);
    const cta = screen.getByRole("link", { name: /claim a free server/i });
    expect(cta.getAttribute("href")).toBe("/signup?intent=free");
    expect(screen.queryByRole("link", { name: /join the waitlist/i })).toBeNull();
  });

  it("every region full: honest 'full' + waitlist CTA, no false availability", () => {
    render(
      <FreeAvailability regions={[{ ...EU, freeSlotsOpen: 0 }, { ...NA, freeSlotsOpen: 0 }]} />
    );
    expect(screen.getByText(/full/i)).toBeInTheDocument();
    const cta = screen.getByRole("link", { name: /join the waitlist/i });
    expect(cta.getAttribute("href")).toBe("/signup?intent=free&waitlist=1");
    expect(screen.queryByRole("link", { name: /claim a free server/i })).toBeNull();
  });

  it("no free-enabled regions: honest 'not available yet', no CTA claiming availability", () => {
    render(<FreeAvailability regions={[]} />);
    expect(screen.getByText(/not available yet/i)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /claim a free server/i })).toBeNull();
    expect(screen.queryByRole("link", { name: /join the waitlist/i })).toBeNull();
  });

  // Version-skew guard preserved from the single-region card: a region whose
  // wakeSlots reads 0 (older control-plane) must not render an "up to 0
  // awake" nonsense sentence — its numbers line is already honest alone.
  it("wakeSlots=0 for a region: that region's 'awake at once' sentence is absent", () => {
    render(<FreeAvailability regions={[{ ...EU, wakeSlots: 0 }]} />);
    expect(screen.queryByText(/awake at once/i)).toBeNull();
    expect(screen.getByText(/1 of 2 free servers open/i)).toBeInTheDocument();
  });

  // The card never claims a region it wasn't given: a single-region pool
  // renders exactly one region line (no phantom second region).
  it("single free region renders exactly one region line", () => {
    render(<FreeAvailability regions={[EU]} />);
    expect(screen.getAllByText(/free servers open/i).length).toBe(1);
    expect(screen.queryByText(/NA/)).toBeNull();
  });
});
