import { describe, it, expect, beforeEach } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { ReviewAsk } from "@/components/ReviewAsk";

const URL = "https://www.trustpilot.com/review/truetick.gg";

describe("ReviewAsk", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it("renders an external link to the trustpilot review page", () => {
    render(<ReviewAsk url={URL} />);
    const link = screen.getByRole("link", { name: /review on trustpilot/i });
    expect(link).toHaveAttribute("href", URL);
    expect(link.getAttribute("rel")).toContain("noopener");
    expect(link).toHaveAttribute("target", "_blank");
  });

  it("asks for an honest review, good or bad", () => {
    render(<ReviewAsk url={URL} />);
    expect(screen.getByText(/good or bad/i)).toBeInTheDocument();
  });

  it("hides after dismiss and stays hidden on next render", () => {
    const { unmount } = render(<ReviewAsk url={URL} />);
    fireEvent.click(screen.getByRole("button", { name: /dismiss/i }));
    expect(screen.queryByRole("link", { name: /review on trustpilot/i })).toBeNull();
    unmount();
    render(<ReviewAsk url={URL} />);
    expect(screen.queryByRole("link", { name: /review on trustpilot/i })).toBeNull();
  });
});
