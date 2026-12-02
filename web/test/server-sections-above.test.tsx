import { render, fireEvent, act } from "@testing-library/react";
import { describe, it, expect } from "vitest";
import { ServerSections, type ServerSection } from "@/components/server/ServerSections";

const sections: ServerSection[] = [
  { id: "console", group: "Operate", label: "Console", content: <div>console pane</div> },
  { id: "files", group: "Operate", label: "Files", content: <div>files pane</div> },
];

describe("ServerSections above slot", () => {
  it("shows the slot on a section that is not listed in hideAboveFor", () => {
    const { container } = render(
      <ServerSections sections={sections} above={<div>metrics</div>} hideAboveFor={["files"]} />,
    );
    const slot = container.querySelector(".rail-above") as HTMLElement;
    expect(slot).toBeTruthy();
    expect(slot.hidden).toBe(false);
  });

  it("hides — but does not unmount — the slot on a listed section", () => {
    const { container, getByText } = render(
      <ServerSections sections={sections} above={<div>metrics</div>} hideAboveFor={["files"]} />,
    );
    fireEvent.click(getByText("Files"));
    const slot = container.querySelector(".rail-above") as HTMLElement;
    expect(slot.hidden).toBe(true);
    // Still mounted: hiding must not throw away whatever lives up there, for
    // the same reason the panes themselves stay mounted across switches.
    expect(slot.textContent).toContain("metrics");
  });

  it("shows the slot again when the reader comes back to a watching section", () => {
    const { container, getByText } = render(
      <ServerSections sections={sections} above={<div>metrics</div>} hideAboveFor={["files"]} />,
    );
    fireEvent.click(getByText("Files"));
    fireEvent.click(getByText("Console"));
    expect((container.querySelector(".rail-above") as HTMLElement).hidden).toBe(false);
  });

  it("renders no slot at all when the page passes none", () => {
    const { container } = render(<ServerSections sections={sections} />);
    expect(container.querySelector(".rail-above")).toBeNull();
  });

  it("keeps every pane mounted, as before", () => {
    const { container } = render(
      <ServerSections sections={sections} above={<div>metrics</div>} hideAboveFor={["files"]} />,
    );
    expect(container.textContent).toContain("console pane");
    expect(container.textContent).toContain("files pane");
  });
});

describe("ServerSections hash routing", () => {
  it("selects the section named by #section-<id> on mount", () => {
    window.location.hash = "#section-files";
    const { container } = render(<ServerSections sections={sections} />);
    const panes = container.querySelectorAll(".pane-wrap");
    // files is the second section; it must be the visible one
    expect((panes[1] as HTMLElement).hidden).toBe(false);
    expect((panes[0] as HTMLElement).hidden).toBe(true);
    window.location.hash = "";
  });

  it("follows a later hash change, so an in-page link opens the pane", () => {
    window.location.hash = "";
    const { container } = render(<ServerSections sections={sections} />);
    expect((container.querySelectorAll(".pane-wrap")[0] as HTMLElement).hidden).toBe(false);
    act(() => {
      window.location.hash = "#section-files";
      window.dispatchEvent(new HashChangeEvent("hashchange"));
    });
    expect((container.querySelectorAll(".pane-wrap")[1] as HTMLElement).hidden).toBe(false);
    window.location.hash = "";
  });

  it("ignores a hash that names no section", () => {
    window.location.hash = "#section-nope";
    const { container } = render(<ServerSections sections={sections} />);
    expect((container.querySelectorAll(".pane-wrap")[0] as HTMLElement).hidden).toBe(false);
    window.location.hash = "";
  });
});
