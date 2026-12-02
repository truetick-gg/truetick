import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import { HibernatedHero } from "@/components/HibernatedHero";

describe("HibernatedHero — free-tier exhausted variant", () => {
  it("shows the free-exhausted variant when baked and freeExhausted is true", () => {
    render(<HibernatedHero baked funded addr="play.example.com" freeExhausted />);
    expect(screen.getByText(/Free hours used up for this month/)).toBeInTheDocument();
    expect(screen.getByText(/reset on the 1st/)).toBeInTheDocument();
    // No dishonest top-up promise: topping up the wallet does not restore
    // free-plan hours, only switching plan (or the 1st) does.
    expect(screen.queryByText(/top up/i)).toBeNull();
  });

  it("falls back to the generic sleeping variant when freeExhausted is false/omitted", () => {
    render(<HibernatedHero baked funded addr="play.example.com" />);
    expect(screen.getByText(/Sleeping: costs nothing/)).toBeInTheDocument();
    expect(screen.queryByText(/Free hours used up/)).toBeNull();
  });

  it("unbaked + unfunded variant still takes priority over freeExhausted", () => {
    render(<HibernatedHero baked={false} funded={false} addr="play.example.com" freeExhausted />);
    expect(screen.getByText(/Wallet is empty/)).toBeInTheDocument();
    expect(screen.queryByText(/Free hours used up/)).toBeNull();
  });

  it("unbaked + startError variant still takes priority over freeExhausted", () => {
    render(<HibernatedHero baked={false} funded startError="boom" addr="play.example.com" freeExhausted />);
    expect(screen.getByText(/First boot hit a snag/)).toBeInTheDocument();
    expect(screen.queryByText(/Free hours used up/)).toBeNull();
  });

  it("unbaked + funded (never booted) variant still takes priority over freeExhausted", () => {
    render(<HibernatedHero baked={false} funded addr="play.example.com" freeExhausted />);
    expect(screen.getByText(/not booted yet/)).toBeInTheDocument();
    expect(screen.queryByText(/Free hours used up/)).toBeNull();
  });
});

describe("HibernatedHero — wake-on-join honesty", () => {
  it("generic sleeping variant: wakeOnJoin=true keeps the join-wakes-it promise byte-identical", () => {
    render(<HibernatedHero baked funded addr="play.example.com" wakeOnJoin />);
    expect(
      screen.getByText("A sleeping server doesn't bill. Start it (or a player joining wakes it), and live metrics appear here once it's running.")
    ).toBeInTheDocument();
  });

  it("generic sleeping variant: wakeOnJoin=false drops the join-wakes-it parenthetical", () => {
    render(<HibernatedHero baked funded addr="play.example.com" wakeOnJoin={false} />);
    expect(
      screen.getByText("A sleeping server doesn't bill. Start it, and live metrics appear here once it's running.")
    ).toBeInTheDocument();
    expect(screen.queryByText(/player joining wakes it/)).toBeNull();
  });

  it("free-exhausted variant: wakeOnJoin=true keeps the next-join-wakes-it promise byte-identical", () => {
    render(<HibernatedHero baked funded addr="play.example.com" freeExhausted wakeOnJoin />);
    expect(
      screen.getByText(/They reset on the 1st, and the next join after that wakes it up\. To keep playing sooner, switch to a paid plan in the panel\. A free server nobody wakes for 30 days is backed up and removed/)
    ).toBeInTheDocument();
  });

  it("free-exhausted variant: wakeOnJoin=false replaces the next-join promise with the manual-start truth", () => {
    render(<HibernatedHero baked funded addr="play.example.com" freeExhausted wakeOnJoin={false} />);
    expect(screen.queryByText(/next join after that wakes it up/)).toBeNull();
    expect(
      screen.getByText(/They reset on the 1st\. Start it from here after that\. To keep playing sooner, switch to a paid plan in the panel\. A free server nobody wakes for 30 days is backed up and removed/)
    ).toBeInTheDocument();
  });

  // "Your world is safe." was false here of all places. internal/api/
  // freereaper.go backs up and removes a free server nobody has started for 30
  // days (warning email at 27), counted from its last start — and a server
  // whose free hours ran out can't be started until the 1st, so this very
  // sleep counts toward the 30 days.
  it("free-exhausted variant: states the 30-day removal rule instead of promising the world is safe", () => {
    for (const wakeOnJoin of [true, false]) {
      const { container, unmount } = render(<HibernatedHero baked funded addr="play.example.com" freeExhausted wakeOnJoin={wakeOnJoin} />);
      const text = container.textContent ?? "";
      expect(text).not.toMatch(/world is safe/i);
      expect(text).toContain("A free server nobody wakes for 30 days is backed up and removed");
      expect(text).toContain("this sleep counts toward them");
      expect(text).toContain("warning at 27 days");
      expect(text).toContain("removal waits at least 3 days after that email");
      unmount();
    }
  });
});

