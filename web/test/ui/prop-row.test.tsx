import { describe, it, expect } from "vitest";
import { render } from "@testing-library/react";
import { PropRow } from "@/components/ui/PropGroup";

// `.pk` is display:flex and `.pk small` is display:block (app/styles/components.css).
// That pair only stacks the description UNDER the label while the two share a
// SINGLE flex child. Hoisted into `.pk` directly they become flex siblings laid
// out in a row, each one shrinkable — and a long description then squeezes the
// label's own item until it wraps. Reported from the panel 2026-08-16: "Log
// player IPs" (Settings → Properties → Access) rendered on three lines beside
// its one-line description.
//
// jsdom computes no layout, so nothing here can measure the wrap. What it CAN
// pin is the structure the CSS depends on, which is the part that regressed:
// one element child of `.pk`, carrying both the label and the <small>.
describe("PropRow", () => {
  it("keeps the label and its description inside ONE child of .pk", () => {
    const { container } = render(
      <PropRow
        label="Log player IPs"
        sub="log-ips — off keeps the joining player's IP out of the log."
      >
        <select />
      </PropRow>,
    );
    const pk = container.querySelector(".pk")!;
    expect(pk.childElementCount).toBe(1);
    const cell = pk.firstElementChild!;
    expect(cell.textContent).toContain("Log player IPs");
    expect(cell.querySelector("small")?.textContent).toContain("log-ips");
  });

  it("keeps the DANGER flag on the label's line, not below the description", () => {
    const { container } = render(
      <PropRow label="Hardcore" sub="hardcore" danger>
        <select />
      </PropRow>,
    );
    const cell = container.querySelector(".pk")!.firstElementChild!;
    const flag = cell.querySelector(".danger-flag")!;
    const small = cell.querySelector("small")!;
    // The <small> is display:block, so anything after it starts a new line.
    expect(flag.compareDocumentPosition(small) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("renders the control, the changed dot and reset in .pctl", () => {
    const { container } = render(
      <PropRow label="PvP" sub="pvp" changed onReset={() => {}}>
        <select data-testid="ctl" />
      </PropRow>,
    );
    const pctl = container.querySelector(".pctl")!;
    expect(pctl.querySelector("select")).toBeTruthy();
    expect(pctl.querySelector(".changed-dot")).toBeTruthy();
    expect(pctl.querySelector("button.reset")).toBeTruthy();
  });
});
