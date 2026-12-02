import type { Network, Server } from "@/lib/api";
import type { NetworkRegion } from "@/components/dashboard/NetworkManager";
import { isProxyType } from "@/lib/minecraft";

// buildNetworkRegions turns a network + this account's server list into the
// per-region model the Network tab renders: one entry per proxy the network has
// (Network.proxyServerIds — at most one per node), each carrying only the
// backends that live on THAT proxy's own node. A backend is only ever reachable
// through the proxy on its own node (multi-region networks spec §4), so a
// region's backend list must be node-scoped, not network-wide. The grouping key
// is Server.networkProxyId — the id the backend itself resolved and stamped —
// never nodeLabel, which is a display string with no uniqueness guarantee.
//
// It lives here, not inline in the server page, because both honesty rules
// below are rules about DATA and were untestable while it was an anonymous
// `.map()` inside an async server component:
//
//   - a backend carries its OWN lastActiveAt, so the panel can flag a backend
//     that hasn't restarted since the network's config changed. The auth mode
//     is one value the proxy and every backend must agree on (design spec §5,
//     PaperMC's own rule), so a change that only reaches the proxy is exactly
//     the silent desync this arc exists to remove.
//   - a proxy carries its OWN bakedAt as well as lastActiveAt. The wiring
//     lands on a proxy's SECOND start, and the panel's only staleness rule
//     (config changed after the last start) is blind to that: in the order the
//     panel itself offers, the config changed BEFORE the first start. See the
//     bakedAt comment below.
//   - a proxy the server list doesn't contain is UNKNOWN, not new. listServers
//     fails soft to [], and "px missing" then meant "Not started yet" and "No
//     backends attached yet" for a proxy that may have been up for weeks —
//     claims about the past made from a failed fetch.
export function buildNetworkRegions(
  network: Network,
  servers: Server[],
  currentServerId: string,
): NetworkRegion[] {
  return network.proxyServerIds.map((pid) => {
    const px = servers.find((sv) => sv.id === pid);
    if (!px) {
      // Everything except the id is unknown here — including the backend list,
      // which is derived from the same list that didn't have the proxy in it.
      // Leave every derived field empty AND say why with `unavailable`, so the
      // panel renders "couldn't load" instead of an empty-state claim.
      return {
        proxyId: pid,
        hostname: pid,
        nodeLabel: "",
        backends: [],
        current: pid === currentServerId,
        unavailable: true,
      };
    }
    return {
      proxyId: pid,
      hostname: px.hostname,
      nodeLabel: px.nodeLabel ?? px.region ?? "",
      backends: servers
        .filter((sv) => sv.networkId === network.id && !isProxyType(sv.type) && sv.networkProxyId === pid)
        .map((sv) => ({
          id: sv.id,
          hostname: sv.hostname,
          state: sv.state,
          private_: !!sv.publicJoinDisabled,
          networkPort: sv.networkPort ?? 0,
          lastActiveAt: sv.lastActiveAt,
        })),
      current: pid === currentServerId,
      lastActiveAt: px.lastActiveAt,
      // bakedAt rides along for one reason: compared against lastActiveAt it
      // says whether this proxy has EVER started more than once, and the proxy
      // render only reaches the file on its second start (design spec §3.3b —
      // it splices into the velocity.toml the image downloads and never
      // creates one). Both stamps come from the same now() in the same UPDATE
      // on the first running transition (internal/store/query.sql's
      // SetServerState), so equal means "started exactly once". Nothing else
      // reads it here; the panel owns the comparison.
      bakedAt: px.bakedAt,
      state: px.state,
      startError: px.startError,
      startErrorSummary: px.startErrorSummary,
      startErrorSuggestion: px.startErrorSuggestion,
    };
  });
}