describe("HibernatedHero — a proxy has no world to prepare", () => {
  // task-15, live QA 2026-08-15: baked_at is set on ANY server's first
  // successful start, VELOCITY included, so a fresh proxy reads !baked
  // exactly like a fresh game server. Without a type check it inherited
  // "Your world is generated on the very first boot…" — a promise about a
  // process (world generation) a proxy never runs.
  it("an unbaked, funded proxy gets the plain sleeping story, not the world-prep one", () => {
    render(<HibernatedHero baked={false} funded addr="proxy.example.com" serverType="VELOCITY" />);
    expect(screen.queryByText(/Preparing your world/i)).toBeNull();
    expect(screen.queryByText(/world is generated/i)).toBeNull();
    expect(screen.getByText(/Sleeping: costs nothing/)).toBeInTheDocument();
    expect(screen.queryByText(/not booted yet/i)).toBeNull();
    expect(screen.queryByText(/generates the world/i)).toBeNull();
  });

  it("a matching unbaked, funded game server (no serverType) keeps the never-booted copy — regression guard", () => {
    render(<HibernatedHero baked={false} funded addr="play.example.com" />);
    expect(screen.getByText(/not booted yet/i)).toBeInTheDocument();
  });

  // task-15 review round 1: the reviewer's own measurement of a Velocity
  // proxy's first boot is `Done (0.8s)`, no world generation — the OPPOSITE
  // of "a few minutes". This branch has its own `!baked` guard (separate
  // from the "Preparing your world" branch above), so it was missed in the
  // first pass. Fix retracts the false claim; it does NOT replace it with a
  // new one ("a few seconds") — one measurement on one node is not grounds
  // for a fresh timing promise.
  it("an unbaked, unfunded proxy is told the truth about funds, with no invented first-boot timing", () => {
    render(<HibernatedHero baked={false} funded={false} addr="proxy.example.com" serverType="VELOCITY" />);
    expect(screen.getByText(/Wallet is empty/)).toBeInTheDocument();
    expect(screen.queryByText(/first boot takes a few minutes/i)).toBeNull();
    expect(screen.queryByText(/first boot takes a few seconds/i)).toBeNull();
    expect(
      screen.getByText("Your server can't start or wake without funds. Top up, then press Start or join at proxy.example.com.")
    ).toBeInTheDocument();
  });

  // The game-server half of that note went too: develop has no first-boot
  // measurement to put a duration on (docs/ops/fleet.md's figures are wakes
  // of servers that already had worlds), so no server type gets one.
  it("a matching unbaked, unfunded game server (no serverType) gets the same sentence, no first-boot timing", () => {
    render(<HibernatedHero baked={false} funded={false} addr="play.example.com" />);
    expect(
      screen.getByText("Your server can't start or wake without funds. Top up, then press Start or join at play.example.com.")
    ).toBeInTheDocument();
    expect(screen.queryByText(/first boot takes/i)).toBeNull();
  });
});

describe("compact sleeping row (ADR-0072)", () => {
  it("collapses the generic variant to one row", () => {
    const { container } = render(
      <HibernatedHero baked funded addr="a.truetick.gg" compact />,
    );
    expect(container.querySelector(".srv-idle")).toBeTruthy();
    expect(container.querySelector(".rest")).toBeNull();
    expect(container.textContent).toContain("costs nothing");
  });

  it("keeps the wallet-empty variant full size even when compact is asked for", () => {
    const { container } = render(
      <HibernatedHero baked={false} funded={false} addr="a.truetick.gg" compact />,
    );
    expect(container.querySelector(".rest")).toBeTruthy();
    expect(container.querySelector(".srv-idle")).toBeNull();
    expect(container.textContent).toContain("Wallet is empty");
  });

  it("keeps the first-boot variant full size even when compact is asked for", () => {
    const { container } = render(
      <HibernatedHero baked={false} funded addr="a.truetick.gg" compact />,
    );
    expect(container.querySelector(".rest")).toBeTruthy();
    expect(container.textContent).toContain("not booted yet");
  });

  it("keeps the free-grant variant full size even when compact is asked for", () => {
    const { container } = render(
      <HibernatedHero baked funded addr="a.truetick.gg" freeExhausted compact />,
    );
    expect(container.querySelector(".rest")).toBeTruthy();
    expect(container.textContent).toContain("Free hours used up");
  });

  it("drops the join-wakes-it promise in the compact row when wake-on-join is off", () => {
    const { container } = render(
      <HibernatedHero baked funded addr="a.truetick.gg" compact wakeOnJoin={false} />,
    );
    expect(container.querySelector(".srv-idle")).toBeTruthy();
    expect(container.textContent).not.toContain("player joining");
  });

  it("gives an exceptional variant its own card, since the page no longer wraps it", () => {
    const { container } = render(
      <HibernatedHero baked={false} funded={false} addr="a.truetick.gg" compact />,
    );
    expect(container.querySelector(".dash .rest")).toBeTruthy();
  });
});

