import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act, cleanup } from "@testing-library/react";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative, sep } from "node:path";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({
  setServerPlanAction: vi.fn(async () => ({})),
  getPlanPriceAction: vi.fn(async () => ({ error: "unset" })),
  changePasswordAction: vi.fn(async () => ({})),
  requestEmailChangeAction: vi.fn(async () => ({})),
}));
import * as actions from "@/app/actions";

import { StatusChip } from "@/components/ui/StatusChip";
import { HibernatedHero } from "@/components/HibernatedHero";
import { CtaBand } from "@/components/landing/CtaBand";
import { CreateFooter, type CreateFooterProps } from "@/components/createServer/CreateFooter";
import { planMeta } from "@/components/createServer/PlanCards";
import { PlanSwitch, priceWithin } from "@/components/PlanSwitch";
import { ConfirmProvider } from "@/components/ui";
import { PAY_METHODS_SHORT } from "@/lib/payment-methods";
import { planTileInfo, planSwitchConsequences, isPlanSwitchCaveat, accountPlans, walletBillingNote, walletEmptyBody, PLAN_PRICE_WAIT_MS, type Plan, type PlanPrice } from "@/lib/plan";
import { serversSummaryLine } from "@/lib/serversSummary";
import { ServersEmptyOrList } from "@/components/dashboard/ServersEmptyOrList";
import type { Server } from "@/lib/api";
import { ProfileRail } from "@/components/profile/ProfileRail";
import Terms from "@/app/(marketing)/terms/page";
import SpendCapCard from "@/components/dashboard/SpendCapCard";

beforeEach(() => {
  vi.clearAllMocks();
});

// Panel copy about money and the first boot, pinned per plan as exact strings
// rather than vitest snapshot files: a snapshot is one `-u` away from
// re-approving whatever the component prints, and every sentence here is a
// claim about billing or boot behaviour that has to trace to code.

// ─── A server that has never booted ─────────────────────────────────────────
// baked_at is NULL until the first successful start, and that is ALL it says.
// Background generation is conditional (internal/lifecycle/bake.go BakeNext:
// skips unfunded, unverified and over-quota servers, defers entirely while the
// node has <= 1 free slot, and only the control node runs it), and a world can
// be imported before the first boot (Settings -> Version & world). So the copy
// may state "not booted yet" — never "preparing", never "world not generated".

describe("a never-booted server is described by what baked_at says, nothing more", () => {
  it("status chip, plain", () => {
    const { container } = render(<StatusChip state="hibernated" baked={false} />);
    expect(container.textContent).toBe("Sleeping · not booted yet");
    expect(container.querySelector(".dot-mute")).not.toBeNull();
  });

  it("status chip, with a failed first boot", () => {
    const { container } = render(<StatusChip state="hibernated" baked={false} startError="boom" />);
    expect(container.textContent).toBe("Sleeping · first boot failed");
    expect(container.querySelector(".dot-warn")).not.toBeNull();
  });

  it("hero, funded", () => {
    const { container } = render(<HibernatedHero baked={false} funded addr="play.example.gg" />);
    expect(container.querySelector("h4")!.textContent).toBe("Sleeping: not booted yet");
    expect(container.querySelector("p")!.textContent).toBe(
      "You don't have to wait for anything: press Start or join at play.example.gg now. " +
        "The first boot also generates the world if the server doesn't have one yet.",
    );
  });

  it("hero, funded, wake-on-join off: no join promise", () => {
    const { container } = render(<HibernatedHero baked={false} funded addr="play.example.gg" wakeOnJoin={false} />);
    expect(container.querySelector("p")!.textContent).toBe(
      "You don't have to wait for anything: press Start now. " +
        "The first boot also generates the world if the server doesn't have one yet.",
    );
  });

  it("hero, wallet empty: one sentence for every server type, no first-boot duration", () => {
    for (const serverType of [undefined, "PAPER", "VELOCITY"]) {
      const { container, unmount } = render(
        <HibernatedHero baked={false} funded={false} addr="play.example.gg" serverType={serverType} />,
      );
      expect(container.querySelector("p")!.textContent).toBe(
        "Your server can't start or wake without funds. Top up, then press Start or join at play.example.gg.",
      );
      unmount();
    }
  });

  it("hero, wallet empty, wake-on-join off: no join promise", () => {
    const { container } = render(
      <HibernatedHero baked={false} funded={false} addr="play.example.gg" wakeOnJoin={false} />,
    );
    expect(container.querySelector("p")!.textContent).toBe(
      "Your server can't start or wake without funds. Top up, then press Start.",
    );
  });
});

// ─── First-boot duration ────────────────────────────────────────────────────
// develop carries no first-boot measurement: docs/ops/fleet.md's 16.78 s and
// 19.5 s are wake-path smokes of servers that already had worlds. The form, the
// CTA and the hero used to promise "~a minute", "in a minute" and "a few
// minutes" — three different numbers with no source. No number is the honest
// state until a first boot is measured.
// "wakes in seconds" was a wake claim, not a first-boot one, and is not
// matched here; it went too (final review copy:F9), and hibernated-hero.test
// guards the hero against any duration, wake or boot, on every core.
const DURATION =/\b(a|one|few|\d+)\s+(minutes?|seconds?)\b|~\s*a\b|\d+\s*(s|sec|min)\b/i;

