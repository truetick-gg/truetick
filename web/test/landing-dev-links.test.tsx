import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";

// Home now renders an async server component (HeroLive). This suite is about
// the dev-platform links, so stub the hero rather than drive a fetch here —
// HeroLive has its own coverage in hero-live.test.tsx.
vi.mock("@/components/landing/HeroLive", () => ({ HeroLive: () => <div /> }));
// Same for the Free card's live regions (async, reads the control plane) —
// covered in free-regions.test.tsx.
vi.mock("@/components/landing/FreeRegions", () => ({ FreeRegions: () => null }));

import Home from "@/app/(marketing)/page";

describe("landing dev-platform links", () => {
  it("renders the dev teaser and links to /developers and docs", () => {
    render(<Home />);
    // the CLI snippet moved to /developers; the landing keeps the links
    expect(screen.getAllByRole("link").some(a => a.getAttribute("href") === "/developers")).toBe(true);
    expect(screen.getAllByRole("link").some(a => a.getAttribute("href") === "https://docs.truetick.gg")).toBe(true);
  });
});