describe("HibernatedHero — the money claim follows the plan", () => {
  // "Costs nothing" is true of metered (billed per active GB-hour) and of free
  // (a stopped server burns none of the grant). On flat it is not the whole
  // story: flat is billed per UTC day it runs (internal/billing/flat.go), so a
  // day it stays stopped is free but a day already charged is not refunded.
  it("keeps the metered wording when no plan is given (every existing caller)", () => {
    const { container } = render(<HibernatedHero baked funded addr="a.example.com" />);
    expect(container.textContent).toContain("Sleeping: costs nothing");
    expect(container.textContent).toContain("A sleeping server doesn't bill.");
  });

  it("says the same for an explicit metered plan", () => {
    const { container } = render(<HibernatedHero baked funded addr="a.example.com" plan="metered" />);
    expect(container.textContent).toContain("Sleeping: costs nothing");
  });

  it("never tells a flat server it costs nothing while stopped", () => {
    const { container } = render(<HibernatedHero baked funded addr="a.example.com" plan="flat" />);
    expect(container.textContent).not.toContain("costs nothing");
    expect(container.textContent).not.toContain("doesn't bill");
    expect(container.textContent).toContain("billed per UTC day it runs");
    expect(container.textContent).not.toContain("doesn't reduce");
  });

  it("makes the same distinction in the compact row", () => {
    const { container: metered } = render(<HibernatedHero baked funded addr="a.example.com" compact />);
    expect(metered.textContent).toContain("costs nothing");
    const { container: flat } = render(<HibernatedHero baked funded addr="a.example.com" plan="flat" compact />);
    expect(flat.textContent).not.toContain("costs nothing");
    expect(flat.textContent).toContain("billed per UTC day it runs");
  });

  it("keeps the join-wakes-it rule on the flat wording too", () => {
    const { container } = render(<HibernatedHero baked funded addr="a.example.com" plan="flat" wakeOnJoin={false} />);
    expect(container.textContent).not.toContain("player joining wakes it");
    expect(container.textContent).toContain("billed per UTC day it runs");
  });

  it("leaves the free plan on the costs-nothing wording — a stopped server burns no grant", () => {
    const { container } = render(<HibernatedHero baked funded addr="a.example.com" plan="free" />);
    expect(container.textContent).toContain("costs nothing");
  });
});

describe("HibernatedHero — no start or wake duration, on any core", () => {
  // Every sleeping variant ended "— it boots in seconds", and the never-booted
  // one promised "After the first boot it wakes in seconds", for every core
  // but a proxy. docs/ops/fleet.md's measured wakes (16.78 s, 19.5 s) are
  // plain servers that already had worlds; a large modpack takes minutes (the
  // modded start window is 10 minutes, lifecycle StartTimeoutModded), and a
  // NeoForge pack told "boots in seconds" gets "Still waking up — rejoin
  // shortly" instead (final review copy:F9). One hero serves every core, so it
  // names no duration at all.
  it("says nothing about seconds or minutes in any variant", () => {
    const DURATION = /\bseconds?\b|\bminutes?\b|\binstant/i;
    for (const serverType of [undefined, "PAPER", "VANILLA", "FABRIC", "FORGE", "NEOFORGE", "VELOCITY"]) {
      for (const plan of ["metered", "flat", "free"]) {
        for (const p of [
          { baked: true, funded: true },
          { baked: true, funded: true, wakeOnJoin: false },
          { baked: true, funded: true, compact: true },
          { baked: false, funded: true },
          { baked: false, funded: true, wakeOnJoin: false },
          { baked: true, funded: true, freeExhausted: true },
        ]) {
          const { container, unmount } = render(<HibernatedHero {...p} addr="a.gg" serverType={serverType} plan={plan} />);
          expect(container.textContent ?? "", `${serverType ?? "no type"} · ${plan} · ${JSON.stringify(p)}`).not.toMatch(DURATION);
          unmount();
        }
      }
    }
  });
});

// UI/UX wave 1 (A): the empty-wallet variant used to say "Top up, then press
// Start" with nothing to click — the dead end of the signup → first-payment
// funnel. The way out must be a real link to the wallet's top-up controls.
describe("HibernatedHero — empty wallet has a way out", () => {
  it("links the empty-wallet variant to the wallet", () => {
    render(<HibernatedHero baked={false} funded={false} addr="a.truetick.gg" />);
    const link = screen.getByRole("link", { name: /top up/i });
    expect(link.getAttribute("href")).toBe("/dashboard/wallet");
  });

  it("keeps the link in the compact rendering too", () => {
    render(<HibernatedHero baked={false} funded={false} addr="a.truetick.gg" compact />);
    expect(screen.getByRole("link", { name: /top up/i }).getAttribute("href")).toBe("/dashboard/wallet");
  });

  it("offers no top-up link on a funded server", () => {
    render(<HibernatedHero baked funded addr="a.truetick.gg" />);
    expect(screen.queryByRole("link", { name: /top up/i })).toBeNull();
  });
});
