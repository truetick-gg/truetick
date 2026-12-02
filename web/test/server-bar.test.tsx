import { render, screen } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import { ServerBar } from "@/components/server/ServerBar";

// ServerBar renders the move-to-room control itself (MoveToRoomButton, a
// "use client" leaf) rather than taking it as a pre-built ReactNode the way
// controls/overflow are — so it can appear from moveOffer alone, with no
// extra wiring the caller has to remember. That leaf imports
// moveToNodeWithRoomAction from @/app/actions, which (unmocked) pulls in
// @/lib/api's `import "server-only"` — real in this jsdom environment, so it
// throws unless mocked. Same pattern as server-controls.test.tsx / delete-
// button.test.tsx for the same reason.
vi.mock("@/app/actions", () => ({ moveToNodeWithRoomAction: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

const props = {
  id: "cedar-ffa",
  displayName: "cedar-ffa",
  hostname: "cedar-ffa.truetick.gg",
  state: "running",
  baked: true,
  serverType: "PAPER",
  transitional: false,
  costLine: "Live — billing for active GB-hours",
  controls: <button type="button">Stop</button>,
  overflow: <button type="button">Delete server</button>,
  bedrockEnabled: false,
  bedrockPort: null,
};

describe("ServerBar", () => {
  it("shows the name, the dial-in address with its port and the primary control in one row", () => {
    const { container, getByText } = render(<ServerBar {...props} />);
    const bar = container.querySelector(".srv-bar");
    expect(bar).toBeTruthy();
    expect(bar!.textContent).toContain("cedar-ffa");
    expect(bar!.textContent).toContain("cedar-ffa.truetick.gg:25565");
    expect(getByText("Stop")).toBeTruthy();
  });

  it("copies the port along with the host — that is the string a player pastes", () => {
    const { container } = render(<ServerBar {...props} />);
    const chip = container.querySelector(".sb-addr button, .sb-addr [data-copy]") as HTMLElement | null;
    // CopyChip renders its payload as the accessible label or data attribute;
    // whichever it is, the port must be part of it.
    const copyTarget = chip?.getAttribute("data-copy") ?? chip?.getAttribute("aria-label") ?? chip?.textContent ?? "";
    expect(copyTarget).toContain("25565");
  });

  it("keeps secondary actions behind an overflow menu that starts closed", () => {
    const { container } = render(<ServerBar {...props} />);
    const menu = container.querySelector(".srv-bar details") as HTMLDetailsElement;
    expect(menu).toBeTruthy();
    expect(menu.open).toBe(false);
    expect(menu.textContent).toContain("Delete server");
  });

  it("adds a second address only when Bedrock crossplay is on", () => {
    const { container, rerender } = render(<ServerBar {...props} />);
    expect(container.querySelectorAll(".sb-addr").length).toBe(1);
    rerender(<ServerBar {...props} bedrockEnabled bedrockPort={27709} />);
    const addrs = container.querySelectorAll(".sb-addr");
    expect(addrs.length).toBe(2);
    expect(addrs[1].textContent).toContain("27709");
  });

  it("keeps both addresses in one group so the action cluster is not pushed off", () => {
    const { container } = render(<ServerBar {...props} bedrockEnabled bedrockPort={27709} />);
    const group = container.querySelector(".sb-addrs")!;
    expect(group.querySelectorAll(".sb-addr").length).toBe(2);
    // As separate children of .srv-bar the second chip shoved .sb-acts onto its
    // own line — the same wrap the refusal hint used to cause.
    expect(container.querySelectorAll(".srv-bar > .sb-addr").length).toBe(0);
  });

  it("labels the Java address only when there is a Bedrock one to tell it from", () => {
    const { container, rerender } = render(<ServerBar {...props} />);
    expect(container.textContent).not.toContain("Java");
    rerender(<ServerBar {...props} bedrockEnabled bedrockPort={27709} />);
    const kinds = [...container.querySelectorAll(".sb-kind")].map((e) => e.textContent);
    expect(kinds).toEqual(["Java", "Bedrock"]);
  });

  it("says nothing about cost when there is nothing true to say", () => {
    const { container } = render(<ServerBar {...props} costLine="" />);
    expect(container.querySelector(".sb-cost")).toBeNull();
  });

  it("renders the notice as the first row inside the sticky bar", () => {
    const { container } = render(<ServerBar {...props} notice={<p>stale!</p>} />);
    const bar = container.querySelector(".srv-bar")!;
    const notice = bar.querySelector(".sb-notice");
    expect(notice).toBeTruthy();
    expect(notice!.textContent).toContain("stale!");
    expect(bar.firstElementChild).toBe(notice);
  });

  it("renders no notice slot when none is given", () => {
    const { container } = render(<ServerBar {...props} />);
    expect(container.querySelector(".sb-notice")).toBeNull();
  });
});

describe("ServerBar polish (QA on DEV)", () => {
  it("prints the address exactly once", () => {
    const { container } = render(<ServerBar {...props} />);
    const hits = container.textContent!.split("cedar-ffa.truetick.gg:25565").length - 1;
    // CopyChip renders the address itself; a second label beside it printed the
    // same string twice in a row.
    expect(hits).toBe(1);
  });

  it("renders the refusal reason as its own row, not inside the action cluster", () => {
    const { container } = render(
      <ServerBar {...props} startHint="At capacity — we don't oversell. Try again shortly." />,
    );
    const hint = container.querySelector(".sb-hint");
    expect(hint).toBeTruthy();
    expect(hint!.textContent).toContain("At capacity");
    // Not a descendant of the buttons — that is what wrapped the bar.
    expect(container.querySelector(".sb-acts .sb-hint")).toBeNull();
  });

  it("says nothing when nothing is refused", () => {
    const { container } = render(<ServerBar {...props} />);
    expect(container.querySelector(".sb-hint")).toBeNull();
  });
});

// Node-move rescue control (ADR-0073, task 6). canMoveToNodeWithRoom is the
// API's LIVE answer to "can this server be rescued right now" — and it is the
// AUTHORITATIVE one: it runs the node's real paid/free admission math against
// this server's own node, which the panel's fits() cannot reproduce because
// capacityToPB does not put paidCoresUsed/freePoolCores on the wire. Rendering
// the control off the panel's own coarse estimate instead is the mismatch that
// let a paying customer press an enabled Start and get a 429 (larchsmp2,
// 2026-08-28). moveOffer is that field, already resolved by the caller (the
// page), so ServerBar's only question is "is it present".
describe("ServerBar — move to a machine with room", () => {
  it("offers the move when the node is full and the region has room", () => {
    render(<ServerBar {...props} startHint="At capacity — we don't oversell. Try again shortly." moveOffer={{ sizeMb: 269 }} />);
    expect(screen.getByRole("button", { name: /move to a machine with room/i })).toBeInTheDocument();
  });

  it("does not offer the move without an offer", () => {
    render(<ServerBar {...props} startHint="At capacity — we don't oversell. Try again shortly." />);
    expect(screen.queryByRole("button", { name: /move to a machine with room/i })).toBeNull();
  });

  // Task 6 fix round 1 regression pin: canMoveToNodeWithRoom (the field
  // moveOffer is built from, in page.tsx) never looks at disk quota or the
  // wallet — only the caller (deriveMoveOffer, web/lib/moveOffer.ts) knows to
  // withhold the offer for those. This asserts ServerBar's half of that
  // contract: given the withheld (undefined) moveOffer a quota-blocked
  // render actually produces, the quota hint is what the customer sees, and
  // the move control — which would not fix a quota problem — never appears
  // next to it. web/test/move-offer.test.ts pins the derivation itself.
  it("renders the quota hint, not the move control, when the offer was correctly withheld for an over-quota server", () => {
    render(<ServerBar {...props} startHint="Over disk quota — free space first." moveOffer={undefined} />);
    expect(screen.getByText(/over disk quota/i)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /move to a machine with room/i })).toBeNull();
  });

  it("shows the moving state instead of the power controls", () => {
    render(<ServerBar {...props} moving moveSizeMb={269} />);
    expect(screen.getByText(/moving your server to another machine \(269 MB\)/i)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^start$/i })).toBeNull();
    // The power controls (Stop, in this fixture) are gone too — the server is
    // offline and every write to it is refused while a move is in flight.
    expect(screen.queryByRole("button", { name: /^stop$/i })).toBeNull();
  });

  it("omits the size entirely when it was not measured", () => {
    render(<ServerBar {...props} moving moveSizeMb={0} />);
    expect(screen.getByText(/moving your server to another machine/i)).toBeInTheDocument();
    expect(screen.queryByText(/0 MB/)).toBeNull();
  });

  it("never prints a finish time", () => {
    const { container } = render(<ServerBar {...props} moving />);
    expect(container.textContent).not.toMatch(/\b(eta|minutes? left|about \d+ (min|sec))/i);
  });

  // Final fix wave, IMPORTANT 5. Start/Stop/Restart were hidden while moving
  // and the overflow was rendered unchanged — and the overflow is where
  // DeleteButton lives. "It is offline until this finishes" is exactly the
  // moment a frustrated customer reaches for Delete, and a delete mid-move
  // destroys the source the pipeline is still copying from (the API refuses
  // it now, but a control whose only outcome is an error is not a control).
  // Symmetric with the power controls: while moving, the overflow is gone.
  it("hides the overflow menu — and Delete with it — while a move is in flight", () => {
    const { container } = render(<ServerBar {...props} moving />);
    expect(container.querySelector(".srv-bar details")).toBeNull();
    expect(screen.queryByRole("button", { name: /delete server/i })).toBeNull();
  });

  // Control: the same fixture with no move in flight still has it, so the
  // test above pins `moving` and not a broken overflow.
  it("keeps the overflow menu when no move is in flight", () => {
    const { container } = render(<ServerBar {...props} />);
    expect(container.querySelector(".srv-bar details")).toBeTruthy();
  });
});

