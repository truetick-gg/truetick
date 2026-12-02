import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";
import { CopyChip } from "@/components/CopyChip";

describe("CopyChip", () => {
  beforeEach(() => {
    Object.assign(navigator, { clipboard: { writeText: vi.fn().mockResolvedValue(undefined) } });
  });

  it("copies the text to the clipboard and shows feedback", async () => {
    render(<CopyChip text="survival.truetick.gg" />);
    const btn = screen.getByRole("button", { name: /copy survival\.truetick\.gg/i });
    await act(async () => { fireEvent.click(btn); });
    expect(navigator.clipboard.writeText).toHaveBeenCalledWith("survival.truetick.gg");
    expect(screen.getByText(/copied/i)).toBeInTheDocument();
  });

  it("renders the text itself so the user can read the address", () => {
    render(<CopyChip text="flattest" />);
    expect(screen.getByText("flattest")).toBeInTheDocument();
  });

  it("uses an svg icon, not an emoji glyph, for the copy affordance", () => {
    const { container } = render(<CopyChip text="x.truetick.gg" />);
    expect(container.querySelector("svg")).not.toBeNull();
    expect(container.textContent).not.toMatch(/[⧉✓]/);
  });
});