describe("no first-boot duration anywhere it used to be promised", () => {
  it("landing CTA band", () => {
    const { container } = render(<CtaBand />);
    const sub = container.querySelector(".section-sub")!.textContent!;
    // "you pay nothing" was metered-only: a flat server is billed per UTC day
    // it runs, and stopping it does not refund a day already charged.
    expect(sub).toBe(`Top up by ${PAY_METHODS_SHORT}. A sleeping metered server bills nothing.`);
    expect(sub).not.toMatch(DURATION);
  });

  it("create-form caption", () => {
    const props: CreateFooterProps = {
      err: "", poolFull: false, waitlist: null, waitlistErr: "", waitlistRegionLabel: "",
      joining: false, onJoinWaitlist: () => {}, gateNotice: false, regionLabel: "",
      accountCap: 0, count: 0, atAccountCap: false, canCreate: true, pending: false,
      submitLabel: "Create server", busyLabel: "Creating…",
    };
    const { container } = render(<CreateFooter {...props} />);
    const caption = container.querySelector(".create-footer-caption")!.textContent!;
    expect(caption).toBe(`Top up by ${PAY_METHODS_SHORT}.`);
    expect(caption).not.toMatch(DURATION);
  });

  it("hero variants for a never-booted server", () => {
    for (const p of [
      { baked: false, funded: true },
      { baked: false, funded: false },
      { baked: false, funded: true, serverType: "PAPER" },
    ]) {
      const { container, unmount } = render(<HibernatedHero {...p} addr="a.gg" />);
      expect(container.textContent).not.toMatch(DURATION);
      unmount();
    }
  });
});

// ─── Flat follows the flat biller ───────────────────────────────────────────
// internal/billing/flat.go: FlatBiller charges only servers in
// ListRunningServers (state = 'running'), once per UTC day under the dedup key
// flat-day:<id>:<day>, at ramMB × rate / (1024 × 30) — "Stopped flat servers
// are not charged". A day it stays stopped costs nothing; a charged day is not
// refunded when it stops. The panel used to tell flat owners the opposite
// (a fixed monthly price that stopping doesn't reduce), talking them out of
// the one action that saves them money.
const FLAT_MONEY = "Flat is billed per UTC day it runs; stopping doesn't refund a day already charged.";
const FLAT_TITLE = "Sleeping: a day it stays stopped isn't charged";

