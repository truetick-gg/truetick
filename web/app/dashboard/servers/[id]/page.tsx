import { requireSession } from "@/lib/session";
import { callerOf, type CallerCtx } from "@/lib/caller";
import { getServer, getServerMetrics, listBackups, getServerCapacity, startSlotFree, listServerMods, getWallet, adminListServers, getMinecraftVersions, getFreeUsage, getServerGuildBinding, getAccountLimits, getServerBuild, listNetworks, listServers, listAttachableProxies, listServerWorlds, listServerDiagnostics, listServerDomains, listServerMoveRegions, lookupServerName, ApiError, type Capacity, type ServerMetrics, type ServerBuild, type Network, type Server, type ServerWorldList, type Wallet, type Diagnostic, type ServerDomainList, type ServerMoveRegions } from "@/lib/api";
import { isProxyType } from "@/lib/minecraft";
import { buildNetworkRegions } from "@/lib/networkRegions";
import { deriveMoveOffer } from "@/lib/moveOffer";
import { ownerScopedFetch, showsNetworkTab, shouldFetchFreeUsage } from "@/lib/limitedMemberView";
import { TickHistoryPanel } from "@/components/server/TickHistoryPanel";
import { DiagnosticsPanel } from "@/components/server/DiagnosticsPanel";
import { AssistantPanel } from "@/components/server/AssistantPanel";
import { NetworkManager, type NetworkRegion, type CandidateServer, type CandidateProxy } from "@/components/dashboard/NetworkManager";
import { NetworkBadge } from "@/components/dashboard/NetworkBadge";
import { CANONICAL_HOST } from "@/lib/public-origin";
import { planTileInfo } from "@/lib/plan";
import { modKindFor } from "@/lib/modKind";
import { Dashboard } from "@/components/Dashboard";
import { ServerControls } from "@/components/ServerControls";
import { DeleteButton } from "@/components/DeleteButton";
import { PlanSwitch } from "@/components/PlanSwitch";
import { Console } from "@/components/Console";
import { FileBrowser } from "@/components/FileBrowser";
import { Backups } from "@/components/Backups";
import { ServerSettings } from "@/components/server/ServerSettings";
import { LivePoller } from "@/components/LivePoller";
import { InstallStatus } from "@/components/InstallStatus";
import { QuotaStatus } from "@/components/QuotaStatus";
import { StartFailure } from "@/components/StartFailure";
import { HibernatedHero } from "@/components/HibernatedHero";
import { StartProgressWrapper } from "@/components/StartProgressWrapper";
import { ModsManager } from "@/components/ModsManager";
import { PlayerManager } from "@/components/server/PlayerManager";
import { Schedules } from "@/components/server/Schedules";
import { Databases } from "@/components/server/Databases";
import { Worlds } from "@/components/server/Worlds";
import { AuditLog } from "@/components/server/AuditLog";
import { DiscordCommunity } from "@/components/DiscordCommunity";
import { DISCORD_BOT_INVITE } from "@/lib/links";
import { ServerSections, type ServerSection } from "@/components/server/ServerSections";
import { ServerBar } from "@/components/server/ServerBar";
import { ServerSpecLine } from "@/components/server/ServerSpecLine";
import { getServerForView } from "@/lib/serverViewCache";
import { StaleNotice } from "@/components/server/StaleNotice";
import {
  IconServer, IconUsers, IconSliders, IconArchive, IconBox, IconCoin,
  IconCommand, IconFolder, IconClock, IconReload, IconPause, IconZap,
} from "@/components/icons";
import { notFound, redirect } from "next/navigation";
import Link from "next/link";
import { accountFunded } from "@/lib/pricing";

// Server types whose plugin/mod folder accepts an uploaded jar — the same list
// as provision.ModUploadDir; anything else is refused with a 400, so the
// panel must not offer the button (Pumpkin: always failed).
const JAR_UPLOAD_TYPES = new Set(["PAPER", "PURPUR", "VELOCITY", "FABRIC", "FORGE", "NEOFORGE"]);

