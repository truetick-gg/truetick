import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { StaleNotice } from "@/components/server/StaleNotice";

describe("StaleNotice", () => {
  it("says how old the shown data is, in whole seconds from the real read time", () => {
    render(<StaleNotice staleSince={1_000_000} now={1_012_400} />);
    expect(screen.getByRole("status")).toHaveTextContent(
      "Can't reach TrueTick right now. Showing this server as of 12 s ago. Retrying automatically. Some panels may be empty until it's back.",
    );
  });

  it("never shows a negative age", () => {
    render(<StaleNotice staleSince={1_000_000} now={999_000} />);
    expect(screen.getByRole("status")).toHaveTextContent("as of 0 s ago");
  });
});