describe("hibernated hero, per plan", () => {
  it("flat, full", () => {
    const { container } = render(<HibernatedHero baked funded addr="a.gg" plan="flat" />);
    expect(container.querySelector("h4")!.textContent).toBe(FLAT_TITLE);
    expect(container.querySelector("p")!.textContent).toBe(
      `${FLAT_MONEY} Start it (or a player joining wakes it), and live metrics appear here once it's running.`,
    );
  });

  it("flat, full, wake-on-join off", () => {
    const { container } = render(<HibernatedHero baked funded addr="a.gg" plan="flat" wakeOnJoin={false} />);
    expect(container.querySelector("p")!.textContent).toBe(
      `${FLAT_MONEY} Start it, and live metrics appear here once it's running.`,
    );
  });

  it("flat, compact row", () => {
    const { container } = render(<HibernatedHero baked funded addr="a.gg" plan="flat" compact />);
    expect(container.querySelector(".si-t")!.textContent).toBe(`${FLAT_TITLE}.`);
    expect(container.querySelector(".si-d")!.textContent).toBe(
      `${FLAT_MONEY} Start it (or a player joining wakes it).`,
    );
  });

  it("flat, compact row, wake-on-join off", () => {
    const { container } = render(<HibernatedHero baked funded addr="a.gg" plan="flat" compact wakeOnJoin={false} />);
    expect(container.querySelector(".si-d")!.textContent).toBe(`${FLAT_MONEY} Start it.`);
  });

  it("flat never hears that stopping saves nothing", () => {
    for (const p of [{}, { compact: true }, { wakeOnJoin: false }, { compact: true, wakeOnJoin: false }]) {
      const { container, unmount } = render(<HibernatedHero baked funded addr="a.gg" plan="flat" {...p} />);
      const text = container.textContent!;
      expect(text).not.toMatch(/fixed monthly|doesn't reduce|monthly price is the same|costs nothing/i);
      unmount();
    }
  });

  it("metered and free keep the costs-nothing wording (a sleeping server draws no wallet credit and no grant)", () => {
    for (const plan of ["metered", "free"]) {
      const { container, unmount } = render(<HibernatedHero baked funded addr="a.gg" plan={plan} />);
      expect(container.querySelector("h4")!.textContent).toBe("Sleeping: costs nothing");
      expect(container.querySelector("p")!.textContent).toBe(
        "A sleeping server doesn't bill. Start it (or a player joining wakes it), and live metrics appear here once it's running.",
      );
      unmount();
    }
  });
});

describe("plan captions, per plan", () => {
  it("server spec line caption (planTileInfo)", () => {
    expect(planTileInfo("flat")).toEqual({ label: "Flat 24/7", sub: "billed per UTC day it runs" });
    expect(planTileInfo("metered")).toEqual({ label: "Metered", sub: "pay per GB-hour" });
    expect(planTileInfo("free")).toEqual({ label: "Free", sub: "monthly free hours" });
  });

  it("create-form plan cards", () => {
    const byId = Object.fromEntries(planMeta(20).map((p) => [p.id, p.blurb]));
    expect(byId.flat).toBe("Always online, billed per UTC day it runs. Never sleeps.");
    expect(byId.metered).toBe("Pay only for active GB-hours. Sleeps when empty, and sleeping is free.");
    expect(byId.free).toBe("20 h/mo, then it sleeps until the 1st. Plugins, 2 GB.");
  });

  // The metered card was tagged "PAY PER PLAY" right above a blurb about
  // active GB-hours: the meter bills every running minute, the idle wait
  // before sleep included, players or not (final review copy:F7).
  it("create-form plan tags", () => {
    const tags = Object.fromEntries(planMeta(20).map((p) => [p.id, p.tag]));
    expect(tags.metered).toBe("PAY WHILE AWAKE");
    expect(tags.flat).toBe("ALWAYS ON");
  });
});

// ─── Plan switch: takes effect now, at this server's price ─────────────────
// SetServerPlan writes the plan immediately (internal/api/service.go
// setServerPlanLocked -> cache.SetServerPlan; help change-ram-plan: "writes
// immediately, not on some future billing cycle"). The price is the API's own
// quote for this server at its current size (GetResizeQuote — the numbers the
// Resources pane shows, net of any partner discount). The fixtures below use
// the backend's formulas at the documented rates: 4096 MB × $0.012/GB-h =
// 48000 µ$/h; 4096 MB × $3/GB-mo / 30 = 400000 µ$/day.
const P4: PlanPrice = { ramMb: 4096, hourlyMicros: 48_000, dailyMicros: 400_000, discountBps: 0 };
const P2: PlanPrice = { ramMb: 2048, hourlyMicros: 24_000, dailyMicros: 200_000, discountBps: 0 };
const FLAT_PRICE_4 = "Flat: $0.40 for each UTC day this 4 GB server runs. A day it stays stopped isn't charged.";
// The FlatBiller sweeps hourly (flat.go Run), so a run that ends before the
// next sweep isn't charged at all — "a day it runs is billed in full" said
// more than the code does. What always holds: a day that IS charged costs the
// whole daily price, however late the server started.
const FLAT_NOW = "Nothing is charged now. A charged day costs the full daily price, even if the server started late in the day.";
// A mid-day switch keeps what the old plan already charged today, and the new
// plan bills today too (review bill-08: the flat-day key stays posted while the
// meter starts charging; morning metered accruals stay while a flat day lands).
// The dialog says so rather than let the owner find it on the ledger.
const METERED_KEPT = "Metered time already billed today isn't refunded.";
const FLAT_KEPT = "If today's flat day is already charged, it isn't refunded, and metered time today is billed on top of it.";

describe("plan switch consequences, per switch", () => {
  it("metered -> flat", () => {
    expect(planSwitchConsequences("metered", "flat", P4)).toEqual([FLAT_PRICE_4, FLAT_NOW, METERED_KEPT]);
  });

  it("flat -> metered", () => {
    expect(planSwitchConsequences("flat", "metered", P4)).toEqual([
      "Metered: $0.048 per hour this 4 GB server is awake. Asleep, it costs nothing.",
      FLAT_KEPT,
    ]);
  });

  it("free -> metered", () => {
    expect(planSwitchConsequences("free", "metered", P2)).toEqual([
      "Metered: $0.024 per hour this 2 GB server is awake. Asleep, it costs nothing.",
      "From now on it draws from your wallet, not the free-hour grant.",
    ]);
  });

  it("free -> flat", () => {
    expect(planSwitchConsequences("free", "flat", P2)).toEqual([
      "Flat: $0.20 for each UTC day this 2 GB server runs. A day it stays stopped isn't charged.",
      FLAT_NOW,
      "From now on it draws from your wallet, not the free-hour grant.",
    ]);
  });

  it("a partner discount is named, and the price shown is the discounted one", () => {
    const half: PlanPrice = { ramMb: 4096, hourlyMicros: 24_000, dailyMicros: 200_000, discountBps: 5000 };
    expect(planSwitchConsequences("metered", "flat", half)).toEqual([
      "Flat: $0.20 for each UTC day this 4 GB server runs. A day it stays stopped isn't charged.",
      FLAT_NOW,
      METERED_KEPT,
      "Includes your 50% partner discount.",
    ]);
  });

  // Neither "once a day" nor "billed in full" survives the code: a mid-day RAM
  // increase on a flat server posts a second kind='flat' charge the same day
  // (ResizeServerWithCharge, ProrateRemainderOfDay), and the hourly sweep can
  // miss a short run entirely.
  it("no flat sentence promises one charge a day, or a full charge for every day it runs", () => {
    const flatCopy = [
      walletBillingNote(["flat"]),
      ...planSwitchConsequences("metered", "flat", P4),
      ...planSwitchConsequences("free", "flat", null),
    ].join(" ");
    expect(flatCopy).not.toMatch(/\bonce\b/i);
    expect(flatCopy).not.toMatch(/billed in full/i);
  });

  it("no price: the rule without a number, and it says the price is missing", () => {
    expect(planSwitchConsequences("metered", "flat", null)).toEqual([
      "Flat is billed per UTC day it runs. A day it stays stopped isn't charged.",
      FLAT_NOW,
      METERED_KEPT,
      "This server's price couldn't be loaded right now.",
    ]);
    expect(planSwitchConsequences("flat", "metered", null)).toEqual([
      "Metered is billed per GB-hour while it's awake. Asleep, it costs nothing.",
      FLAT_KEPT,
      "This server's price couldn't be loaded right now.",
    ]);
  });

  // What the switch doesn't give back (bill-08) and a price that couldn't be
  // loaded are disclosures, not terms of the new plan: PlanSwitch hands them to
  // the dialog as caveats, so they don't sit under the same green check.
  it("the not-refunded and price-missing lines are caveats; the plan's own terms are not", () => {
    for (const line of [METERED_KEPT, FLAT_KEPT, "This server's price couldn't be loaded right now."]) {
      expect(isPlanSwitchCaveat(line), line).toBe(true);
    }
    for (const line of [
      FLAT_PRICE_4,
      FLAT_NOW,
      "Metered is billed per GB-hour while it's awake. Asleep, it costs nothing.",
      "From now on it draws from your wallet, not the free-hour grant.",
      "Includes your 50% partner discount.",
    ]) {
      expect(isPlanSwitchCaveat(line), line).toBe(false);
    }
  });
});

function Switch(props: { plan: string }) {
  return (
    <ConfirmProvider>
      <PlanSwitch id="s1" plan={props.plan} running={false} />
    </ConfirmProvider>
  );
}

describe("plan switch dialog", () => {
  it("says it takes effect now and quotes this server's price", async () => {
    vi.mocked(actions.getPlanPriceAction).mockResolvedValue({ price: P4 });
    render(<Switch plan="metered" />);
    fireEvent.click(screen.getByRole("button", { name: /switch plan/i }));
    expect(await screen.findByText("Move this server from Metered to Flat 24/7? Takes effect now.")).toBeInTheDocument();
    expect(screen.getByText(FLAT_PRICE_4)).toBeInTheDocument();
    expect(screen.queryByText(/billing cycle/i)).toBeNull();
    expect(actions.getPlanPriceAction).toHaveBeenCalledWith("s1");
    const confirmBtns = screen.getAllByRole("button", { name: /switch plan/i });
    await act(async () => {
      fireEvent.click(confirmBtns[confirmBtns.length - 1]);
    });
    expect(actions.setServerPlanAction).toHaveBeenCalledWith("s1", "flat");
  });

  it("opens without a number when the price can't be loaded", async () => {
    vi.mocked(actions.getPlanPriceAction).mockRejectedValue(new Error("network"));
    render(<Switch plan="flat" />);
    fireEvent.click(screen.getByRole("button", { name: /switch plan/i }));
    expect(await screen.findByText("Move this server from Flat 24/7 to Metered? Takes effect now.")).toBeInTheDocument();
    expect(screen.getByText("Metered is billed per GB-hour while it's awake. Asleep, it costs nothing.")).toBeInTheDocument();
    expect(screen.getByText("This server's price couldn't be loaded right now.")).toBeInTheDocument();
  });

  it("lists what the switch doesn't refund as a caveat, apart from the plan's terms", async () => {
    vi.mocked(actions.getPlanPriceAction).mockResolvedValue({ price: P4 });
    render(<Switch plan="metered" />);
    fireEvent.click(screen.getByRole("button", { name: /switch plan/i }));
    expect((await screen.findByText(METERED_KEPT)).closest("ul")).toHaveClass("caveats");
    expect(screen.getByText(FLAT_PRICE_4).closest("ul")).not.toHaveClass("caveats");
    expect(screen.getByText(FLAT_NOW).closest("ul")).not.toHaveClass("caveats");
  });

  it("a price that couldn't load, and flat's already-charged day, are caveats too", async () => {
    vi.mocked(actions.getPlanPriceAction).mockRejectedValue(new Error("network"));
    render(<Switch plan="flat" />);
    fireEvent.click(screen.getByRole("button", { name: /switch plan/i }));
    expect((await screen.findByText("This server's price couldn't be loaded right now.")).closest("ul")).toHaveClass("caveats");
    expect(screen.getByText(FLAT_KEPT).closest("ul")).toHaveClass("caveats");
    expect(
      screen.getByText("Metered is billed per GB-hour while it's awake. Asleep, it costs nothing.").closest("ul"),
    ).not.toHaveClass("caveats");
  });

  it("free plan: neither button promises pay-per-played-hour", () => {
    render(<Switch plan="free" />);
    expect(screen.getByRole("button", { name: /switch to metered/i }).textContent!.trim()).toBe("Switch to Metered");
    expect(screen.queryByText(/played hour/i)).toBeNull();
  });

  // priceWithin only decides what the dialog shows: it stops WAITING for the
  // price, it doesn't end the action. Freeing the tab's action queue is the
  // server-side bound's job (getPlanPriceAction -> PLAN_PRICE_QUOTE_TIMEOUT_MS,
  // test/plan-price-action.test.ts).
  it("priceWithin: no answer in time, a refusal or a throw each mean no number", async () => {
    const never = new Promise<{ price?: PlanPrice }>(() => {});
    await expect(priceWithin(never, 5)).resolves.toBeNull();
    await expect(priceWithin(Promise.resolve({ price: P4 }), 1000)).resolves.toEqual(P4);
    await expect(priceWithin(Promise.resolve({ error: "Owner only" }), 1000)).resolves.toBeNull();
    await expect(priceWithin(Promise.reject(new Error("x")), 1000)).resolves.toBeNull();
  });

  it("with no answer, the dialog opens without a number once PLAN_PRICE_WAIT_MS has passed, not before", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      vi.mocked(actions.getPlanPriceAction).mockReturnValueOnce(
        new Promise<Awaited<ReturnType<typeof actions.getPlanPriceAction>>>(() => {}),
      );
      render(<Switch plan="metered" />);
      fireEvent.click(screen.getByRole("button", { name: /switch plan/i }));
      await act(async () => {
        await vi.advanceTimersByTimeAsync(PLAN_PRICE_WAIT_MS - 1);
      });
      expect(screen.queryByText(/Takes effect now/)).toBeNull();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1);
      });
      expect(screen.getByText("Move this server from Metered to Flat 24/7? Takes effect now.")).toBeInTheDocument();
      expect(screen.getByText("This server's price couldn't be loaded right now.")).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });
});

