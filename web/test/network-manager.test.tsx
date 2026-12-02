import { beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { NetworkManager } from "@/components/dashboard/NetworkManager";
import { NetworkBadge } from "@/components/dashboard/NetworkBadge";
import { ConfirmProvider } from "@/components/ui";

// Server-networks phase 1d task 3, extended by multi-region networks task 12:
// NetworkManager is the proxy-side management UI, now fed by `regions` (one
// entry per proxy/node in the network, spec 2026-08-15) rather than a flat
// attachedBackends list. NetworkBadge is the backend-side membership
// indicator, unchanged. Both are pure client components fed by RSC props —
// the panel never calls lib/api from the browser.
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
const deleteNetworkAction = vi.fn(async (_networkId: string) => ({} as { error?: string }));
const restartServerAction = vi.fn(async (_id: string) => ({} as { error?: string }));
const startServerAction = vi.fn(async (_id: string) => ({} as { error?: string }));
vi.mock("@/app/actions", () => ({
  createNetworkAction: async () => ({}),
  attachServerAction: async () => ({}),
  detachServerAction: async () => ({}),
  deleteNetworkAction: (networkId: string) => deleteNetworkAction(networkId),
  attachProxyAction: async () => ({}),
  setNetworkAuthModeAction: async () => ({}),
  restartServerAction: (id: string) => restartServerAction(id),
  startServerAction: (id: string) => startServerAction(id),
}));

// Wraps NetworkManager in the same ConfirmProvider the real dashboard layout
// supplies — useConfirm() with no provider silently resolves false (the
// Ctx default), which would make the delete button look "safe" in a test
// for the wrong reason (never reaching the confirm code at all).
function withConfirm(children: ReactNode) {
  return <ConfirmProvider>{children}</ConfirmProvider>;
}

const TWO_REGIONS = [
  { proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", backends: [], current: true },
  { proxyId: "px-na", hostname: "na.example", nodeLabel: "na-1", backends: [], current: false },
];

const ONE_REGION_ONE_BACKEND = [
  {
    proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", current: true,
    backends: [{ id: "b1", hostname: "b1.example", state: "running", private_: true, networkPort: 32300 }],
  },
];

describe("NetworkManager", () => {
  it("proxy with no network yet: offers Create network", () => {
    render(
      <NetworkManager proxyServerId="px" proxyHostname="px.truetick.gg" networkId={null}
        regions={[]} candidateServers={[{ id: "b1", hostname: "b1.truetick.gg" }]} sameNodeHint={false} />,
    );
    expect(screen.getByRole("button", { name: /Create network/ })).toBeTruthy();
    // Task 9 audit: the arc (task 8) now writes each backend's Velocity
    // forwarding config and secret itself — "enable velocity-support
    // yourself" stopped being true and became exactly the kind of stale
    // manual-setup claim this arc exists to remove. The one requirement
    // that's still real is the core family (design spec §3.3a: only
    // Paper/Purpur read config/paper-global.yml at all).
    expect(screen.getByText(/Paper or Purpur/)).toBeTruthy();
    expect(screen.queryByText(/velocity-support/)).toBeNull();
  });

  it("shows every region of the network, marking the one being viewed", () => {
    render(
      <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
        regions={TWO_REGIONS} candidateServers={[]} sameNodeHint={false} />,
    );
    expect(screen.getByText(/na\.example/)).toBeTruthy();
    expect(screen.getByText(/eu-1/)).toBeTruthy();
    expect(screen.getByText(/this proxy/)).toBeTruthy();
  });

  it("states plainly that player data does not travel between regions", () => {
    render(
      <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
        regions={TWO_REGIONS} candidateServers={[]} sameNodeHint={false} />,
    );
    expect(screen.getByText(/player data.*does not.*between regions/i)).toBeTruthy();
  });

  // Task 9 (design spec §6): the disclaimer stops being a dead end and
  // becomes a fork — it links to the guide for syncing player data across
  // regions with the owner's own database.
  it("links the player-data disclaimer to the cross-region sync guide", () => {
    render(
      <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
        regions={TWO_REGIONS} candidateServers={[]} sameNodeHint={false} />,
    );
    const link = screen.getByRole("link", { name: /sync it yourself/i });
    expect(link).toHaveAttribute("href", "/guides/cross-region-player-data");
  });

  it("states the transfer version requirement honestly (available to 1.20.5+, not \"old clients get kicked\")", () => {
    render(
      <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
        regions={TWO_REGIONS} candidateServers={[]} sameNodeHint={false} />,
    );
    expect(screen.getByText(/available to clients 1\.20\.5\+/i)).toBeTruthy();
    expect(screen.queryByText(/kick/i)).toBeNull();
  });

  // The port in a proxy address is only unique per NODE, so the same port
  // number can legitimately appear in more than one region's row — that half
  // is a fact about the address and survives.
  //
  // Final branch review, I1: the other half ("Only paste addresses from the
  // region you're wiring") did not. The arc writes every proxy's [servers]
  // block itself — there is nothing left for the owner to paste anywhere, and
  // this same file's own comment ("shown only so the number is traceable, not
  // as instructions to act on") and the guide ("shown for your own reference,
  // not something you need to copy anywhere") already said so. The panel and
  // the guide were contradicting each other about the same number in one
  // release, and this test was pinning the wrong side of it.
  it("explains the address is node-local without telling the owner to copy it anywhere", () => {
    render(
      <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
        regions={TWO_REGIONS} candidateServers={[]} sameNodeHint={false} />,
    );
    expect(screen.getByText(/only dials from its own region/i)).toBeTruthy();
    expect(screen.queryByText(/paste/i)).toBeNull();
    expect(screen.queryByText(/copy/i)).toBeNull();
  });

  it("proxy with a network + backend: lists members, port, and an attach control", () => {
    render(
      <NetworkManager proxyServerId="px" proxyHostname="px.truetick.gg" networkId="net1"
        regions={ONE_REGION_ONE_BACKEND}
        candidateServers={[{ id: "b2", hostname: "b2.truetick.gg" }]} sameNodeHint={false} />,
    );
    expect(screen.getByText(/b1\.example/)).toBeTruthy();
    // The attached backend row shows its private state and the proxy dial address.
    expect(screen.getByText(/· running · private/)).toBeTruthy();
    expect(screen.getAllByText(/172\.17\.0\.1:32300/).length).toBeGreaterThan(0);
    expect(screen.getByRole("button", { name: /Detach/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /Attach/ })).toBeTruthy();
    expect(screen.getByLabelText("Server to attach")).toBeTruthy();
  });

  // Task 8: the arc now renders the proxy's [servers] block and forwarding
  // secret itself (predates the panel entirely, no restart needed for
  // backends) — the manual-wiring instructions and secret warning that used
  // to sit here would teach the owner to hand-break what the system now
  // keeps correct. Regression guard for the whole block, not just one line.
  it("carries no manual wiring instructions or forwarding-secret warning", () => {
    render(
      <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
        regions={ONE_REGION_ONE_BACKEND} candidateServers={[]} sameNodeHint={false} />,
    );
    expect(screen.queryByText(/how to wire/i)).toBeNull();
    expect(screen.queryByText(/forwarding\.secret/i)).toBeNull();
    expect(screen.queryByText(/online-mode=false/i)).toBeNull();
    expect(screen.queryByText(/only for backends in this region/i)).toBeNull();
  });

  // Task 8 wiring-state model (design spec §4.2a): "applied" is never a
  // stored fact — the panel derives it from two real numbers: this proxy's
  // own last successful start (Server.lastActiveAt) and the network's
  // config-changed timestamp. No third "configAppliedAt"/"configError" prop
  // exists (superseded brief) — this is the real shape.
  describe("wiring state (task 8, design spec §4.2a)", () => {
    const REGION_RUNNING = {
      proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", backends: [], current: true,
      lastActiveAt: "2026-08-17T10:00:00Z", state: "running",
    };
    const REGION_NEVER_STARTED = {
      proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", backends: [], current: true,
      state: "hibernated",
    };
    const REGION_FAILED = {
      proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", backends: [], current: true,
      state: "start_failed",
      startError: "java.lang.OutOfMemoryError: full raw crash log here",
      startErrorSummary: "Ran out of memory.",
      startErrorSuggestion: "Increase RAM or remove some plugins.",
    };

    it("shows when this proxy last started and never claims a config was 'applied'", () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[REGION_RUNNING]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.getByText(/last started/i)).toBeTruthy();
      expect(screen.queryByText(/\bapplied\b/i)).toBeNull();
    });

    it("never started yet: honest empty state, not a fabricated timestamp, and no claim of a stale start that never happened", () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[REGION_NEVER_STARTED]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.getByText(/not started yet/i)).toBeTruthy();
      // Important from review: config_changed_at is set to now() when the
      // network row is created, so a freshly-created region whose proxy has
      // never started would otherwise ALSO show "configuration changed
      // after this proxy last started" alongside "Not started yet" — two
      // statements that contradict each other, since there was no prior
      // start for anything to have changed after.
      expect(screen.queryByText(/changed after this proxy last started/i)).toBeNull();
    });

    it("says the network config changed after this proxy last started, in the exact safe-direction wording — not 'this region has unapplied changes'", async () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[REGION_RUNNING]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T12:00:00Z" />,
      );
      expect(screen.getByText(/network configuration changed after this proxy last started/i)).toBeTruthy();
      expect(screen.queryByText(/this region has unapplied changes/i)).toBeNull();
      expect(screen.queryByText(/your config is out of date/i)).toBeNull();
      const btn = screen.getByRole("button", { name: /restart this proxy/i });
      fireEvent.click(btn);
      await waitFor(() => expect(restartServerAction).toHaveBeenCalledWith("px-eu"));
    });

    it("does not claim a config change when this proxy started after the last network change", () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[REGION_RUNNING]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.queryByText(/configuration changed/i)).toBeNull();
      expect(screen.queryByRole("button", { name: /restart this proxy/i })).toBeNull();
    });

    // Final branch review, C3: staleness was a PROXY-only line, so the panel's
    // one instruction after an auth-mode change was "Restart this proxy" —
    // which lands the network in exactly the half-applied state the arc exists
    // to remove (velocity.toml on the new mode, paper-global.yml still on the
    // old one; PaperMC requires them to match, the player is kicked at login,
    // and the backend's log is clean — design spec §1/§5).
    const RUNNING_BACKEND_STALE = [{
      proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", current: true,
      lastActiveAt: "2026-08-17T10:00:00Z", state: "running",
      backends: [{
        id: "b1", hostname: "b1.example", state: "running", private_: true, networkPort: 32300,
        lastActiveAt: "2026-08-17T10:00:00Z",
      }],
    }];

    it("flags a backend that hasn't restarted since the network config changed, on its own row", async () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={RUNNING_BACKEND_STALE} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T12:00:00Z" />,
      );
      expect(screen.getByText(/network configuration changed after this backend last started/i)).toBeTruthy();
      const btn = screen.getByRole("button", { name: /restart b1\.example/i });
      fireEvent.click(btn);
      await waitFor(() => expect(restartServerAction).toHaveBeenCalledWith("b1"));
    });

    it("does not flag a backend that started after the last network change", () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={RUNNING_BACKEND_STALE} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.queryByText(/changed after this backend last started/i)).toBeNull();
      expect(screen.queryByRole("button", { name: /restart b1\.example/i })).toBeNull();
    });

    it("makes no staleness claim about a backend that has never started", () => {
      const neverStarted = [{
        ...RUNNING_BACKEND_STALE[0],
        backends: [{ id: "b1", hostname: "b1.example", state: "hibernated", private_: true, networkPort: 32300 }],
      }];
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={neverStarted} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T12:00:00Z" />,
      );
      expect(screen.queryByText(/changed after this backend last started/i)).toBeNull();
    });

    // A sleeping backend renders its config on its own next boot (design spec
    // §4.1 — the render hangs off the pre-start step), so it gets the fact
    // without a restart button it doesn't need.
    it("tells a sleeping stale backend its config is written on its next start, with no restart button", () => {
      const sleeping = [{
        ...RUNNING_BACKEND_STALE[0],
        backends: [{
          id: "b1", hostname: "b1.example", state: "hibernated", private_: true, networkPort: 32300,
          lastActiveAt: "2026-08-17T10:00:00Z",
        }],
      }];
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={sleeping} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T12:00:00Z" />,
      );
      expect(screen.getByText(/written the next time it starts/i)).toBeTruthy();
      expect(screen.queryByRole("button", { name: /restart b1\.example/i })).toBeNull();
    });

    // Final branch review, I7: listServers fails soft to [], which used to
    // render as "Not started yet" + "No backends attached yet" for every
    // region — a claim about the past built from a failed fetch.
    it("a region it couldn't read says so, instead of claiming the proxy never started", () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[{ proxyId: "px-eu", hostname: "px-eu", nodeLabel: "", backends: [], current: true, unavailable: true }]}
          candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T12:00:00Z" />,
      );
      expect(screen.getByText(/couldn't load this region/i)).toBeTruthy();
      expect(screen.queryByText(/not started yet/i)).toBeNull();
      expect(screen.queryByText(/no backends attached yet/i)).toBeNull();
      expect(screen.queryByText(/changed after this proxy last started/i)).toBeNull();
    });

    it("a failed last start shows the EXISTING diagnosis (summary/suggestion), not an invented one, and never claims applied/not applied", async () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[REGION_FAILED]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.getByText(/last start failed/i)).toBeTruthy();
      expect(screen.getByText(/ran out of memory/i)).toBeTruthy();
      expect(screen.getByText(/increase ram or remove some plugins/i)).toBeTruthy();
      expect(screen.queryByText(/\bapplied\b/i)).toBeNull();
      expect(screen.queryByText(/not applied/i)).toBeNull();
      const btn = screen.getByRole("button", { name: /retry start/i });
      fireEvent.click(btn);
      await waitFor(() => expect(startServerAction).toHaveBeenCalledWith("px-eu"));
    });

    // Live-QA fix wave 2, C1. The wiring lands on a proxy's SECOND start: the
    // render splices into the velocity.toml the image downloads and never
    // creates one (design spec §3.3b), so on the first start there is no file
    // to splice into. The panel's one staleness rule cannot see that — in the
    // order the panel itself offers (create proxy -> create network -> attach
    // -> start) the config changed BEFORE the first start, so
    // configChangedAt > lastActiveAt is false and the tab said nothing. Silence
    // is not neutral here: our published guide tells the owner to skip a
    // restart the tab isn't asking for, while the backend already demands a
    // Velocity handshake and the proxy is still on the stock file
    // (player-info-forwarding-mode = "NONE", try = ["lobby"]) — the player
    // never reaches the backend at all.
    //
    // bakedAt == lastActiveAt is the existing signal: SetServerState stamps
    // both from one now() on the first running transition and moves only
    // last_active_at after that (internal/store/query.sql), so equality means
    // "started exactly once" and the wiring cannot have been written.
    const REGION_STARTED_ONCE = {
      proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", backends: [], current: true,
      lastActiveAt: "2026-08-17T10:00:00Z", bakedAt: "2026-08-17T10:00:00Z", state: "running",
    };

    it("a proxy that has only ever started once is told the wiring lands on its next start — even though the config changed BEFORE that start", async () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[REGION_STARTED_ONCE]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.getByText(/only started once/i)).toBeTruthy();
      // The other rule's sentence would be a lie for this reason: nothing
      // changed after the last start. Reusing it is exactly what the brief
      // forbids.
      expect(screen.queryByText(/changed after this proxy last started/i)).toBeNull();
      const btn = screen.getByRole("button", { name: /restart this proxy/i });
      fireEvent.click(btn);
      await waitFor(() => expect(restartServerAction).toHaveBeenCalledWith("px-eu"));
    });

    it("says it once, not twice, when the config ALSO changed after that single start", () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[REGION_STARTED_ONCE]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T12:00:00Z" />,
      );
      expect(screen.getByText(/only started once/i)).toBeTruthy();
      expect(screen.queryByText(/changed after this proxy last started/i)).toBeNull();
      expect(screen.getAllByRole("button", { name: /restart this proxy/i })).toHaveLength(1);
    });

    it("makes no first-start claim about a proxy that has started more than once", () => {
      const startedTwice = {
        ...REGION_STARTED_ONCE, bakedAt: "2026-08-16T10:00:00Z",
      };
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[startedTwice]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.queryByText(/only started once/i)).toBeNull();
      expect(screen.queryByRole("button", { name: /restart this proxy/i })).toBeNull();
    });

    // A proxy that is not running gets the fact without a button it cannot
    // act on, the same shape the sleeping-backend row already uses.
    it("a stopped proxy that has only started once is told, with no restart button", () => {
      const stopped = { ...REGION_STARTED_ONCE, state: "hibernated" };
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[stopped]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.getByText(/only started once/i)).toBeTruthy();
      expect(screen.queryByRole("button", { name: /restart this proxy/i })).toBeNull();
    });

    // A failed last start already tells the owner what to do (retry), and the
    // retry IS the start that writes the wiring — two prompts would compete.
    it("a failed last start still wins over the first-start line", () => {
      const failedAfterOneStart = {
        ...REGION_FAILED, lastActiveAt: "2026-08-17T10:00:00Z", bakedAt: "2026-08-17T10:00:00Z",
      };
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[failedAfterOneStart]} candidateServers={[]} sameNodeHint={false}
          authMode="premium" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.getByText(/last start failed/i)).toBeTruthy();
      expect(screen.queryByText(/only started once/i)).toBeNull();
    });
  });

  // Task 8 / design spec §5: auth mode is a property of the whole network.
  describe("authentication mode toggle (task 8, design spec §5)", () => {
    it("shows the network's current authentication mode", () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={TWO_REGIONS} candidateServers={[]} sameNodeHint={false}
          authMode="offline" configChangedAt="2026-08-17T09:00:00Z" />,
      );
      expect(screen.getByRole("button", { name: /^offline$/i }).getAttribute("aria-pressed")).toBe("true");
      expect(screen.getByRole("button", { name: /^premium$/i }).getAttribute("aria-pressed")).toBe("false");
    });

    // Final review, Minor 7, third layer: lib/api's toNetwork and the server
    // page both stopped substituting "premium" for a missing mode; this
    // component's own prop default was still doing it, so an unfed caller
    // painted Premium as the network's live mode from nothing.
    it("with no mode known, neither toggle claims to be the network's current one", () => {
      render(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={TWO_REGIONS} candidateServers={[]} sameNodeHint={false} />,
      );
      expect(screen.getByRole("button", { name: /^premium$/i }).getAttribute("aria-pressed")).toBe("false");
      expect(screen.getByRole("button", { name: /^offline$/i }).getAttribute("aria-pressed")).toBe("false");
    });

    it("changing mode requires confirming with the proxy hostname and names the UUID consequence in plain words, not 'may affect data'", async () => {
      const onSetMode = vi.fn().mockResolvedValue({});
      render(
        withConfirm(
          <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
            regions={TWO_REGIONS} candidateServers={[]} sameNodeHint={false}
            authMode="premium" configChangedAt="2026-08-17T09:00:00Z" setAuthMode={onSetMode} />,
        ),
      );
      fireEvent.click(screen.getByRole("button", { name: /^offline$/i }));
      await waitFor(() => expect(screen.getByText(/different player uuid/i)).toBeInTheDocument());
      expect(screen.getByText(/inventories, homes, permissions/i)).toBeInTheDocument();
      expect(screen.queryByText(/may affect data/i)).toBeNull();
      expect(onSetMode).not.toHaveBeenCalled();

      fireEvent.change(screen.getByPlaceholderText("eu.example"), { target: { value: "eu.example" } });
      const confirmBtn = screen.getByRole("button", { name: /^change mode$/i }) as HTMLButtonElement;
      fireEvent.click(confirmBtn);
      await waitFor(() => expect(onSetMode).toHaveBeenCalledWith("net-1", "px-eu", "offline"));
    });

    // Final branch review, C3: the switch moves the network's
    // config_changed_at, so afterwards every region reads as stale and offers
    // "Restart this proxy" — and doing exactly that produces the desync this
    // arc removes, because the backends' own half of the mode (paper-global.yml
    // proxies.velocity.online-mode) is only rendered on THEIR next start. The
    // dialog has to name that before the owner commits, with a count taken
    // from the regions it was handed, not a guess.
    const TWO_RUNNING_BACKENDS = [
      {
        proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", current: true, state: "running",
        backends: [
          { id: "b1", hostname: "b1.example", state: "running", private_: true, networkPort: 32300 },
          { id: "b2", hostname: "b2.example", state: "hibernated", private_: true, networkPort: 32301 },
        ],
      },
      {
        proxyId: "px-na", hostname: "na.example", nodeLabel: "na-1", current: false, state: "running",
        backends: [{ id: "b3", hostname: "b3.example", state: "running", private_: false, networkPort: 32300 }],
      },
    ];

    it("names the backend restarts a mode change forces, counting the ones actually running", async () => {
      render(
        withConfirm(
          <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
            regions={TWO_RUNNING_BACKENDS} candidateServers={[]} sameNodeHint={false}
            authMode="premium" configChangedAt="2026-08-17T09:00:00Z" setAuthMode={vi.fn().mockResolvedValue({})} />,
        ),
      );
      fireEvent.click(screen.getByRole("button", { name: /^offline$/i }));
      // 2 of the 3 backends are running (b1, b3) — the number comes from the
      // regions prop, so a different fixture shows a different number.
      await waitFor(() => expect(screen.getByText(/2 backends.*running now/i)).toBeInTheDocument());
      expect(screen.getByText(/only picks up the new mode on its own next start/i)).toBeInTheDocument();
    });

    it("says so honestly when a mode change forces no backend restart at all", async () => {
      const allAsleep = [{
        proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", current: true, state: "running",
        backends: [{ id: "b1", hostname: "b1.example", state: "hibernated", private_: true, networkPort: 32300 }],
      }];
      render(
        withConfirm(
          <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
            regions={allAsleep} candidateServers={[]} sameNodeHint={false}
            authMode="premium" configChangedAt="2026-08-17T09:00:00Z" setAuthMode={vi.fn().mockResolvedValue({})} />,
        ),
      );
      fireEvent.click(screen.getByRole("button", { name: /^offline$/i }));
      await waitFor(() => expect(screen.getByText(/no backend in this network is running/i)).toBeInTheDocument());
    });
  });

  it("empty candidate list due to node mismatch shows the same-node hint", () => {
    render(
      <NetworkManager proxyServerId="px" proxyHostname="px.truetick.gg" networkId="net1"
        regions={[{ proxyId: "px", hostname: "px.truetick.gg", nodeLabel: "eu-1", backends: [], current: true }]}
        candidateServers={[]} sameNodeHint={true} />,
    );
    expect(screen.getByText(/same node as this proxy/)).toBeTruthy();
    // No attach select when there's nothing eligible.
    expect(screen.queryByLabelText("Server to attach")).toBeNull();
  });

  // Task 16: attachProxyAction/attachProxyToNetwork (task 12) were written and
  // tested but never wired to any button — a network could only ever grow
  // within a single region from the panel. This is the button.
  it("offers eligible proxies as new regions and attaches the chosen one", async () => {
    const onAttach = vi.fn().mockResolvedValue({});
    const { getByRole, getByLabelText } = render(
      <NetworkManager
        proxyServerId="px-na" proxyHostname="na.example" networkId="net-1"
        regions={[{ proxyId: "px-na", hostname: "na.example", nodeLabel: "na-1", backends: [], current: true }]}
        candidateProxies={[{ id: "px-eu", hostname: "eu.example", nodeLabel: "eu-1" }]}
        candidateServers={[]} sameNodeHint={false} attachProxy={onAttach} />,
    );
    fireEvent.change(getByLabelText(/proxy to add/i), { target: { value: "px-eu" } });
    fireEvent.click(getByRole("button", { name: /add region/i }));
    await waitFor(() => expect(onAttach).toHaveBeenCalledWith("net-1", "px-eu"));
  });

  // Task 16 step 4: an empty select must say WHY, same class as the backend-
  // attach refusal fixed earlier — three distinct causes, not one blank box.
  it("explains an empty region-add control: no flat proxy at all", () => {
    render(
      <NetworkManager
        proxyServerId="px-na" proxyHostname="na.example" networkId="net-1"
        regions={[{ proxyId: "px-na", hostname: "na.example", nodeLabel: "na-1", backends: [], current: true }]}
        candidateProxies={[]} hasFlatProxy={false} hasFreeFlatProxy={false}
        candidateServers={[]} sameNodeHint={false} />,
    );
    expect(screen.getByText(/flat plan/i)).toBeTruthy();
  });

  it("explains an empty region-add control: every flat proxy is already in a network", () => {
    render(
      <NetworkManager
        proxyServerId="px-na" proxyHostname="na.example" networkId="net-1"
        regions={[{ proxyId: "px-na", hostname: "na.example", nodeLabel: "na-1", backends: [], current: true }]}
        candidateProxies={[]} hasFlatProxy={true} hasFreeFlatProxy={false}
        candidateServers={[]} sameNodeHint={false} />,
    );
    expect(screen.getByText(/already in a network/i)).toBeTruthy();
  });

  it("explains an empty region-add control: this network already has a proxy on every eligible node", () => {
    render(
      <NetworkManager
        proxyServerId="px-na" proxyHostname="na.example" networkId="net-1"
        regions={[{ proxyId: "px-na", hostname: "na.example", nodeLabel: "na-1", backends: [], current: true }]}
        candidateProxies={[]} hasFlatProxy={true} hasFreeFlatProxy={true}
        candidateServers={[]} sameNodeHint={false} />,
    );
    expect(screen.getByText(/already has a proxy in this network/i)).toBeTruthy();
  });

  // Final review #4, 2026-08-16: "Delete network" used to fire on a bare
  // click. Deleting detaches EVERY region's proxy and EVERY backend at
  // once, releasing their ports (so every proxy's velocity.toml wiring goes
  // stale) — the radius is the whole network, not one server.
  const TWO_REGIONS_WITH_BACKENDS = [
    {
      proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", current: true,
      backends: [
        { id: "b1", hostname: "b1.example", state: "running", private_: true, networkPort: 32300 },
        { id: "b2", hostname: "b2.example", state: "running", private_: true, networkPort: 32301 },
      ],
    },
    {
      proxyId: "px-na", hostname: "na.example", nodeLabel: "na-1", current: false,
      backends: [{ id: "b3", hostname: "b3.example", state: "sleeping", private_: false, networkPort: 32300 }],
    },
  ];

  beforeEach(() => {
    deleteNetworkAction.mockClear();
  });

  it("Delete network opens a confirm dialog with REAL region/backend counts, not a bare click", async () => {
    render(
      withConfirm(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={TWO_REGIONS_WITH_BACKENDS} candidateServers={[]} sameNodeHint={false} />,
      ),
    );
    fireEvent.click(screen.getByRole("button", { name: /^Delete network$/i }));
    await waitFor(() => expect(screen.getByText(/permanently delete this network/i)).toBeInTheDocument());
    // 2 regions, 3 backends total (2 + 1) — computed from the regions prop,
    // not a fixed string, so a different fixture would show different numbers.
    expect(screen.getByText(/2 regions.*their proxies.*will be detached/i)).toBeInTheDocument();
    expect(screen.getByText(/3 backends will be detached/i)).toBeInTheDocument();
    // Nothing has actually run yet — the dialog is a gate, not a toast.
    expect(deleteNetworkAction).not.toHaveBeenCalled();
  });

  it("Delete network singularizes a one-region, one-backend network correctly", async () => {
    render(
      withConfirm(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={[{ proxyId: "px-eu", hostname: "eu.example", nodeLabel: "eu-1", current: true, backends: [{ id: "b1", hostname: "b1.example", state: "running", private_: true, networkPort: 32300 }] }]}
          candidateServers={[]} sameNodeHint={false} />,
      ),
    );
    fireEvent.click(screen.getByRole("button", { name: /^Delete network$/i }));
    await waitFor(() => expect(screen.getByText(/1 region.*its proxy.*will be detached/i)).toBeInTheDocument());
    expect(screen.getByText(/1 backend will be detached/i)).toBeInTheDocument();
  });

  it("Delete network only deletes after typing the exact proxy hostname to confirm", async () => {
    render(
      withConfirm(
        <NetworkManager proxyServerId="px-eu" proxyHostname="eu.example" networkId="net-1"
          regions={TWO_REGIONS_WITH_BACKENDS} candidateServers={[]} sameNodeHint={false} />,
      ),
    );
    fireEvent.click(screen.getByRole("button", { name: /^Delete network$/i }));
    await waitFor(() => expect(screen.getByPlaceholderText("eu.example")).toBeInTheDocument());

    // Two buttons now read "Delete network" — the original trigger (still in
    // the DOM behind the backdrop) and the modal's own confirm button.
    const confirmBtn = screen.getAllByRole("button", { name: /^Delete network$/i })[1] as HTMLButtonElement;
    expect(confirmBtn.disabled).toBe(true);

    fireEvent.change(screen.getByPlaceholderText("eu.example"), { target: { value: "eu.example" } });
    expect(confirmBtn.disabled).toBe(false);

    fireEvent.click(confirmBtn);
    await waitFor(() => expect(deleteNetworkAction).toHaveBeenCalledWith("net-1"));
  });
});

describe("NetworkBadge", () => {
  it("private member: states join is via the proxy", () => {
    render(<NetworkBadge private_={true} proxyHostname="px.truetick.gg" />);
    expect(screen.getByText(/private/)).toBeTruthy();
    expect(screen.getByText(/join via px\.truetick\.gg/)).toBeTruthy();
  });

  it("public member: no private claim", () => {
    render(<NetworkBadge private_={false} />);
    expect(screen.getByText(/In a network · public/)).toBeTruthy();
  });
});
