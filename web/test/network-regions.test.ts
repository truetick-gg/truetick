import { describe, it, expect } from "vitest";
import type { Network, Server } from "@/lib/api";
import { buildNetworkRegions } from "@/lib/networkRegions";

// buildNetworkRegions is the region model the server page hands NetworkManager:
// one entry per proxy in the network (Network.proxyServerIds), each carrying
// only the backends that live on THAT proxy's own node. It used to be an inline
// map inside app/dashboard/servers/[id]/page.tsx with no test at all — and both
// defects below shipped inside it.

const net: Network = {
  id: "net-1",
  proxyServerId: "px-eu",
  region: "eu-1",
  createdAt: "2026-08-17T08:00:00Z",
  proxyServerIds: ["px-eu", "px-na"],
  authMode: "premium",
  configChangedAt: "2026-08-17T12:00:00Z",
};

function srv(p: Partial<Server> & { id: string }): Server {
  return {
    hostname: `${p.id}.example`, container: "", addr: "", state: "running",
    wakeOnJoin: true, bedrockCrossplay: false,
    moving: false, canMoveToNodeWithRoom: false, moveSizeMb: 0,
    nextRenameAt: "", previousNames: [], renameHoldUntil: "", renameNextIfNow: "",
    renaming: false, renameAvailable: false,
    ...p,
  };
}

const PX_EU = srv({ id: "px-eu", type: "VELOCITY", nodeLabel: "eu-1", lastActiveAt: "2026-08-17T09:00:00Z" });
const PX_NA = srv({ id: "px-na", type: "VELOCITY", nodeLabel: "na-1", lastActiveAt: "2026-08-17T09:30:00Z" });
const B_EU = srv({
  id: "b1", type: "PAPER", nodeLabel: "eu-1", networkId: "net-1", networkProxyId: "px-eu",
  networkPort: 32300, publicJoinDisabled: true, lastActiveAt: "2026-08-17T10:00:00Z",
});

describe("buildNetworkRegions", () => {
  it("scopes each region's backends to that region's own proxy", () => {
    const regions = buildNetworkRegions(net, [PX_EU, PX_NA, B_EU], "px-eu");
    expect(regions.map((r) => r.proxyId)).toEqual(["px-eu", "px-na"]);
    expect(regions[0].backends.map((b) => b.id)).toEqual(["b1"]);
    expect(regions[1].backends).toEqual([]);
    expect(regions[0].current).toBe(true);
    expect(regions[1].current).toBe(false);
  });

  // Final branch review, C3: SetNetworkAuthMode moves config_changed_at, so
  // every region goes stale and the panel asks for a proxy restart — while the
  // backends, which need the very same restart for PaperMC's matching rule to
  // hold, carried no timestamp at all. AttachedBackend didn't even have the
  // field, so the panel could not have told the owner. The proxy's own
  // lastActiveAt was already being read three lines away.
  it("carries each backend's own last-start time, not just the proxy's", () => {
    const regions = buildNetworkRegions(net, [PX_EU, PX_NA, B_EU], "px-eu");
    expect(regions[0].lastActiveAt).toBe("2026-08-17T09:00:00Z");
    expect(regions[0].backends[0].lastActiveAt).toBe("2026-08-17T10:00:00Z");
  });

  // Final branch review, I7: listServers fails soft to [], so a failed fetch
  // used to render as "Not started yet" + "No backends attached yet" for every
  // region — statements about the PAST of a proxy that may have been running
  // for weeks. Absent data is not evidence of absence: mark the region unknown
  // and let the panel say so.
  it("marks a region whose proxy isn't in the server list as unavailable, claiming nothing about it", () => {
    const regions = buildNetworkRegions(net, [], "px-eu");
    expect(regions.map((r) => r.unavailable)).toEqual([true, true]);
    // Nothing about this region's past is asserted — no invented start time,
    // no state, and its empty backends list must not be read as "none".
    expect(regions[0].lastActiveAt).toBeUndefined();
    expect(regions[0].state).toBeUndefined();
    expect(regions[0].hostname).toBe("px-eu");
  });

  it("does not mark a region unavailable when its proxy is known", () => {
    const regions = buildNetworkRegions(net, [PX_EU, PX_NA, B_EU], "px-eu");
    expect(regions.every((r) => !r.unavailable)).toBe(true);
    expect(regions[0].hostname).toBe("px-eu.example");
    expect(regions[0].nodeLabel).toBe("eu-1");
  });

  // Live-QA fix wave 2, C1: the panel's one staleness rule (configChangedAt >
  // lastActiveAt) cannot see the case where the network config was changed
  // BEFORE the proxy's first start — which is the ordinary order, because the
  // proxy render splices into the velocity.toml the image downloads and never
  // creates one (design spec §3.3b), so the wiring lands on the SECOND start.
  // bakedAt is the existing signal that answers it: query.sql's SetServerState
  // stamps baked_at and last_active_at from the same now() on the FIRST running
  // transition and only moves last_active_at afterwards, so equal timestamps
  // mean "started exactly once". It was already on the wire and already parsed
  // by lib/api — it just never reached the region model.
  it("carries the proxy's bakedAt, the signal for a proxy that has only ever started once", () => {
    const pxOnce = srv({
      id: "px-eu", type: "VELOCITY", nodeLabel: "eu-1",
      lastActiveAt: "2026-08-17T09:00:00Z", bakedAt: "2026-08-17T09:00:00Z",
    });
    const regions = buildNetworkRegions(net, [pxOnce, PX_NA, B_EU], "px-eu");
    expect(regions[0].bakedAt).toBe("2026-08-17T09:00:00Z");
  });
});