// ─── The retracted claims stay retracted ────────────────────────────────────
// Each phrase below was a false statement about billing or the first boot that
// shipped in web/components (see the sections above). Comments count too: a
// false comment is how the next session restores false copy.
const RETRACTED = ["fixed monthly price", "doesn't reduce it", "next billing cycle", "Preparing world"];

function walk(dir: string): string[] {
  const out: string[] = [];
  for (const e of readdirSync(dir)) {
    const full = join(dir, e);
    if (statSync(full).isDirectory()) out.push(...walk(full));
    else if (/\.(tsx?|jsx?)$/.test(e)) out.push(full);
  }
  return out;
}

describe("web/components carries none of the retracted claims", () => {
  it("no file says them, in copy or comments", () => {
    const root = join(__dirname, "..");
    const offenders: string[] = [];
    for (const f of walk(join(root, "components"))) {
      const rel = relative(root, f).split(sep).join("/");
      const src = readFileSync(f, "utf8").replace(/&apos;|’/g, "'").toLowerCase();
      for (const phrase of RETRACTED) if (src.includes(phrase.toLowerCase())) offenders.push(`${rel}: ${phrase}`);
    }
    expect(offenders).toEqual([]);
  });
});

// ─── Servers summary and wallet: the account's real plans ───────────────────
// meter.go skips flat (the FlatBiller charges it per day) and never touches the
// wallet for free; the summary line and the wallet page used to tell every
// account "you pay metered for active GB-hours" / "you only spend while people
// play" whatever it actually ran — and the meter bills awake minutes, players
// or not.
function srv(id: string, plan: string | undefined, ramMb: number): Server {
  return {
    id, hostname: `${id}.truetick.gg`, container: `mc_${id}`, addr: "0.0.0.0", state: "hibernated",
    wakeOnJoin: true, bedrockCrossplay: false, moving: false, canMoveToNodeWithRoom: false, moveSizeMb: 0,
    nextRenameAt: "", previousNames: [], renameHoldUntil: "", renameNextIfNow: "", renaming: false,
    renameAvailable: false, plan, ramMb,
  };
}

