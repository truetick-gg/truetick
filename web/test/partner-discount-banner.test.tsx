import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { PartnerDiscountBanner } from "@/components/dashboard/PartnerDiscountBanner";

describe("PartnerDiscountBanner", () => {
  it("renders nothing when the account has no effective discount (honest empty state)", () => {
    const { container } = render(<PartnerDiscountBanner discountBps={0} />);
    expect(container).toBeEmptyDOMElement();
  });
  it("names the percent and the end date", () => {
    render(<PartnerDiscountBanner discountBps={5000} discountUntil="2026-12-02T00:00:00Z" />);
    expect(screen.getByText(/Partner discount/i)).toBeInTheDocument();
    expect(screen.getByText(/50% off every charge/)).toBeInTheDocument();
    expect(screen.getByText(/until/)).toBeInTheDocument();
    expect(screen.getByText(/already include it/)).toBeInTheDocument();
  });
});

describe("PartnerDiscountBanner comp", () => {
  it("says free, not 100% off, for a comp", () => {
    render(<PartnerDiscountBanner discountBps={10000} discountUntil="2026-12-01T23:59:59Z" />);
    expect(screen.getByText(/Your servers run free until/)).toBeTruthy();
    expect(screen.queryByText(/100% off/)).toBeNull();
  });
});