export default async function ServerDetail({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const session = await requireSession();
  const { id } = await params;
  const isOwner = session.memberRole === "owner";
  // ADR-0077: a "limited" member is scoped to specific servers. GetWallet/
  // GetAccountLimits/ListNetworks are owner- or member-gated and refuse this
  // role every time — see web/lib/limitedMemberView.ts for why the fetches
  // below are skipped rather than fired and caught.
  const isLimited = session.memberRole === "limited";
  // a deleted/unknown id must 404, not crash into the error boundary.
  let s: Awaited<ReturnType<typeof getServer>> | undefined;
  // Last good read on a transient control-plane failure (≤ 60 s, same caller) so
  // a background LivePoller tick can't swap the page for error.tsx and unmount
  // unsaved work — lib/serverViewCache.ts. Only this read: the admin fallback
  // below and every action stay on the uncached getServer.
  let staleSince: number | undefined;
  try {
    ({ server: s, staleSince } = await getServerForView(id, callerOf(session)));
  } catch (e) {
    if (e instanceof ApiError && e.status === 404 && session.role === "admin") {
      const owner = (await adminListServers(callerOf(session))).find((r) => r.server.id === id)?.server.accountId;
      if (owner) {
        // Admin fallback: the ACCOUNT must stay the customer's (owner), the
        // USER is the admin who is acting — never callerOf(session) here.
        try { s = await getServer(id, { account: owner, userId: session.userId }); } catch (e2) {
          if (e2 instanceof ApiError && e2.status === 404) notFound();
          throw e2;
        }
      } else notFound();
    } else if (e instanceof ApiError && e.status === 404) {
      // A renamed server's old URL (ADR-0083): the API names the new id ONLY
      // to a caller who can see that server, so an outsider still gets a 404.
      // redirect() throws NEXT_REDIRECT — it must stay OUTSIDE the lookup's
      // own try/catch or that catch would swallow it.
      let to = "";
      try {
        to = (await lookupServerName(id, callerOf(session))).redirectId;
      } catch {
        to = "";
      }
      if (to && to !== id) redirect(`/dashboard/servers/${to}`);
      notFound();
    } else throw e;
  }
  if (!s) notFound();
  // Ownership: admins may view any server; non-owner non-admin is 404'd above.
  if (s.accountId !== session.accountId && session.role !== "admin") notFound();
  // Single predicate for both mods fetch and ModsManager render.
  const showMods = s.type !== "VANILLA" && s.state !== "installing";
  // Same account-must-stay-the-customer's rule as the admin fallback above:
  // this is the SERVER OWNER's account (matches the API's x-account-id
  // check for every server-scoped op below), with the ACTING session's
  // userId — not callerOf(session), which would be wrong for an admin.
  const owner: CallerCtx = { account: s.accountId ?? "", userId: session.userId };
  // Dashboard (and therefore the tick-history chart) only ever renders below
  // when running/installing. `running` and `installing` are declared HERE, not
  // beside their other uses further down, so that wantsTickHistory is literally
  // the same expression the render gate uses rather than a hand-copied
  // restatement of it — which is what it was until the final review, comment
  // claiming reuse and all. Gating the fetch on it means a sleeping server's
  // page never downloads up to 1440 rows (~170 KB) it has nowhere to show
  // (review round 2's "cheap fix").
  const running = s.state === "running";
  const installing = s.state === "installing" || s.state === "install_failed";
  const wantsTickHistory = running || installing;
  const [metrics, backups, mods, cap, wallet, mcv, freeUsage, guildBinding, limits, build, worlds, diagnostics, domainList, moveRegions] = await Promise.all([
    getServerMetrics(id, owner).catch((): ServerMetrics | undefined => undefined),
    listBackups(s.id, owner).catch(() => []),
    showMods ? listServerMods(s.id, owner).catch(() => []) : Promise.resolve([]),
    // Capacity of THIS server's node — not getCapacity(), which is always the
    // control node and refused a remote server on a full na-1 while its own
    // node had room (2026-08-12). Fail-soft to null: an unknown capacity is not
    // evidence of a full node, so the Start button stays live and the API gives
    // the honest refusal if the node really is full.
    getServerCapacity(id, owner).catch((): Capacity | null => null),
    // Owner-only RPC (backend requireMemberOf(..., "owner")) — a member's
    // fetch now correctly 403s instead of the old fail-open bypass. null,
    // never an invented balanceMicros: 0, which would read as "empty wallet"
    // and gate Start / print "$0.00" for an account that may be fully funded.
    // A "limited" caller is refused unconditionally, so the fetch is skipped
    // outright (ownerScopedFetch, web/lib/limitedMemberView.ts) rather than
    // fired and caught — same resulting null, no wasted round trip.
    ownerScopedFetch(session.memberRole, () => getWallet(owner).catch((): Wallet | null => null)),
    // Live version list for the Settings tab — static fallback on failure.
    getMinecraftVersions().catch(() => ({ versions: [] as string[], latest: "" })),
    // Free-tier usage, only meaningful for free-plan servers — fail-soft
    // (null) on error, never claim exhaustion from a failed fetch.
    // Member-gated (requireMemberOf(..., "member")) — a "limited" caller is
    // refused every time (review round 2, Important #1), so combine the
    // plan gate with the role gate (shouldFetchFreeUsage) and skip outright
    // rather than fire a request certain to be rejected, same as getWallet/
    // getAccountLimits above.
    shouldFetchFreeUsage(s.plan, session.memberRole) ? getFreeUsage(owner).catch(() => null) : Promise.resolve(null),
    // Discord community bot (bot B) binding — honest empty state (unbound) on
    // fetch failure rather than a crash, same fail-soft convention as above.
    getServerGuildBinding(owner, s.id).catch(() => ({ bound: false })),
    // Account RAM ceiling for the Resources resize pane — same account id as
    // getServer's owner. null (not an invented 16384) on any failure — the
    // real ceiling is unknown, so the resize picker falls back to offering
    // only sizes at-or-below the CURRENT ram (see maxRamMb prop below),
    // never a fabricated ceiling number. Member-gated — skipped outright for
    // a "limited" caller, same as getWallet above.
    ownerScopedFetch(session.memberRole, () => getAccountLimits(owner).catch((): { maxRamMb: number; maxServers: number } | null => null)),
    // Installed jar build (Task 5) — fail-soft to "nothing known" on fetch
    // failure, same honesty convention as every other tile above: no data
    // means no claim, never a guessed build number.
    getServerBuild(id, owner).catch((): ServerBuild | undefined => undefined),
    // List of worlds with each world's REAL hardcore flag. Один вызов на
    // страницу кормит и вкладку Worlds, и строку правды под тумблером
    // Hardcore. Fail-soft к null: не прочитали мир — ничего о нём не
    // утверждаем (той же честности, что и tiles выше).
    listServerWorlds(id, owner).catch((): ServerWorldList | null => null),
    // Lag-diagnostics list (Task 9-12) — same gate as tick history
    // (wantsTickHistory), the render site DiagnosticsPanel shares with it: a
    // server that can't tick has nothing here either. Fail-soft to an empty
    // list, never a guessed count — DiagnosticsPanel's own honest empty
    // state ("No diagnostics yet") already covers the difference between
    // "we haven't measured" and "we tried and got nothing".
    wantsTickHistory ? listServerDiagnostics(id, owner).catch((): Diagnostic[] => []) : Promise.resolve([] as Diagnostic[]),
    // Custom domains (2026-09-08-custom-domains) — ownership-only RPC (no
    // plan/role gate on the read, internal/api/domains.go), so a "limited"
    // member scoped to this server can see it too, same as the other reads
    // above. Fail-soft to an empty list + empty setup on failure — never a
    // fabricated CNAME/A target (rule #6): CustomDomains itself renders the
    // honest "setup details aren't available" line when setup is empty.
    listServerDomains(id, owner).catch((): ServerDomainList => ({ domains: [], setup: { cnameTarget: "", aRecordIp: "" } })),
    // Region control (ADR-0079, task 11; moved into Settings → Region after
    // the owner rejected its page-body placement above the metrics strip) —
    // fetched only on THIS page, never the server list, per its own comment
    // on the RPC (a live remote CapacityForNode call per candidate region,
    // deliberately excluded from the toPB path every list view shares).
    // Fail-soft to an empty region list on failure: an unreachable read is
    // not a claim that no other region exists, it's just nothing to offer —
    // ServerSettings hides the Region tab entirely when the list is empty,
    // same as it would for a non-owner (see below).
    //
    // OWNER only, fetch and render alike (whole-branch review, Important #1).
    // ListServerMoveRegions gates on ownServer alone, so it answers a
    // "limited" or plain "member" caller quite happily — but
    // ChangeServerRegion requires rank `owner`, so every button that list
    // produced for them would refuse on click. That's the reason to skip it,
    // not the RPC's cost: a control that renders enabled and refuses on every
    // press a non-owner makes is the same class of lie a stale "eligible" row
    // would be (moveRegionVerdicts' doc comment, internal/api/regionmove.go —
    // that RPC now memoises each verdict for a TTL rather than measuring live
    // on every 4 s poll). Skipped outright rather than fired and discarded,
    // exactly like getWallet/getAccountLimits above.
    isOwner
      ? listServerMoveRegions(id, owner).catch((): ServerMoveRegions => ({ regions: [], moveSizeMb: 0 }))
      : Promise.resolve<ServerMoveRegions>({ regions: [], moveSizeMb: 0 }),
  ]);
  const activeWorld = worlds?.worlds.find((w) => w.active) ?? null;
  const worldHardcore = activeWorld ? activeWorld.hardcore : null;
  // Markers for TickChart (Task 12) — auto snapshots only: a manual one was
  // the owner's own click a second ago, already visible in the diagnostics
  // card's list with no need for a second pointer on the tick chart. Domain
  // filtering (does this snapshot's time actually land on a bucket the
  // chart drew) happens in TickChart itself, not here — this is just every
  // auto snapshot we have, same as tick-history/route.ts hands the chart
  // every bucket and lets the chart decide what it can draw.
  const autoDiagnosticMarkers = diagnostics
    .filter((d) => d.kind === "auto")
    .map((d) => ({ id: d.id, createdAtMs: Date.parse(d.createdAt) }));
  // Network data — only fetched when it's actually needed (this server is a
  // proxy, or a member of a network), so a normal server pays no extra calls.
  // Fail-soft to "no network" on error, never a fabricated membership.
  const isProxy = isProxyType(s.type);
  const needsNetworkData = isProxy || !!s.networkId;
  // ListNetworks is member-gated (requireMemberOf(..., "member")) — a
  // "limited" caller is refused every time, so skip firing it (same
  // ownerScopedFetch reasoning as getWallet/getAccountLimits above; result is
  // the same empty list its own .catch would produce). listServers stays
  // unconditional: it is ACL-scoped for this role rather than refused
  // outright, and NetworkBadge below still needs accountServers to resolve
  // memberProxyHostname on a backend server this caller can see.
  const [networks, accountServers] = needsNetworkData
    ? await Promise.all([
        isLimited ? Promise.resolve([] as Network[]) : listNetworks(owner).catch((): Network[] => []),
        listServers(owner).catch((): Server[] => []),
      ])
    : [[] as Network[], [] as Server[]];
  // Multi-region networks (2026-08-15 spec, task 12): a network's true anchor
  // is MEMBERSHIP (servers.network_id, set on a proxy the same way it's set
  // on a backend — AddProxyToNetwork), not the legacy single-proxy field
  // (Network.proxyServerId/region — deprecated on the backend, dropped in the
  // contract release; never read here). This one lookup finds the network
  // whether `s` is a proxy or a backend member.
  const network = s.networkId ? networks.find((n) => n.id === s.networkId) ?? null : null;
  // regions: one entry per proxy this network has (Network.proxyServerIds —
  // at most one per node), each carrying only the backends that live on THAT
  // proxy's own node. A backend is only ever reachable through the proxy on
  // its own node (spec §4), so a region's backend list must be node-scoped,
  // not network-wide. This is the panel's first honest view of the WHOLE
  // network — before this task it only ever showed the single proxy anchor's
  // own region.
  // regions/candidateProxies/memberProxyHostname used to group by nodeLabel
  // (final review, Important #1): node_label is a human-readable DISPLAY
  // string with no uniqueness guarantee — the API backfills a regional
  // default when a node's own label is empty, and the fleet runs 2-3 nodes
  // per region, so two nodes can legitimately share one. Grouping wiring
  // instructions by it could silently print a foreign node's backend (and
  // its node-local port) into THIS proxy's [servers] config. The backend now
  // resolves and stamps the real key itself (Server.networkProxyId, via
  // NetworkProxyForNode) — every grouping/membership decision below reads
  // that field, never nodeLabel/region.
  // lastActiveAt/state/startError(+Summary/Suggestion) (task 8, design spec
  // §4.2a): the SAME fields StartFailure already reads for the CURRENT
  // server, sourced from `px` (accountServers' own copy of that same proxy)
  // so NetworkManager can derive "unapplied changes"/"last start failed" for
  // EVERY region, not just the one being viewed. Each backend now carries its
  // own copy of that timestamp for the same reason (final review C3). No new
  // fetch — listServers already returns them via the shared toServer mapping.
  //
  // The mapping itself lives in lib/networkRegions so it can be tested: as an
  // inline .map() here it silently turned listServers' fail-soft [] into "Not
  // started yet" for every region, and nothing could catch that (final review
  // I7). buildNetworkRegions marks a proxy it can't find `unavailable`
  // instead.
  const regions: NetworkRegion[] = isProxy && network
    ? buildNetworkRegions(network, accountServers, s.id)
    : [];
  // Candidate backends: this owner's game servers, same node as the proxy, not
  // already in a network. The backend enforces same-node itself; the UI just
  // never offers an ineligible server.
  const candidateServers: CandidateServer[] = isProxy
    ? accountServers
        .filter((sv) => sv.id !== s.id && !isProxyType(sv.type) && !sv.networkId && (sv.nodeLabel ?? sv.region) === (s.nodeLabel ?? s.region))
        .map((sv) => ({ id: sv.id, hostname: sv.hostname }))
    : [];
  // sameNodeHint: an empty candidate list is specifically because none share the
  // proxy's node (vs. the owner simply having no other free servers).
  const otherFreeServers = accountServers.filter((sv) => sv.id !== s.id && !isProxyType(sv.type) && !sv.networkId);
  // Candidate PROXIES (task 16, replaced by the final review's
  // ListAttachableProxies RPC): the panel no longer derives "which of my
  // proxies could join this network" itself — that computation used to
  // compare nodeLabel across servers (the same unsafe grouping regions/
  // memberProxyHostname used) to decide whether a node already had a
  // member. The backend now computes eligibility with the exact rule
  // AttachProxy itself enforces (proxyEligibleForNetwork), so a candidate
  // this call returns is one AttachProxy will accept. hasFlatProxy/
  // hasFreeFlatProxy stay a LOCAL computation — they read only this
  // account's own server plan/networkId fields, no cross-server topology
  // comparison — and back NetworkManager's honest empty-list reason when
  // the select would otherwise be silently empty (same class as the
  // same-node backend-attach hint above).
  const ownedProxies = isProxy ? accountServers.filter((sv) => sv.id !== s.id && isProxyType(sv.type)) : [];
  const flatProxies = ownedProxies.filter((sv) => sv.plan === "flat");
  const freeFlatProxies = flatProxies.filter((sv) => !sv.networkId);
  const candidateProxies: CandidateProxy[] = isProxy && network
    ? await listAttachableProxies(owner, network.id).catch((): CandidateProxy[] => [])
    : [];
  const hasFlatProxy = flatProxies.length > 0;
  const hasFreeFlatProxy = freeFlatProxies.length > 0;
  // memberProxyHostname (NetworkBadge, backend pages only): the proxy that
  // actually routes THIS backend is the one on its own node — a multi-region
  // network can have several proxies, and only one of them is reachable from
  // this backend (spec §4: node-local edge port). s.networkProxyId already
  // IS that resolved id (toPB/NetworkProxyForNode) — no cross-server
  // comparison needed here at all.
  const memberProxyHostname = network && s.networkProxyId
    ? accountServers.find((sv) => sv.id === s.networkProxyId)?.hostname
    : undefined;

  // Start's capacity gate. `cap` is this server's OWN node (GetServerCapacity),
  // never the region — but the fits() math inside startSlotFree is the coarse
  // combined-core check, while the node admits on the paid/free split that is
  // not on the wire at all. So the control plane's own measured answer
  // (s.canMoveToNodeWithRoom, produced by running the real admission math
  // against this server's node) outranks it, and an unreadable capacity stays
  // permissive. See web/lib/capacity.ts (whole-branch review, CRITICAL 1b:
  // Start used to stay enabled with an empty startHint while the paragraph
  // beside it said the machine was full).
  const slotFree = startSlotFree({ cap, ramMb: s.ramMb ?? 0, canMoveToNodeWithRoom: s.canMoveToNodeWithRoom });
  // wallet is null when the balance couldn't be read (member: GetWallet is
  // owner-only; or a transient failure). Unknown is NOT a claim of "empty" —
  // assume funded so an unfunded account's owner-only real refusal (the
  // backend's own honest 400 at Start time) is what the caller sees, not a
  // client-fabricated block. Mirrors slotFree's fail-soft-to-permissive
  // convention above (unknown capacity != full node).
  // A comped account (100 % discount) is funded at any balance — store.AccountFunded.
  const discountBps = limits && "discountBps" in limits ? limits.discountBps : 0;
  const funded = accountFunded(wallet ? wallet.balanceMicros : null, discountBps);
  const canStart = s.state === "running" ? true : slotFree && funded && !s.quotaExceeded;
  // Disabled-Start reason: disk quota first, then capacity, else balance.
  const startHint = s.quotaExceeded
    ? "Over disk quota — free space first."
    : !slotFree
    ? "At capacity — we don't oversell. Try again shortly."
    : "Top up to start — your wallet is empty.";
  // The offer is the API's live answer (server.canMoveToNodeWithRoom), never
  // re-derived here — but it is GATED on the same quota/balance conditions
  // startHint above already uses to decide it's on the capacity branch:
  // canMoveToNodeWithRoom never looks at quota or the wallet, so on its own
  // it can be true while Start is actually blocked by one of those instead —
  // showing the offer would bury the real reason behind a move that does not
  // fix it (task 6 fix round 1). See deriveMoveOffer for the full rationale.
  const moveOffer = deriveMoveOffer({
    canMoveToNodeWithRoom: s.canMoveToNodeWithRoom,
    moveSizeMb: s.moveSizeMb,
    quotaExceeded: !!s.quotaExceeded,
    funded,
  });
  // `installing` and `running` are declared above, next to wantsTickHistory.
  // Display name: first label segment for a cleaner h1.
  const displayName = s.hostname.split(".")[0];
  // Real live player count for honest Stop/Restart dialog body.
  const playerCount = metrics?.live ? metrics.players : undefined;

  const transitional = s.state === "starting" || s.state === "stopping";
  const plan = s.plan ?? "metered";
  const planTile = planTileInfo(plan);
  // Free-tier grant exhaustion for the hibernated hero: only ever true from a
  // REAL fetched usage figure (freeUsage is null on fetch failure — fail-soft,
  // never claim exhaustion without proof, rule #6).
  const freeExhausted = plan === "free" && freeUsage != null && freeUsage.usedSeconds >= freeUsage.grantSeconds;

  // Bedrock crossplay — the API's own flag (servers.bedrock_crossplay). It used
  // to be derived here from two modrinth mod rows, mirroring the backend; that
  // rail is gone (Modrinth has no Paper build of Floodgate), and the bundle now
  // installs from GeyserMC via itzg PLUGINS. bedrockPort is the Bedrock port's
  // host port (what the player actually dials).
  const bedrockPortEntry = (s.ports ?? []).find((p) => p.proto === "udp" && p.containerPort === 19132) ?? null;
  const bedrockEnabled = s.bedrockCrossplay;
  const bedrockPort = bedrockPortEntry ? bedrockPortEntry.hostPort : null;
  const bedrockPendingRestart = bedrockEnabled && running;
  // External backend (2026-07-21 design) — the API's own port field
  // (servers.external_backend_port). externalBackendAddress is the
  // ready-to-paste dial string; empty when off or the node's public IP isn't
  // known yet (honest empty state, never a fabricated address).
  const externalBackendEnabled = (s.externalBackendPort ?? 0) > 0;
  const externalBackendAddress = s.externalBackendAddress ?? "";
  // Honest "X / N" only when the configured max is known; "—" off otherwise.
  const maxPlayers = s.properties?.["max-players"];

  // Disk usage for the info tile — only shown when the quota is known (mirrors
  // the control-plane's diskUsageKnown gate; never fabricate a usage figure).
  const diskKnown = s.diskQuotaEffectiveMb != null;
  const diskUsedGb = s.diskUsageKnown && s.diskUsageMb != null ? Math.round((s.diskUsageMb / 1024) * 10) / 10 : null;
  const diskTotalGb = diskKnown ? Math.round((s.diskQuotaEffectiveMb! / 1024) * 10) / 10 : null;
  const diskPct = diskUsedGb != null && diskTotalGb ? Math.min(100, Math.round((diskUsedGb / diskTotalGb) * 100)) : 0;

  // Grouped sections — reuse every existing pane component 1:1 (full data + actions).
  const sections: ServerSection[] = [
    {
      id: "console", group: "Operate", label: "Console", icon: <IconCommand size={16} />,
      end: running ? <span className="rb-dot" title="live" /> : undefined,
      title: "Console", sub: running ? "live · command autocomplete" : "last run's log · commands when running",
      content: <Console id={s.id} state={s.state} />,
    },
    {
      id: "files", group: "Operate", label: "Files", icon: <IconFolder size={16} />,
      title: "Files", sub: "browser file manager",
      // running + level-name feed the folder-delete dialog: it warns when a live
      // JVM is holding these files open, and it can only know that a folder
      // named "smp" IS the world by reading the server's own level-name.
      content: <FileBrowser id={s.id} running={running} levelName={s.properties?.["level-name"]} />,
    },
    {
      id: "worlds", group: "Operate", label: "Worlds", icon: <IconServer size={16} />,
      // installedMods only when the page really fetched them: `mods` is an empty
      // array when showMods is false, and an empty array reads as "nothing
      // installed" — the exact wrong answer for that tab's quick-installs.
      content: <Worlds id={s.id} serverType={s.type ?? "PAPER"} version={s.version} initialWorlds={worlds ?? undefined} installedMods={showMods ? mods : undefined} />,
    },
    {
      id: "players", group: "Operate", label: "Players", icon: <IconUsers size={16} />,
      content: <PlayerManager id={s.id} running={running} />,
    },
    // modKindFor is the single TS-side source for the "PAPER/PURPUR say
    // Plugins, every other loader says Mods" split — it, in turn, mirrors Go's
    // internal/diag.TabName (crash-suggestion wording) and
    // internal/catalog.InstallKind (mod-verdict alert copy). See its own doc
    // for why a third inline copy here is exactly the bug class that has
    // shipped four times across this feature.
    ...(showMods ? [{
      id: "mods", group: "Operate", label: modKindFor(s.type).tab,
      icon: <IconBox size={16} />,
      title: modKindFor(s.type).tab,
      sub: "installs apply on the next start",
      content: <ModsManager serverId={s.id} serverType={s.type ?? "PAPER"} version={s.version ?? ""} mods={mods} cfEnabled={process.env.NEXT_PUBLIC_CF_ENABLED === "1"} canUpload={JAR_UPLOAD_TYPES.has(s.type ?? "PAPER") && !s.modpackPlatform} />,
    } as ServerSection] : []),
    {
      id: "backups", group: "Backups & data", label: "Backups", icon: <IconArchive size={16} />,
      end: backups.length ? <span className="rb-count">{backups.length}</span> : undefined,
      title: "Backups", sub: "daily auto-backups · download anytime",
      content: <Backups id={s.id} backups={backups} running={running} canKeep={isOwner} />,
    },
    {
      id: "schedules", group: "Backups & data", label: "Schedules", icon: <IconClock size={16} />,
      content: <Schedules id={s.id} />,
    },
    {
      id: "database", group: "Backups & data", label: "Database", icon: <IconBox size={16} />,
      content: <Databases id={s.id} />,
    },
    // showsNetworkTab (web/lib/limitedMemberView.ts): for a "limited" viewer
    // `network` below is always null — not because this proxy has no
    // network, but because ListNetworks was refused/skipped for this role —
    // so NetworkManager's "create a network" prompt would be a false claim,
    // not just an empty section. Don't offer the tab at all for this role.
    ...(showsNetworkTab(isProxy, session.memberRole) ? [{
      id: "network", group: "Configure", label: "Network", icon: <IconServer size={16} />,
      title: "Network", sub: "route players across your backend servers",
      content: (
        <NetworkManager
          proxyServerId={s.id}
          proxyHostname={s.hostname}
          networkId={network?.id ?? null}
          regions={regions}
          candidateServers={candidateServers}
          sameNodeHint={candidateServers.length === 0 && otherFreeServers.length > 0}
          candidateProxies={candidateProxies}
          hasFlatProxy={hasFlatProxy}
          hasFreeFlatProxy={hasFreeFlatProxy}
          // "" (not "premium") mirrors configChangedAt's sentinel below: this
          // branch only runs when `network` is non-null (the `!networkId`
          // early return in NetworkManager catches the null case first), so
          // today `network?.authMode` is always a real DB value and the
          // fallback never fires — but a "premium" fallback would silently
          // paint Premium as the network's current mode if that invariant
          // ever broke, instead of rendering neither toggle as active.
          authMode={network?.authMode ?? ""}
          configChangedAt={network?.configChangedAt ?? ""}
        />
      ),
    } as ServerSection] : []),
    {
      id: "settings", group: "Configure", label: "Settings", icon: <IconSliders size={16} />,
      content: (
        <ServerSettings
          id={s.id}
          hostname={s.hostname}
          running={["running", "starting", "stopping"].includes(s.state)}
          state={s.state}
          motd={s.motd ?? ""}
          properties={s.properties ?? {}}
          idleTimeoutMinutes={s.idleTimeoutMinutes ?? 0}
          alertWebhookUrl={s.alertWebhookUrl ?? ""}
          type={s.type ?? "PAPER"}
          version={s.version ?? "LATEST"}
          javaRuntime={s.javaRuntime ?? ""}
          networkId={s.networkId}
          versions={mcv.versions}
          blocked={["running", "starting", "stopping"].includes(s.state)}
          modpackManaged={!!s.modpackPlatform}
          publicSlug={s.publicSlug ?? ""}
          publicStatusEnabled={!!s.publicStatusEnabled}
          publicShowAddress={!!s.publicShowAddress}
          publicBaseUrl={`https://${process.env.NEXT_PUBLIC_SITE_HOST ?? CANONICAL_HOST}`}
          wakeOnJoin={s.wakeOnJoin}
          plan={plan}
          ramMb={s.ramMb ?? 2048}
          maxRamMb={limits?.maxRamMb ?? (s.ramMb ?? 2048)}
          ports={s.ports ?? []}
          sftpEnabled={s.sftpEnabled ?? false}
          domains={domainList.domains}
          domainSetup={domainList.setup}
          bedrockEnabled={bedrockEnabled}
          bedrockPort={bedrockPort}
          bedrockPendingRestart={bedrockPendingRestart}
          externalBackendEnabled={externalBackendEnabled}
          externalBackendAddress={externalBackendAddress}
          worldHardcore={worldHardcore}
          build={build}
          currentRegion={s.region ?? ""}
          regions={moveRegions.regions}
          moveSizeMb={moveRegions.moveSizeMb}
          canRename={s.renameAvailable}
          renaming={s.renaming}
          nextRenameAt={s.nextRenameAt}
          previousNames={s.previousNames}
          renameHoldUntil={s.renameHoldUntil}
          renameNextIfNow={s.renameNextIfNow}
          // fix round 1, I2: the API's cooldown exempts platform admins only
          // (RenameServer's own !admin check, internal/api/rename.go) — same
          // "is this session a platform admin" notion the panel uses
          // everywhere else (session.role === "admin", e.g. the admin
          // fallback above), never re-derived from memberRole/isOwner.
          cooldownApplies={session.role !== "admin"}
          networkPort={s.networkPort}
        />
      ),
    },
    {
      id: "discord", group: "Configure", label: "Discord", icon: <IconZap size={16} />,
      title: "Discord", sub: guildBinding.bound ? "bound: chat bridge, /whitelist, /status" : "not bound",
      content: <DiscordCommunity serverId={s.id} binding={guildBinding} botInvite={DISCORD_BOT_INVITE} />,
    },
    {
      id: "audit", group: "Configure", label: "Audit", icon: <IconReload size={16} />,
      content: <AuditLog id={s.id} />,
    },
  ];

  // The live block that sits above the rail. Extracted to a const so it can be
  // handed to ServerSections as `above`: the sections that are read and typed
  // into rather than watched (Files, Settings, Audit, ...) hide it instead of
  // scrolling past it on every visit (ADR-0072). Hidden, never unmounted.
  const statusBlock = (
    <>
        {/* Status dashboard — never hidden */}
        {/* wantsTickHistory (declared with `running`/`installing` at the top)
            gates the live Dashboard and the tick-health panel below it. The
            panel fetches its own history through its own route handler — this
            predicate no longer gates any fetch on this page. */}
        {wantsTickHistory ? (
          <>
            <Dashboard
              state={s.state} metrics={metrics}
              serverType={s.type} serverVersion={s.version}
              disk={diskKnown ? { usedGb: diskUsedGb, totalGb: diskTotalGb, pct: diskPct } : undefined}
            />
            {/* History is fetched by the panel itself — once on mount, and then on a
                60s clock only for as long as the card is OPEN: this page re-renders
                every 4s under LivePoller, and a day of minute rows does not change 15
                times a minute. Collapsed (the default) the card does not poll at all. */}
            {!isProxy && (
              <TickHistoryPanel
                serverId={id} targetTps={metrics?.targetTps ?? 0}
                serverType={s.type} serverVersion={s.version}
                diagnostics={autoDiagnosticMarkers}
              />
            )}
            {/* Lag-diagnostics card (Task 12) — the surface the whole slice
                exists for: platform block (is it us?) first, then content,
                then owner-applied levers. Same !isProxy gate as tick health
                right above it: a proxy has no world tick and nothing here to
                diagnose. `initial` is this page's own server-fetched list, so
                the card renders real data on first paint with no client
                round-trip; it stays collapsed and does not poll until opened. */}
            {!isProxy && (
              <DiagnosticsPanel
                serverId={id} serverType={s.type} serverVersion={s.version}
                initial={diagnostics}
              />
            )}
          </>
        ) : s.state === "hibernated" ? (
          /* Rendered bare, not inside a .dash card: on a healthy sleeping server
             HibernatedHero collapses to a single .srv-idle row (ADR-0072), and a
             card around one row is the height this change exists to remove. The
             exceptional variants supply their own card — see the component. */
          <HibernatedHero baked={!!s.bakedAt} funded={funded} startError={s.startError} addr={s.hostname} freeExhausted={freeExhausted} wakeOnJoin={s.wakeOnJoin} serverType={s.type} plan={plan} compact />
        ) : (
          <div className={"dash" + (s.state === "starting" ? " dash-boot" : "")}>
            {/* No .dash-head here either: the server bar above already carries the
                hostname and this exact StatusChip (ADR-0072). */}
            <div className="dash-body">
              {s.state === "starting" ? (
                <StartProgressWrapper state={s.state} startupPhase={s.startupPhase} startupPercent={s.startupPercent} />
              ) : s.state === "stopping" ? (
                <div className="boot">
                  <div className="boot-foot" style={{ justifyContent: "center" }}>
                    <span className="bf-phase"><IconPause size={14} style={{ verticalAlign: "-2px", marginRight: 6 }} />Saving worlds and shutting down…</span>
                  </div>
                </div>
              ) : (
                <div className="graph-wrap" style={{ display: "grid", placeItems: "center", minHeight: 120 }}>
                  <p className="mono" style={{ color: "var(--text-mute)", fontSize: 13, textAlign: "center" }}>
                    Not running. Start the server to see live metrics.
                  </p>
                </div>
              )}
            </div>
          </div>
        )}
    </>
  );

  return (
    <main className="wrap" style={{ paddingTop: 36, paddingBottom: 90 }}>
      {/* Back link */}
      <Link href="/dashboard" className="mono" style={{ color: "var(--text-mute)" }}>
        ← Servers
      </Link>

      {/* Identity, address and actions in one sticky row (ADR-0072) — this
          replaces the old .srv-top header AND the ConnectBar under it, which
          between them printed the hostname three times and the status chip
          twice before any metric was on screen. */}
      <ServerBar
        notice={staleSince ? <StaleNotice staleSince={staleSince} /> : null}
        id={s.id}
        displayName={displayName}
        hostname={s.hostname}
        state={s.state}
        baked={!!s.bakedAt}
        startError={s.startError}
        serverType={s.type}
        transitional={transitional}
        moving={s.moving}
        moveSizeMb={s.moveSizeMb}
        moveOffer={moveOffer}
        renaming={s.renaming}
        /* Metered only, and only while running. "Billing for active GB-hours" is
           a statement about how THIS server is charged, and it is false on a
           flat one — flat pays a fixed monthly price whether it ticks or not.
           The sleeping half is dropped entirely: .srv-idle already says "costs
           nothing" one row below, and this was the third place saying it. */
        costLine={running && plan === "metered" ? "Live — billing for active GB-hours" : ""}
        bedrockEnabled={bedrockEnabled}
        bedrockPort={bedrockPort}
        /* Only when Start is the control on screen AND it is refused. A server
           in `starting`/`stopping` shows Stop, not Start, so a capacity or
           balance reason would be a claim about a button nobody is looking at
           — and reads as if the boot in progress were blocked. */
        startHint={!canStart && !["running", "starting", "stopping"].includes(s.state) ? startHint : ""}
        controls={!installing ? (
          <>
            <ServerControls
              id={s.id}
              state={s.state}
              canStart={canStart}
              startHint={startHint}
              playerCount={playerCount}
            />
            {/* Same !isProxy gate as TickHistoryPanel/DiagnosticsPanel below —
                a proxy has no world tick and nothing here for the assistant to
                diagnose. The panel hides itself anyway (thread 404: not in the
                beta, not a member), so this gate is belt-and-suspenders. */}
            {!isProxy && <AssistantPanel serverId={id} />}
          </>
        ) : null}
        overflow={
          <>
            {!installing && isOwner && (
              /* id kept on the wrapper: the Bedrock crossplay metered upsell
                 (Settings → Bedrock crossplay) links to #plan-switch. */
              <span id="plan-switch">
                <PlanSwitch
                  id={s.id}
                  plan={plan}
                  running={["running", "starting", "stopping"].includes(s.state)}
                />
              </span>
            )}
            {isOwner && s.state !== "installing" && <DeleteButton id={s.id} hostname={s.hostname} serverType={s.type} />}
          </>
        }
      />
      {s.networkId && !isProxy && (
        <div style={{ marginTop: 8 }}>
          <NetworkBadge private_={!!s.publicJoinDisabled} proxyHostname={memberProxyHostname} />
        </div>
      )}

      {/* Banners */}
      <InstallStatus serverId={s.id} state={s.state} installError={s.installError} summary={s.installErrorSummary} suggestion={s.installErrorSuggestion} />
      <QuotaStatus quotaExceeded={s.quotaExceeded} />
      <StartFailure serverId={s.id} state={s.state} startError={s.startError} summary={s.startErrorSummary} suggestion={s.startErrorSuggestion} code={s.startErrorCode} baked={!!s.bakedAt} />

      {/* Fixed spec on one line (ADR-0072). Every live figure — players, disk —
          lives in the metric strip below; these six facts changed at most once
          in a server's life and used to own the row above it. */}
      <ServerSpecLine
        serverType={s.type ?? "PAPER"}
        version={s.version}
        ramMb={s.ramMb}
        region={s.nodeLabel ?? s.region ?? ""}
        planLabel={planTile.label}
        planSub={planTile.sub}
        modpack={s.modpackPlatform ? `${s.modpackRef} @ ${s.modpackVersion} (${s.modpackPlatform})` : undefined}
      />

      {/* Sections — grouped vertical rail + content pane, with the live block
          above it so a section can opt out of paying for it in height. */}
      <div style={{ marginTop: 22 }}>
        <ServerSections
          sections={sections}
          above={statusBlock}
          hideAboveFor={["files", "settings", "audit", "database", "schedules", "discord"]}
        />
      </div>

      <LivePoller />
    </main>
  );
}