const RULE = {
  metered: "Metered servers bill per GB-hour while awake. Asleep, they cost nothing.",
  flat: "Flat servers bill per UTC day they run. A day one stays stopped isn't charged.",
  free: "Free-plan servers never draw from the wallet. They use a monthly grant of awake hours.",
};

describe("which plans an account has", () => {
  it("distinct, in a fixed order; a missing or unknown plan is metered (`plan ?? \"metered\"`)", () => {
    expect(accountPlans([])).toEqual([]);
    expect(accountPlans([{}])).toEqual(["metered"]);
    expect(accountPlans([{ plan: "weird" }])).toEqual(["metered"]);
    expect(accountPlans([{ plan: "free" }, { plan: "flat" }, { plan: "flat" }, { plan: "metered" }])).toEqual(["metered", "flat", "free"]);
  });
});

describe("servers summary line, per plan set", () => {
  it("metered only", () => {
    expect(serversSummaryLine([srv("a", "metered", 4096)])).toBe("1 server · 4096 MB total · you pay metered for active GB-hours");
  });
  it("flat only", () => {
    expect(serversSummaryLine([srv("a", "flat", 4096), srv("b", "flat", 8192)])).toBe(
      "2 servers · 12288 MB total · flat bills each server per UTC day it runs",
    );
  });
  it("free only", () => {
    expect(serversSummaryLine([srv("a", "free", 2048)])).toBe("1 server · 2048 MB total · free draws nothing from your wallet");
  });
  it("all three", () => {
    expect(serversSummaryLine([srv("a", "flat", 4096), srv("b", "free", 2048), srv("c", "metered", 2048)])).toBe(
      "3 servers · 8192 MB total · you pay metered for active GB-hours · flat bills each server per UTC day it runs · free draws nothing from your wallet",
    );
  });
});

