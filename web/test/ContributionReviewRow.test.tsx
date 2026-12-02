import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";

// Fix-round-1/5, Important 3: no test referenced this component at all before
// this file — the page test's `/\$5\.00/` assertion only ever matched the
// "Reserved: $5.00" TEXT, never the amount <input>'s own max/defaultValue.
// Deleting the `max` attribute (or wiring it to the kind's live tariff
// instead of the row's reservedMicros) would have kept every test in this
// repo green before this file existed.
vi.mock("@/app/actions", () => ({ reviewContributionAction: vi.fn() }));

import { ContributionReviewRow } from "@/components/admin/ContributionReviewRow";

describe("ContributionReviewRow", () => {
  it("prefills and caps the amount field from the ROW's own reserved reward, not a tariff", () => {
    render(<ContributionReviewRow id="c1" reservedMicros={5_000_000} />);
    const input = screen.getByLabelText("Amount to credit, USD") as HTMLInputElement;
    expect(input.max).toBe("5.00");
    expect(input.defaultValue).toBe("5.00");
  });

  // 2_499_999 micros = $2.499999 — not a whole cent. Rounding UP would let
  // the untouched field ask for more than was ever reserved; leaving it
  // un-rounded would fail the field's own step="0.01" constraint and block
  // submission of a field the reviewer never touched at all.
  it("rounds a non-cent reserved amount DOWN to whole cents, never up past the reserved bound", () => {
    render(<ContributionReviewRow id="c1" reservedMicros={2_499_999} />);
    const input = screen.getByLabelText("Amount to credit, USD") as HTMLInputElement;
    expect(input.max).toBe("2.49");
    expect(input.defaultValue).toBe("2.49");
  });

  it("carries the contribution id and decision=approve as hidden fields on the approve form", () => {
    const { container } = render(<ContributionReviewRow id="c1" reservedMicros={5_000_000} />);
    const idField = container.querySelector('form input[name="id"]') as HTMLInputElement;
    const decisionField = container.querySelector('form input[name="decision"]') as HTMLInputElement;
    expect(idField.value).toBe("c1");
    expect(decisionField.value).toBe("approve");
  });

  it("the reject reason textarea has an accessible label, not just a placeholder", () => {
    render(<ContributionReviewRow id="c1" reservedMicros={5_000_000} />);
    fireEvent.click(screen.getByText("Reject…"));
    // getByLabelText throws if the only accessible name comes from a
    // placeholder — this fails red until the field carries a real label/
    // aria-label, exactly like the amount field's own aria-label above.
    const reason = screen.getByLabelText(/reason/i) as HTMLTextAreaElement;
    expect(reason.tagName).toBe("TEXTAREA");
    expect(reason.required).toBe(true);
  });

  it("reveals the reject form (with its own hidden id + decision=reject) only after clicking Reject…", () => {
    const { container } = render(<ContributionReviewRow id="c9" reservedMicros={1_000_000} />);
    expect(container.querySelectorAll('input[value="reject"]')).toHaveLength(0);
    fireEvent.click(screen.getByText("Reject…"));
    const forms = container.querySelectorAll("form");
    expect(forms).toHaveLength(2); // approve form + now-revealed reject form
    const rejectIdField = container.querySelector('input[name="decision"][value="reject"]');
    expect(rejectIdField).toBeTruthy();
    expect(container.querySelector('form input[name="id"][value="c9"]')).toBeTruthy();
  });
});
