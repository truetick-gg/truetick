import { describe, it, expect, vi } from "vitest";
import { render, screen } from "@testing-library/react";

// The live widgets suspend forever here: the page must still render around
// them. Before 2026-09-26 the whole landing waited for them — a slow control
// plane held the first byte for up to HERO_STATUS_TIMEOUT_MS.
const never = new Promise<never>(() => {});
vi.mock("@/components/landing/HeroLive", () => ({ HeroLive: () => { throw never; } }));
vi.mock("@/components/landing/FreeRegions", () => ({ FreeRegions: () => { throw never; } }));

import Home from "@/app/(marketing)/page";
import { HeroCardPending } from "@/components/landing/HeroCard";
import { SHOWCASE_SLUG } from "@/lib/links";

describe("landing streams its live widgets", () => {
  it("renders the page while the showcase status and free pools are still loading", () => {
    const { container } = render(<Home />);
    expect(container.textContent).toContain("Why others lag");
    expect(container.querySelector("#pricing")).toBeTruthy();
    expect(screen.getByText("Reading live status…")).toBeTruthy();
  });

  it("the pending card shows no number and links the full status", () => {
    const { container } = render(<HeroCardPending slug={SHOWCASE_SLUG} />);
    // no reading of any kind — only the slug itself may carry digits
    expect(container.textContent!.replace(SHOWCASE_SLUG, "")).not.toMatch(/\d/);
    expect(container.querySelector(`a[href="/s/${SHOWCASE_SLUG}"]`)).toBeTruthy();
  });
});