// With no servers there is no plan to be specific about. The empty state said
// "you only pay for the GB-hours it actually runs" — metered's rule alone — so
// it now states both paid plans' rules (walletBillingNote(null)), the same
// sentences the wallet shows an account that has no servers yet.
describe("servers empty state", () => {
  it("states both paid plans' rules, not metered's alone", () => {
    render(<ServersEmptyOrList servers={[]} canCreate />);
    expect(screen.getByText(`${RULE.metered} ${RULE.flat}`)).toBeInTheDocument();
    expect(screen.queryByText(/GB-hours it actually runs/)).toBeNull();
  });
});

describe("wallet billing note, per plan set", () => {
  it("names only the plans the account has", () => {
    expect(walletBillingNote(["metered"])).toBe(RULE.metered);
    expect(walletBillingNote(["flat"])).toBe(RULE.flat);
    expect(walletBillingNote(["free"])).toBe(RULE.free);
    expect(walletBillingNote(["metered", "flat", "free"])).toBe(`${RULE.metered} ${RULE.flat} ${RULE.free}`);
  });
  it("no servers yet, or the list couldn't be read: both paid plans' rules, no claim about this account", () => {
    expect(walletBillingNote([])).toBe(`${RULE.metered} ${RULE.flat}`);
    expect(walletBillingNote(null)).toBe(`${RULE.metered} ${RULE.flat}`);
  });
  it("the wallet page builds its copy from the note, not the old one-plan sentences", () => {
    const src = readFileSync(join(__dirname, "..", "app/dashboard/wallet/page.tsx"), "utf8");
    expect(src).toContain("walletBillingNote(");
    expect(src).not.toMatch(/while people play|You pay metered for active GB-hours|billed metered for active GB-hours/);
  });
  // No server starts or wakes at a non-positive balance, whatever its plan:
  // admit's BalanceOK is WalletPositive (balance_micros > 0) with no plan check
  // (cmd/controlplane/main.go; internal/lifecycle/controller.go admit), and an
  // agent node's AuthorizeWake checks the balance before the free-grant gate
  // (internal/clustersvc/controlserver.go). The empty state renders only at
  // exactly $0 (walletUtils.shouldShowEmpty). So "to start" holds for a
  // Free-only account too — Free-plan servers just never draw from the wallet.
  it("empty wallet: funds are needed 'to start' on every account, Free-only included", () => {
    expect(walletEmptyBody(["metered"], PAY_METHODS_SHORT)).toBe(`Add funds by ${PAY_METHODS_SHORT} to start. ${RULE.metered}`);
    expect(walletEmptyBody(null, PAY_METHODS_SHORT)).toBe(`Add funds by ${PAY_METHODS_SHORT} to start. ${RULE.metered} ${RULE.flat}`);
    expect(walletEmptyBody(["free"], PAY_METHODS_SHORT)).toBe(
      `Add funds by ${PAY_METHODS_SHORT} to start. At a $0 balance no server can start or wake, Free-plan ones included. ${RULE.free}`,
    );
    expect(readFileSync(join(__dirname, "..", "app/dashboard/wallet/page.tsx"), "utf8")).toContain("walletEmptyBody(");
  });
  it("empty wallet: any account with a Free-plan server hears that the $0 gate covers it", () => {
    expect(walletEmptyBody(["free"], PAY_METHODS_SHORT)).toMatch(/^Add funds by .+ to start\b/);
    expect(walletEmptyBody(["metered", "free"], PAY_METHODS_SHORT)).toBe(
      `Add funds by ${PAY_METHODS_SHORT} to start. At a $0 balance no server can start or wake, Free-plan ones included. ${RULE.metered} ${RULE.free}`,
    );
    for (const plans of [["free"], ["flat", "free"], ["metered"], ["flat"], [], null] as (Plan[] | null)[]) {
      const body = walletEmptyBody(plans, PAY_METHODS_SHORT);
      expect(body).toMatch(/\bto start\b/);
      expect(body).not.toMatch(/when you want/);
    }
  });
});