// Rename (ADR-0083, task 19, fix round C): a rename holds the SAME shared
// latch a move does (RenameLatch == moveInflight — server.renaming, not
// server.moving), so the bar needs its own state rather than rendering a
// move that isn't happening. Same shape as the "move to a machine with room"
// suite above: controls and the overflow menu (Delete with it) hidden, no
// invented duration ever printed.
describe("ServerBar — renaming", () => {
  it("shows the renaming state instead of the power controls", () => {
    render(<ServerBar {...props} renaming />);
    expect(screen.getByText(/renaming your server\. it is offline until this finishes/i)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^stop$/i })).toBeNull();
  });

  it("never prints a finish time", () => {
    const { container } = render(<ServerBar {...props} renaming />);
    expect(container.textContent).not.toMatch(/\b(eta|minutes? left|about \d+ (min|sec))/i);
  });

  it("hides the overflow menu — and Delete with it — while a rename is in flight", () => {
    const { container } = render(<ServerBar {...props} renaming />);
    expect(container.querySelector(".srv-bar details")).toBeNull();
    expect(screen.queryByRole("button", { name: /delete server/i })).toBeNull();
  });

  it("does not show the moving line while renaming (the two never both read true)", () => {
    render(<ServerBar {...props} renaming />);
    expect(screen.queryByText(/moving your server/i)).toBeNull();
  });
});

// UI/UX wave 1 (A): a disabled Start's reason used to be plain text; when the
// reason is fixable by the owner (empty wallet) the hint carries the fix.
describe("ServerBar — actionable start hint", () => {
  it("renders the hint's action as a link after the hint text", () => {
    render(
      <ServerBar {...props} state="hibernated" startHint="Top up to start — your wallet is empty." />,
    );
    expect(screen.getByText(/your wallet is empty/)).toBeTruthy();
    expect(screen.getByRole("link", { name: "Top up" }).getAttribute("href")).toBe("/dashboard/wallet");
  });

  it("renders no link when the hint has no action", () => {
    render(<ServerBar {...props} state="hibernated" startHint="At capacity — we don't oversell. Try again shortly." />);
    expect(screen.queryByRole("link", { name: /top up/i })).toBeNull();
  });
});
