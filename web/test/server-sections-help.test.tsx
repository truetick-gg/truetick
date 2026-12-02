import { render, screen } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { ServerSections, SECTION_IDS } from "@/components/server/ServerSections";
import { HELP_BY_SECTION } from "@/lib/helpMap";

describe("ServerSections help link", () => {
  // `helpSlug` used to be a per-section prop page.tsx set by hand on each
  // section literal — forgettable, and the whole-branch review found it
  // forgotten was exactly how a 13th section could ship with no "?" while
  // tsc and every test stayed green (see help-map.test.ts's "covers every
  // section id" test for the full incident). ServerSections now derives the
  // slug unconditionally from `s.id` through HELP_BY_SECTION (a total
  // Record<SectionId, string>) — there is no prop to pass and no case where
  // a real section renders without one, so that's what these tests check.
  it("renders a help link for a section, derived from its id via HELP_BY_SECTION", () => {
    render(<ServerSections sections={[
      { id: "worlds", group: "Operate", label: "Worlds", content: <p>pane</p> },
    ]} />);
    const link = screen.getByRole("link", { name: /help/i });
    expect(link).toHaveAttribute("href", `/help/${HELP_BY_SECTION.worlds}`);
  });

  it("renders a help link for every section id, with no per-section wiring", () => {
    for (const id of SECTION_IDS) {
      const { getByRole, unmount } = render(<ServerSections sections={[
        { id, group: "g", label: id, content: <p>pane</p> },
      ]} />);
      const link = getByRole("link", { name: /help/i });
      expect(link, id).toHaveAttribute("href", `/help/${HELP_BY_SECTION[id]}`);
      unmount();
    }
  });

  // The float this replaced only broke sections that set BOTH `title` (so
  // ServerSections renders the shared PaneHead right after the link) AND
  // carried a help link — now every section does the latter, so this
  // combination is no longer a corner case, just the normal path for any
  // section that also sets `title`. Cover it directly rather than relying
  // on that being incidentally true.
  it("renders both the help link and the pane head when a section sets a title", () => {
    render(<ServerSections sections={[
      { id: "console", group: "Operate", label: "Console", title: "Console", sub: "live", content: <p>pane</p> },
    ]} />);
    const link = screen.getByRole("link", { name: /help/i });
    expect(link).toHaveAttribute("href", `/help/${HELP_BY_SECTION.console}`);
    const heading = screen.getByRole("heading", { name: "Console" });
    // Structural guard: the link's row is a sibling that PRECEDES PaneHead in
    // the DOM, never a descendant of it. A float here got squeezed BESIDE
    // PaneHead's flex box instead of clearing above it; .pane-help-row is a
    // plain block, so normal flow guarantees this ordering without overlap.
    expect(link.closest(".pane-head")).toBeNull();
    expect(link.compareDocumentPosition(heading) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });
});