// Profile → Billing told every account "You pay metered for active GB-hours.
// Sleeping costs nothing." — the clause the wallet and the servers summary had
// already dropped — so a flat-only owner read that they pay metered (final
// review copy:F7). It now says what the wallet says, for the account's plans.
describe("profile billing pane, per plan set", () => {
  function billingText(plans?: Plan[] | null): string {
    render(
      <ConfirmProvider>
        <ProfileRail
          email="owner@x.com" accountId="acc1" role="user" emailVerified serverCount={1}
          balanceMicros={1_000_000} balanceDenied={false}
          discordLinked={false} discordDenied={false} discordInvite="https://discord.gg/x" botInvite="https://discord.gg/bot"
          referralCode="" referralInvitedCount={0} referralEarnedMicros={0} appTokens={[]} plans={plans}
        />
      </ConfirmProvider>,
    );
    fireEvent.click(screen.getByText("Billing"));
    return document.querySelector(".rail-pane")!.textContent!;
  }

  it("a flat-only account hears flat's rule, never that it pays metered", () => {
    const text = billingText(["flat"]);
    expect(text).toContain(RULE.flat);
    expect(text).not.toContain(RULE.metered);
    expect(text).not.toMatch(/pay metered/i);
  });

  it("a free-only account hears that free never draws from the wallet", () => {
    const text = billingText(["free"]);
    expect(text).toContain(RULE.free);
    expect(text).not.toMatch(/pay metered/i);
  });

  it("plans unknown: both paid plans' rules, no claim about this account", () => {
    for (const plans of [undefined, null, []] as (Plan[] | null | undefined)[]) {
      const text = billingText(plans);
      expect(text).toContain(`${RULE.metered} ${RULE.flat}`);
      expect(text).not.toMatch(/You pay metered/);
      cleanup();
    }
  });

  it("the profile page hands the rail the account's own plans", () => {
    const src = readFileSync(join(__dirname, "..", "app/dashboard/profile/page.tsx"), "utf8");
    expect(src).toContain("accountPlans(");
  });
});

// ─── Closing the account: only paid credit is refundable ────────────────────
// /refunds §1: credit that reached the wallet without a payment (signup bonus,
// promo code, Earn contribution — referral rewards are the same kind, ledger
// kind referral_reward) "does not convert into a refund", and a mixed wallet's
// refund "is capped at what you actually paid us"; §3: refunds go "back to the
// original payment method". The delete-account pane used to promise the WHOLE
// balance "to your card" — bonus credit, a negative balance, and PayPal payers
// included.
const PAID_ONLY =
  "Credit you paid for and haven't spent is refunded to your original payment method per the refund policy; welcome, promo, referral and Earn credit isn't.";

function Profile({ balanceMicros, balanceDenied = false }: { balanceMicros: number | null; balanceDenied?: boolean }) {
  return (
    <ConfirmProvider>
      <ProfileRail
        email="owner@x.com" accountId="acc1" role="user" emailVerified serverCount={1}
        balanceMicros={balanceMicros} balanceDenied={balanceDenied}
        discordLinked={false} discordDenied={false} discordInvite="https://discord.gg/x" botInvite="https://discord.gg/bot"
        referralCode="" referralInvitedCount={0} referralEarnedMicros={0} appTokens={[]}
      />
    </ConfirmProvider>
  );
}

function dangerText(): string {
  fireEvent.click(screen.getByText("Danger"));
  return document.querySelector(".danger p")!.textContent!;
}

function openDeleteDialog() {
  fireEvent.click(screen.getByRole("button", { name: /delete account/i }));
}

