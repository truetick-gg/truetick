import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { RelatedLinks } from "@/components/RelatedLinks";

describe("RelatedLinks", () => {
  it("renders nothing when there are no slugs", () => {
    const { container } = render(<RelatedLinks />);
    expect(container).toBeEmptyDOMElement();
  });

  it("renders nothing when slugs resolve to nothing", () => {
    const { container } = render(<RelatedLinks slugs={["does-not-exist"]} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("resolves related slugs across collections (compare doc -> guide doc)", () => {
    render(<RelatedLinks slugs={["aternos", "how-to-make-a-minecraft-server"]} />);
    const aternosLink = screen.getByRole("link", { name: /aternos/i });
    expect(aternosLink).toHaveAttribute("href", "/compare/aternos");
    const guideLink = screen.getByRole("link", { name: /how to make a minecraft server/i });
    expect(guideLink).toHaveAttribute("href", "/guides/how-to-make-a-minecraft-server");
  });
});