describe("delete account, per balance", () => {
  it("positive balance: the paid part only, capped by the balance", () => {
    render(<Profile balanceMicros={5_000_000} />);
    expect(dangerText()).toBe(
      `Closing your account permanently deletes all servers and their worlds. ${PAID_ONLY} Your balance is $5.00. A refund is capped at the part you paid for. This can't be undone.`,
    );
    openDeleteDialog();
    expect(
      screen.getByText(
        "Credit you paid for and haven't spent is refunded to your original payment method per the refund policy, up to your $5.00 balance; welcome, promo, referral and Earn credit isn't",
      ),
    ).toBeInTheDocument();
  });

  it("zero or negative balance: nothing to refund, no amount promised", () => {
    render(<Profile balanceMicros={-1_400_000} />);
    expect(dangerText()).toBe(
      `Closing your account permanently deletes all servers and their worlds. ${PAID_ONLY} Your balance is -$1.40, so there's nothing to refund. This can't be undone.`,
    );
    openDeleteDialog();
    expect(screen.getByText("Your balance is -$1.40, so there is no unused credit to refund")).toBeInTheDocument();
  });

  it("balance unknown: the rule, and why there's no amount", () => {
    render(<Profile balanceMicros={null} balanceDenied />);
    expect(dangerText()).toBe(
      `Closing your account permanently deletes all servers and their worlds. ${PAID_ONLY} (Only the account owner can see the amount.) This can't be undone.`,
    );
  });

  it("never promises the whole balance, or a card", () => {
    for (const b of [5_000_000, 0, -1_400_000, null]) {
      const { unmount } = render(<Profile balanceMicros={b} />);
      const text = dangerText();
      openDeleteDialog();
      const all = `${text} ${document.body.textContent}`;
      expect(all).not.toMatch(/to your card|Unused credit \(\$|Unused credit \(-/);
      unmount();
    }
  });

  it("the pane points at a backup, the thing the panel can actually download", () => {
    render(<Profile balanceMicros={0} />);
    fireEvent.click(screen.getByText("Danger"));
    expect(screen.getByText("Prefer a copy first? Download a backup of each server.")).toBeInTheDocument();
  });
});

// ─── Terms: §6 is held for the founder ──────────────────────────────────────
// Narrowing §6's "we'll refund unused wallet credit" to paid credit changes the
// Terms, and §8 promises that material changes are announced at least 14 days
// before they take effect. Whether this one is material is the founder's legal
// call, not this branch's: the Terms ship as published until it's made (the
// aligned §6 text is in commit 49dadc54). The delete-account copy above doesn't
// lean on §6 — it restates the refund policy, which §3 already hands refunds to.
function termsSection(container: HTMLElement, title: string): Element {
  const h = [...container.querySelectorAll("h2")].find((e) => e.textContent === title)!;
  return h.nextElementSibling!;
}

describe("terms: §6 held, refunds are the refund policy's", () => {
  it("§3 hands refunds to the refund policy the delete-account copy restates", () => {
    const { container } = render(<Terms />);
    const payments = termsSection(container, "3. Payments");
    expect(payments.textContent).toContain("Refunds are covered by the refund policy.");
    expect(payments.querySelector('a[href="/refunds"]')).not.toBeNull();
  });

  it("the page ships as published: §6 and its date change only with the founder's §8 decision", () => {
    const { container } = render(<Terms />);
    expect(termsSection(container, "6. Termination").textContent).toBe(
      "You can delete your servers and stop using the service at any time. We may suspend or terminate accounts that " +
        "violate section 4 or attempt to defraud the service. On termination we'll refund unused wallet credit unless " +
        "the account was used for fraud or illegal activity.",
    );
    expect(container.textContent).toContain("Last updated: June 16, 2026");
  });
});

// ─── Help: the panel tour describes the page as built ───────────────────────
// page.tsx passes costLine only for `running && plan === "metered"`, and the
// six info tiles were replaced by one ServerSpecLine (ADR-0072). The tour said
// the cost line showed "regardless of plan" over "a row of info tiles".
describe("help: panel tour", () => {
  const md = readFileSync(join(__dirname, "..", "content/help/panel-tour.md"), "utf8");

  it("the cost line belongs to a running metered server only", () => {
    expect(md).toContain('Only a running **metered** server also gets a cost line there, "Live — billing for active GB-hours"');
    expect(md).not.toMatch(/regardless of plan/);
  });

  it("one spec line, not a row of tiles", () => {
    expect(md).toContain("one line lists the fixed facts");
    expect(md).not.toMatch(/info tiles|Under the tiles/);
  });

  // Same rule as lib/plan.ts: a mid-day RAM increase posts a second
  // kind='flat' charge (resize.go ProrateRemainderOfDay), so no flat sentence
  // says "once". The spec line's "change" link opens Settings
  // (ServerSpecLine: #section-settings), which has no plan control — the plan
  // switch sits in the server bar's ⋯ menu, for the owner (page.tsx overflow).
  it("flat bills per UTC day it runs, not 'once', and the link is to Settings, not a plan change", () => {
    expect(md).toContain("a **flat** server is billed per UTC day it runs");
    expect(md).not.toMatch(/billed once per UTC day/);
    expect(md).toContain("with a link to Settings; the plan itself switches from the top row's ⋯ menu (owner-only)");
    expect(md).not.toMatch(/with a link to change them/);
  });
});

// ─── Spend cap: flat is outside it, and not "fixed monthly" ─────────────────
// The cap sleeps metered servers only (meter.go), and MonthSpend sums
// kind = 'accrual' rows only (internal/store/query.sql), so flat charges
// neither count toward it nor get stopped by it.
describe("spend cap card", () => {
  it("says how flat bills and that the cap doesn't touch it", () => {
    render(<SpendCapCard capMicros={0} monthSpendMicros={0} />);
    expect(
      screen.getByText("Applies to metered servers. Flat servers bill per UTC day they run and aren't limited by this cap."),
    ).toBeInTheDocument();
  });
});
