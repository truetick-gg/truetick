import "server-only";
import type { TPSSourceWire } from "./tps";
import { type CallerCtx } from "./caller";
import type { AssistantEvent } from "./assistant";

export type { CallerCtx };

const BASE = process.env.CONTROLPLANE_URL ?? "http://127.0.0.1:8080";
const KEY = process.env.MCHOST_API_KEY ?? "";

export type Server = {
  id: string; hostname: string; container: string; addr: string;
  state: string; accountId?: string; ramMb?: number; lastActiveAt?: string;
  updatedAt?: string;
  bakedAt?: string;
  plan?: string;
  type?: string; version?: string;
  modpackPlatform?: string; modpackRef?: string; modpackVersion?: string; installError?: string;
  alertWebhookUrl?: string;
  motd?: string;
  properties?: Record<string, string>;
  idleTimeoutMinutes?: number;
  quotaExceeded?: boolean;
  startupPhase?: string;
  startupPercent?: number;
  region?: string;
  nodeLabel?: string;
  publicSlug?: string;
  publicStatusEnabled?: boolean;
  publicShowAddress?: boolean;
  ports?: { slot: number; proto: string; containerPort: number; hostPort: number; label: string }[];
  diskUsageMb?: number;
  diskUsageKnown?: boolean;
  diskQuotaEffectiveMb?: number;
  diskQuotaOverrideMb?: number;
  sftpEnabled?: boolean;
  // External backend (2026-07-21 design): the deterministic PUBLIC port an
  // external Velocity/BungeeCord proxy on another host dials to reach this
  // server directly. 0/absent = off. externalBackendAddress is the
  // ready-to-paste "<node public ip>:<port>" dial string, empty when off or
  // the node's public IP isn't known yet.
  externalBackendPort?: number;
  externalBackendAddress?: string;
  // Java feature release ("8", "17", "21", "25"), derived control-plane-side
  // from `version` by the same function that picks the container's image tag,
  // so the panel never states a JRE provisioning did not choose. Absent or ""
  // for a server whose image is not an itzg Minecraft image (VELOCITY,
  // PUMPKIN), and absent from a control-plane build predating the field. Both
  // render as no Java line rather than a guess.
  javaRuntime?: string;
  // Fail-open honesty: absent field (older control-plane build without this
  // RPC yet) defaults to true in toServer below — never silently show wake
  // as "off" for a server where join-wake still works.
  wakeOnJoin: boolean;
  // Server-networks (ADR-0050): "" / absent = not attached to any network.
  networkId?: string;
  // Private backend flag (spec §5): true = public hostname stops resolving,
  // join only through the network's proxy. See Network below.
  publicJoinDisabled?: boolean;
  // Node-local Velocity edge port allocated on attach; 0/absent = no port.
  networkPort?: number;
  // The id of the network proxy that actually routes THIS server on its own
  // node (multi-region networks, final review #1) — absent when not a
  // network member. Computed server-side (toPB, NetworkProxyForNode) — the
  // panel must group/wire off THIS field, never off nodeLabel/region: those
  // are display strings with no uniqueness guarantee (a node with an empty
  // label falls back to a regional default, so two nodes CAN share one),
  // and a grouping built on them can silently point a backend's wiring
  // instructions at another node's proxy.
  networkProxyId?: string;
  bedrockCrossplay: boolean;
  startError?: string;
  startErrorCode?: string;
  startErrorSummary?: string;
  startErrorSuggestion?: string;
  installErrorCode?: string;
  installErrorSummary?: string;
  installErrorSuggestion?: string;
  // Node-move rescue (ADR-0073, task 6). Populated on getServer ONLY — the
  // control plane does not compute them for list responses, where they arrive
  // as false/0 and mean nothing (see the proto's own field docs).
  //
  // moving: a servermove.Inflight move is running for this server right now —
  // it is offline and the control-plane operations in cluster.Router's
  // refuseIfMoving are refused (SFTP is not, it bypasses the control plane);
  // the panel shows a moving state instead of the power controls and the
  // overflow menu. canMoveToNodeWithRoom: the API's LIVE answer to "can this
  // server be rescued right now" (api.ownerMoveTarget) — the panel renders the
  // move control only if this is true (and only when quota/balance are not the
  // operative refusal, see lib/moveOffer.ts), and must NOT re-derive the
  // condition itself. It is the AUTHORITATIVE capacity answer for this
  // server's own node, computed with the node's real paid/free admission math;
  // the panel's own fits() is a coarser estimate that cannot see that split at
  // all, which is why startSlotFree (lib/capacity.ts) lets this field win.
  // moveSizeMb: the live-measured data-dir size a move would copy, populated
  // only alongside the two booleans above; 0 means "not measured / could not
  // measure" — render no number, never "0 MB".
  moving: boolean;
  canMoveToNodeWithRoom: boolean;
  moveSizeMb: number;
  // Rename (ADR-0083). nextRenameAt: when the owner may rename again ("" =
  // now). previousNames: former names still answering for this server, each
  // until its expiresAt. renameHoldUntil / renameNextIfNow: GetServer-only
  // preview of what a rename NOW would produce — printed, never computed.
  nextRenameAt: string;
  previousNames: { name: string; expiresAt: string }[];
  renameHoldUntil: string;
  renameNextIfNow: string;
  // renaming: the server is being renamed or a rename is held (ADR-0083) — it
  // is offline until that finishes; moving is false while renaming is true
  // (GetServer only, like moving/canMoveToNodeWithRoom above).
  // renameAvailable: this CALLER may rename this server right now as far as
  // role and the serverRenameOwnerEnabled flag go — same gate RenameServer
  // itself enforces (GetServer only). The panel gates the rename control on
  // this, never on isOwner alone: with the flag off, an owner must not see a
  // control that can only answer "isn't available yet".
  renaming: boolean;
  renameAvailable: boolean;
};
// Server-networks (ADR-0050, extended 2026-08-15 for multi-region networks): a
// Velocity-backed network with at most one proxy PER NODE. accountId is
// intentionally omitted here — the panel never needs it (ownership is always
// asserted via the account_id scoping on every call), mirroring how other
// list-shaped types in this file drop server-only bookkeeping fields.
// proxyServerId/region are the single-anchor leftovers of the original
// design (backend proto: deprecated) — do not add new reads of them;
// proxyServerIds is the network's current per-node membership list.
//
// authMode/configChangedAt (network-config-ownership task 7/8): both are
// NOT NULL on the row (migrations 0067/0068 backfill every existing network
// with 'premium'/now()), so neither is optional here — a network with no
// mode or no config-changed timestamp does not exist. configChangedAt is the
// ONE fact the panel derives "unapplied changes" from (design spec §4.2a):
// compared per-proxy against that proxy's OWN Server.lastActiveAt, never
// stored as a per-network "applied" flag — see NetworkManager.tsx.
export type Network = {
  id: string; proxyServerId: string; region: string; createdAt: string; proxyServerIds: string[];
  authMode: string;
  configChangedAt: string;
};
export type Wallet = { accountId: string; balanceMicros: number };
export type ServerMetrics = {
  tps: number; mspt: number; players: number; live: boolean;
  cpuPercent: number; memUsedMb: number; memLimitMb: number;
  // JVM heap (Task 5/6, 2026-07-25): heapMaxMb 0 = no heap reading — the
  // server predates the rollout, or its node has heap metrics off. Panel
  // shows heap (moves with load) instead of container RSS (pinned by
  // -Xms==-Xmx + AlwaysPreTouch, so it's a constant, not a live metric).
  heapUsedMb: number; heapMaxMb: number;
  // tpsSource (replaces the old tpsDerived bool — the control plane's
  // ServerMetrics.tps_source, ADR-0057/ADR-0060): how tps was obtained.
  //
  // TPS_SOURCE_MEASURED means WE counted it: the collector reads the world's
  // own tick counter with `time query gametime` each poll and divides the
  // delta by the seconds that actually elapsed. Two corrections to what this
  // comment used to say, because both halves were wrong: the command is
  // `time query gametime`, NOT `tick query` (that one supplies mspt, the p95
  // tail and the status word, and prints no achieved rate at all — which is
  // precisely why the counter has to be read separately); and MEASURED is not
  // Vanilla/Fabric-only — Paper and Purpur from 1.20.3 route to the same
  // flavor and are measured the same way (ADR-0060 §1).
  //
  // TPS_SOURCE_CORE means the core reported an achieved rate itself: Forge,
  // NeoForge, Pumpkin, and Paper/Purpur below the 1.20.3 tick floor. mspt is a
  // direct measurement either way.
  // TPS_SOURCE_UNSPECIFIED means NO TPS reading exists yet — live can be true
  // (MSPT/players are real) while tps stays 0 and tpsSource stays
  // UNSPECIFIED (first poll after start/wake, or any other measurement gap).
  // This is a real, always-present wire value here, not an absent field —
  // see lib/tps.ts's TPSSourceWire doc for why. Use hasTPSReading(tpsSource)
  // (lib/tps.ts) to decide whether tps means anything; never render the
  // number just because `live` is true.
  tpsSource?: TPSSourceWire;
  // targetTps/msptP95/tickStatus (control plane's ServerMetrics.target_tps/
  // mspt_p95/tick_status, honest-tick-metrics Task 4): the configured ceiling,
  // the tail, and the loop's own state word. Their OWN zero value is
  // unambiguous (a real target rate is never exactly 0, a real p95 tail is
  // never exactly 0ms, a real status word is never ""), so 0/"" IS the "core
  // didn't report this" signal — no separate presence flag needed the way
  // tpsSource needed one. Optional (like tpsSource) purely so pre-existing
  // fixtures/mocks written before this field existed keep compiling; the wire
  // itself always sends a value. Only ever non-zero when `live` is true;
  // every core except the `tick` flavor (pre-1.20.3 Paper/Purpur, Forge/NeoForge,
  // Pumpkin) leaves them at zero even while live, because it has no such
  // output to report.
  targetTps?: number;
  msptP95?: number;
  tickStatus?: string;
  // headlineTps/headlineWindowSeconds (control plane's ServerMetrics.headline_tps/
  // headline_window_seconds, honest-tick-metrics Task 7/9): the panel tile's
  // smoothed trailing-window TPS — the world tick counter's delta across the
  // window (or, for a core that reports its own rate, the mean of what it said),
  // NOT the single latest poll's own ratio (`tps` above, which stays exactly what
  // it was — the sparkline's and the Go-side Discord alerter's input; this field
  // is additive, not a replacement). headlineWindowSeconds is how much MEASURED
  // TICKING the number rests on — on the counter path a SUM of the steps the
  // world provably ticked through inside the server's trailing window
  // (serverstats.activeTicking), which is neither necessarily contiguous nor
  // necessarily adjacent to now. So the tile captions it "across 45s of
  // ticking", never "last 45s" (that would claim a continuity and a recency the
  // number does not carry) and never a hardcoded 60 (that would let a lagging
  // just-restarted server read as briefly fine). ONE state is different:
  // headlineTps === 0 with a nonzero window comes only from serverstats'
  // honestZeroDelta branch — nothing ticked at all and players were confirmed
  // online — and there the span really is contiguous and ending now, so the
  // tile says "no ticks in the last 45s". It doubles as the presence
  // flag: 0 is the self-describing "no headline yet" sentinel, same
  // zero-means-absent convention as targetTps/
  // msptP95 above, and it is NOT a zero-length window — a real one always rounds
  // up to at least 1 second. This sentinel fires both on a genuine startup gap
  // (fewer than two in-window readings) AND on a healthy world that is currently
  // empty: pause-when-empty means its tick counter legitimately does not advance,
  // so headlineTps stays the sentinel 0 rather than a fabricated "0 TPS" crash
  // reading. See internal/serverstats/rate.go's HeadlineTPS doc for the full
  // reasoning, including why a core-reported headline's window is our poll
  // cadence rather than any amount of ticking we measured (Dashboard.tsx
  // prints no caption at all for TPS_SOURCE_CORE for that reason).
  headlineTps?: number;
  headlineWindowSeconds?: number;
  // Per-POINT tpsSource, same meaning and same hasTPSReading() gate as the
  // headline field above. A history point can be unmeasured just like a
  // latest sample can, and its tps is then 0 as a zero value — so a chart
  // MUST filter with tpsSeriesValues (lib/tps.ts) before plotting, or it
  // draws an outage that never happened. targetTps/msptP95/tickStatus ride
  // per-point the same way, same zero-means-absent convention as above.
  series: { tps: number; mspt: number; players: number; ts: string;
    tpsSource?: TPSSourceWire;
    targetTps?: number; msptP95?: number; tickStatus?: string;
    cpuPercent: number; memUsedMb: number; memLimitMb: number;
    heapUsedMb: number; heapMaxMb: number }[];
};
export type LedgerEntry = {
  id: number; accountId: string; ts: string; amountMicros: number;
  kind: string; serverId?: string; note?: string;
  // Partner discount (ADR-0076): the LIST price this entry would have carried
  // at 0% discount, same sign as amountMicros. Absent on legacy rows (written
  // before the column existed) and on rows that aren't a discounted price at
  // all (e.g. topups) — never render "list" for those, and never derive it
  // from amountMicros + some client-side bps (the panel does not know the
  // historical rate that applied at the time this row was written).
  listAmountMicros?: number;
};
// modTime: unix seconds, 0 = the owning node did not report one (a node
// older than the S1 mod_time rollout, or proto3 JSON dropping a genuine
// zero-valued field — both collapse to the same "unknown" the panel must
// render honestly, never as 1970 or today).
export type FileEntry = { name: string; isDir: boolean; size: number; modTime: number };

// Player management — mirrors the proto PlayerLists message.
// All entry sub-types use the camelCase field names emitted by grpc-gateway.
export type WhitelistEntry = { uuid: string; name: string };
export type OpEntry = { uuid: string; name: string; level: number; bypassesPlayerLimit: boolean };
export type BanEntry = { uuid: string; name: string; created: string; source: string; expires: string; reason: string };
export type IpBanEntry = { ip: string; created: string; source: string; expires: string; reason: string };
export type PlayerLists = {
  whitelist: WhitelistEntry[];
  ops: OpEntry[];
  banned: BanEntry[];
  bannedIps: IpBanEntry[];
  /** Names the server chose to send. A server may truncate its own list, so this can
   *  be shorter than onlineCount — never derive the online count from it (ADR-0048). */
  online: string[];
  whitelistEnforced: boolean;
  running: boolean;
  /** The count the server claims in `list`. grpc-gateway omits a zero, hence optional;
   *  onlineCountKnown false means it claimed nothing and we must show nothing. */
  onlineCount?: number;
  onlineCountKnown?: boolean;
};
// kind/reason: which path took the backup (proto Backup.kind) — absent from
// an older API; see lib/backupKind for the labels. keptAt: when the owner kept
// it (Keep, R-N4 B9); absent when it isn't kept.
export type Backup = { id: string; serverId: string; createdAt: string; sizeBytes: number; kind?: string; reason?: string; keptAt?: string };

// World management. The list endpoint returns `{worlds:[...]}` and mutations
// return either the updated Server (set-active) or the updated world list (delete).
export type ServerWorld = { name: string; active: boolean; hardcore: boolean; path: string };
// The list carries what the server will actually boot, which is NOT derivable
// from the rows: when level-name points at a directory that is not on disk,
// no row is marked active and the panel would otherwise show a tidy list with
// nothing wrong (lindensmp 2026-08-26).
export type ServerWorldList = { worlds: ServerWorld[]; activeName: string; activeMissing: boolean };

// Per-server audit log. The gateway emits camelCase field names from proto3 JSON.
export type AuditEntry = {
  accountId: string; userId: string; action: string; detail: string; createdAt: string;
  // "assistant" when the AI assistant did it for userId (ADR-0099); "user" or
  // absent for a person in the panel.
  actorKind?: string;
};

// Scheduled tasks. The gateway emits camelCase field names from proto3 JSON.
export type Schedule = {
  id: string; serverId: string; kind: string; cronExpr: string; command: string;
  enabled: boolean; nextRunAt: string; lastRunAt: string;
  lastStatus: string; lastError: string; createdAt: string;
};
function toSchedule(r: any): Schedule {
  return {
    id: r.id ?? "", serverId: r.serverId ?? "", kind: r.kind ?? "",
    cronExpr: r.cronExpr ?? "", command: r.command ?? "",
    enabled: !!r.enabled,
    nextRunAt: r.nextRunAt ?? "", lastRunAt: r.lastRunAt ?? "",
    lastStatus: r.lastStatus ?? "", lastError: r.lastError ?? "",
    createdAt: r.createdAt ?? "",
  };
}
// Capacity type + pure fits/freeSlots live in lib/capacity (client-safe, no
// server-only guard) and are re-exported here so server code imports one place.
export { fits, startSlotFree, freeSlots, type Capacity, type CpuTier } from "./capacity";
import type { Capacity } from "./capacity";

// freeAvailable mirrors the node's free_pool_cores > 0 config-intent (migration
// 0038) — it says the operator opted this region into the free pool, NOT that a
// slot is free right now (capacity/at-capacity handles live admission).
export type Region = { region: string; label: string; available: boolean; capacity: Capacity; freeAvailable: boolean };

export class ApiError extends Error {
  constructor(public status: number, msg: string) { super(msg); }
}

// The API verifies caller ownership via the x-account-id header (trusted-gateway:
// the panel asserts WHICH account is acting, the shared x-api-key is service-auth).
// `account` MUST be set for every account-scoped and server-scoped RPC:
//  - account-scoped op -> the account_id being operated on
//  - server-scoped op  -> the SERVER OWNER's account (so an admin acting on another
//    tenant's server still satisfies x-account-id == server.AccountID)
// Omit only for the truly unauthenticated/unscoped endpoints (auth, catalog,
// fleet-stats). capacity is NOT in this list even though GetCapacity itself
// tolerates a missing caller (it fails open to the global default, never an
// error) — the panel always has a signed-in session by the time it calls
// getCapacity, and omitting the account here is how fix-round-1's bug
// happened (task-9: an overridden account's own dashboard showed the global
// default instead of its override because the header never left the server).
//
// Panel actions are serialized per browser tab by Next — one hung
// control-plane call froze EVERY button until a manual refresh (user
// complaint 2026-07-23). Every cp() call therefore carries a timeout;
// legitimately slow operations pass LONG_OP_TIMEOUT_MS explicitly.
const DEFAULT_TIMEOUT_MS = 20_000;
export const LONG_OP_TIMEOUT_MS = 120_000;

async function cp(path: string, init?: RequestInit, caller?: CallerCtx, timeoutMs: number = DEFAULT_TIMEOUT_MS): Promise<any> {
  let res: Response;
  try {
    res = await fetch(`${BASE}${path}`, {
      ...init,
      headers: {
        "x-api-key": KEY,
        "content-type": "application/json",
        ...(caller?.account ? { "x-account-id": caller.account } : {}),
        ...(caller?.userId ? { "x-user-id": caller.userId } : {}),
        ...(init?.headers ?? {}),
      },
      cache: "no-store",
      signal: AbortSignal.timeout(timeoutMs),
    });
  } catch (e) {
    if ((e as { name?: string })?.name === "TimeoutError" || (e as { name?: string })?.name === "AbortError") {
      throw new ApiError(408, "Request timed out. The operation may still be running.");
    }
    throw e;
  }
  if (!res.ok) throw new ApiError(res.status, await res.text());
  return res.json();
}

// proto3 JSON encodes int64 (ramMb, balanceMicros, amountMicros, ledger id) as a
// STRING — coerce to number at the boundary so downstream code never concatenates.
const num = (v: unknown): number => (typeof v === "number" ? v : Number(v ?? 0));

function toCapacity(r: any): Capacity {
  return {
    coresUsable: num(r.coresUsable), coresUsed: num(r.coresUsed),
    ramUsableMb: num(r.ramUsableMb), ramUsedMb: num(r.ramUsedMb),
    activeServers: num(r.activeServers), cpusPerServer: num(r.cpusPerServer),
    maxServersPerAccount: num(r.maxServersPerAccount),
    diskFreeMb: num(r.diskFreeMb), diskTotalMb: num(r.diskTotalMb),
    cpuTiers: (r.cpuTiers ?? []).map((t: any) => ({ ramMb: Number(t.ramMb), cpus: Number(t.cpus) })),
  };
}

function toServer(r: any): Server {
  return {
    id: r.id, hostname: r.hostname, container: r.container, addr: r.addr,
    state: r.state, accountId: r.accountId,
    ramMb: r.ramMb == null ? undefined : num(r.ramMb), lastActiveAt: r.lastActiveAt,
    updatedAt: r.updatedAt,
    bakedAt: r.bakedAt,
    plan: r.plan,
    type: r.type, version: r.version,
    modpackPlatform: r.modpackPlatform, modpackRef: r.modpackRef,
    modpackVersion: r.modpackVersion, installError: r.installError,
    alertWebhookUrl: r.alertWebhookUrl,
    motd: r.motd,
    properties: r.properties ?? {},
    idleTimeoutMinutes: r.idleTimeoutMinutes == null ? 0 : num(r.idleTimeoutMinutes),
    quotaExceeded: !!r.quotaExceeded,
    startupPhase: r.startupPhase || undefined,
    startupPercent: r.startupPercent == null ? undefined : num(r.startupPercent),
    region: r.region || undefined,
    nodeLabel: r.nodeLabel || undefined,
    publicSlug: r.publicSlug, publicStatusEnabled: r.publicStatusEnabled, publicShowAddress: r.publicShowAddress,
    ports: (r.ports ?? []).map((p: any) => ({
      slot: num(p.slot), proto: p.proto, containerPort: num(p.containerPort),
      hostPort: num(p.hostPort), label: p.label ?? "",
    })),
    diskUsageMb: r.diskUsageMb == null ? undefined : num(r.diskUsageMb),
    diskUsageKnown: !!r.diskUsageKnown,
    diskQuotaEffectiveMb: r.diskQuotaEffectiveMb == null ? undefined : num(r.diskQuotaEffectiveMb),
    diskQuotaOverrideMb: r.diskQuotaOverrideMb == null ? undefined : num(r.diskQuotaOverrideMb),
    sftpEnabled: !!r.sftpEnabled,
    externalBackendPort: r.externalBackendPort == null ? undefined : num(r.externalBackendPort),
    externalBackendAddress: r.externalBackendAddress || undefined,
    javaRuntime: r.javaRuntime || undefined,
    wakeOnJoin: r.wakeOnJoin ?? true,
    networkId: r.networkId || undefined,
    publicJoinDisabled: !!r.publicJoinDisabled,
    networkPort: r.networkPort == null ? undefined : num(r.networkPort),
    networkProxyId: r.networkProxyId || undefined,
    bedrockCrossplay: !!r.bedrockCrossplay,
    startError: r.startError || undefined,
    startErrorCode: r.startErrorCode || undefined,
    startErrorSummary: r.startErrorSummary || undefined,
    startErrorSuggestion: r.startErrorSuggestion || undefined,
    installErrorCode: r.installErrorCode || undefined,
    installErrorSummary: r.installErrorSummary || undefined,
    installErrorSuggestion: r.installErrorSuggestion || undefined,
    moving: !!r.moving,
    canMoveToNodeWithRoom: !!r.canMoveToNodeWithRoom,
    moveSizeMb: r.moveSizeMb == null ? 0 : num(r.moveSizeMb),
    nextRenameAt: r.nextRenameAt || "",
    previousNames: (r.previousNames ?? []).map((p: any) => ({ name: String(p.name ?? ""), expiresAt: String(p.expiresAt ?? "") })),
    renameHoldUntil: r.renameHoldUntil || "",
    renameNextIfNow: r.renameNextIfNow || "",
    renaming: !!r.renaming,
    renameAvailable: !!r.renameAvailable,
  };
}
function toWallet(r: any): Wallet {
  return { accountId: r.accountId, balanceMicros: num(r.balanceMicros) };
}
function toNetwork(r: any): Network {
  return {
    id: r.id ?? "", proxyServerId: r.proxyServerId ?? "", region: r.region ?? "", createdAt: r.createdAt ?? "",
    proxyServerIds: Array.isArray(r.proxyServerIds) ? r.proxyServerIds : [],
    // No default (final review, Minor 7). server_networks.auth_mode is NOT
    // NULL and carries its own "premium" default (migration 0067), so a
    // response without it means the control-plane didn't send one — not that
    // the network is premium. Substituting one here silently overrode the
    // server page's deliberate `?? ""` (commit 5a0f2b11) and would paint
    // Premium as the network's live mode from no data at all. "" reaches
    // NetworkManager as "neither toggle pressed", which is what we know.
    authMode: r.authMode ?? "",
    configChangedAt: r.configChangedAt ?? "",
  };
}
function toLedger(r: any): LedgerEntry {
  return {
    id: num(r.id), accountId: r.accountId, ts: r.ts, amountMicros: num(r.amountMicros),
    kind: r.kind, serverId: r.serverId, note: r.note,
    listAmountMicros: r.listAmountMicros === undefined || r.listAmountMicros === null ? undefined : num(r.listAmountMicros),
  };
}

export async function signup(email: string, password: string, referralSource?: string, referralCode?: string, utm?: { source?: string; medium?: string; campaign?: string }): Promise<{ accountId: string; email: string; role: string; emailVerified: boolean; userId: string }> {
  const r = await cp("/v1/auth/signup", { method: "POST", body: JSON.stringify({ email, password, referralSource: referralSource || undefined, referralCode: referralCode || undefined, utmSource: utm?.source || undefined, utmMedium: utm?.medium || undefined, utmCampaign: utm?.campaign || undefined }) });
  return { accountId: r.accountId, email: r.email, role: r.role ?? "user", emailVerified: !!r.emailVerified, userId: r.userId ?? "" };
}
export async function login(email: string, password: string): Promise<{ accountId: string; email: string; role: string; emailVerified: boolean; userId: string }> {
  const r = await cp("/v1/auth/login", { method: "POST", body: JSON.stringify({ email, password }) });
  return { accountId: r.accountId, email: r.email, role: r.role ?? "user", emailVerified: !!r.emailVerified, userId: r.userId ?? "" };
}
export async function verifyEmail(token: string): Promise<{ accountId: string; email: string; role: string; emailVerified: boolean; userId: string }> {
  const r = await cp(`/v1/auth/verify`, { method: "POST", body: JSON.stringify({ token }) });
  return { accountId: r.accountId, email: r.email, role: r.role ?? "user", emailVerified: !!r.emailVerified, userId: r.userId ?? "" };
}
export async function resendVerification(email: string): Promise<void> {
  await cp(`/v1/auth/resend-verification`, { method: "POST", body: JSON.stringify({ email }) });
}
// Forgot/reset password — both UNAUTH (logged-out flow, no session yet): no
// x-account-id, same as signup/login/verifyEmail above. The backend is
// anti-enumeration (always 200, whether or not the email exists), so this
// call never signals success/failure of the lookup — only transport errors.
export async function requestPasswordReset(email: string): Promise<void> {
  await cp(`/v1/auth/forgot`, { method: "POST", body: JSON.stringify({ email }) });
}
// Support widget (panel-only RPC: keyDenied for ttk_ keys). accountId ""
// means an anonymous landing visitor; clientIp is forwarded so the backend
// can rate-limit anonymous senders. proto3 JSON uses camelCase field names.
export async function submitSupportRequest(p: {
  email: string; message: string; page: string; accountId: string; clientIp: string;
}, userId: string): Promise<void> {
  await cp(`/v1/support/requests`, {
    method: "POST",
    body: JSON.stringify(p),
  }, p.accountId ? { account: p.accountId, userId } : undefined);
}
export async function resetPassword(token: string, newPassword: string): Promise<void> {
  await cp(`/v1/auth/reset`, { method: "POST", body: JSON.stringify({ token, newPassword }) });
}
export async function changePassword(caller: CallerCtx, currentPassword: string, newPassword: string): Promise<void> {
  await cp(`/v1/auth/change-password`, { method: "POST", body: JSON.stringify({ accountId: caller.account, currentPassword, newPassword }) }, caller);
}
// Account-scoped like changePassword: the account_id comes from the session
// (trusted-gateway), current password re-verified server-side. Stages the new
// address and emails a confirmation link — the live email doesn't change here.
export async function requestEmailChange(caller: CallerCtx, newEmail: string, currentPassword: string): Promise<void> {
  await cp(`/v1/account/email-change`, { method: "POST", body: JSON.stringify({ accountId: caller.account, newEmail, currentPassword }) }, caller);
}
// Unauth like verifyEmail/resetPassword: the token itself is the credential.
export async function confirmEmailChange(token: string): Promise<void> {
  await cp(`/v1/account/email-change/confirm`, { method: "POST", body: JSON.stringify({ token }) });
}
// Re-validation probe: the account's CURRENT DB role + session epoch
// (session_version, a monotonic counter). The panel re-reads this on sensitive ops
// to reject a stale signed cookie (demoted admin / changed password). proto3 JSON
// encodes int64 (sessionEpoch) as a STRING — coerce via num().
export async function getAccountSecurity(caller: CallerCtx): Promise<{ role: string; sessionEpoch: number }> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/security`, undefined, caller);
  return { role: r.role ?? "user", sessionEpoch: num(r.sessionEpoch) };
}
// Per-user re-validation probe: the user's CURRENT DB role, session epoch, and
// live membership role in accountId. Self-gated on the backend via x-user-id
// (UserSecurity never calls requireCaller), so x-account-id stays absent here —
// accountId instead travels as a QUERY PARAMETER (grpc-gateway binds it that
// way because it is not in the RPC's HTTP path). This is called from
// revalidate() before the account context is trusted, so `account: ""` below
// is deliberate, not an oversight. proto3 JSON encodes int64 (sessionEpoch) as
// a STRING — coerce via num().
//
// memberRole has explicit presence on the wire (proto3 `optional`) and that
// distinction MUST survive decoding here: `undefined` means the field was
// ABSENT (server didn't set it — version skew, or the caller asked with no
// account context) and must never be treated as "not a member"; `""` means
// the field was PRESENT and empty (checked, genuinely not a member). Proven
// in internal/api/user_security_wire_test.go — an unset optional field is
// omitted from the JSON even under this deployment's EmitUnpopulated:true
// marshaler, and a present-but-empty field is NOT. Collapsing the two with
// `r.memberRole ?? ""` (the pre-fix-round shape) would turn every rolling
// deploy — old controlplane briefly answering without the field — into a
// mass logout.
// emailVerified: the user's live flag; undefined when the API predates it
// (explicit presence on the wire — absent never means "unverified").
export async function getUserSecurity(userId: string, accountId: string): Promise<{ role: string; sessionEpoch: number; memberRole: string | undefined; emailVerified?: boolean }> {
  const r = await cp(`/v1/users/${encodeURIComponent(userId)}/security?account_id=${encodeURIComponent(accountId)}`, undefined, { account: "", userId });
  return {
    role: r.role ?? "user",
    sessionEpoch: num(r.sessionEpoch),
    memberRole: typeof r.memberRole === "string" ? r.memberRole : undefined,
    emailVerified: typeof r.emailVerified === "boolean" ? r.emailVerified : undefined,
  };
}
export async function listServers(caller: CallerCtx): Promise<Server[]> {
  return ((await cp(`/v1/servers?account_id=${encodeURIComponent(caller.account)}`, undefined, caller)).servers ?? []).map(toServer);
}
// Server-scoped: the caller must assert the OWNER's account. For the bootstrap
// (the panel doesn't know the owner before fetching) pass the SESSION account;
// the API returns NotFound if the session user isn't the owner. Admin override
// resolves the owner first (see getServerForSession in app/actions).
export async function getServer(id: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}`, undefined, caller));
}
// Node-wide capacity snapshot of the CONTROL node. proto3 JSON encodes int64
// (ramUsableMb/ramUsedMb) as a STRING — coerce via num() so callers do
// arithmetic, not concatenation. To gate ONE server, use getServerCapacity
// below: this snapshot describes the control node, which is not where most
// servers live.
//
// accountId carries the caller's own account (from requireSession(), never a
// prop/query/client value) so maxServersPerAccount in the response reflects
// THIS account's per-account cap override when one is set (task-9,
// multi-region networks: a network eats 4 of the global 5 slots), not a
// stranger's number or the raw global default. Without it the API has no
// account to look an override up for and silently falls back to the global
// default — which is exactly the bug fix-round-1 caught: this call used to
// omit the header entirely, so an overridden account's own dashboard showed
// the wrong (lower) cap.
export async function getCapacity(caller: CallerCtx): Promise<Capacity> {
  return toCapacity(await cp("/v1/capacity", undefined, caller));
}
// Capacity of the node a SPECIFIC server lives on — the only snapshot that can
// answer "can this server start". Server-scoped, so it carries the owner's
// account like every other server-scoped read (the API 404s a foreign caller).
export async function getServerCapacity(id: string, caller: CallerCtx): Promise<Capacity> {
  return toCapacity(await cp(`/v1/servers/${encodeURIComponent(id)}/capacity`, undefined, caller));
}
// Multi-region: list all regions with their capacity. Unscoped — no account
// header sent (getCapacity became account-scoped in the per-account
// max-servers override fix; this call was never updated to match, and each
// region's capacity here carries only the global default, never an
// account's override — no web/ caller reads that field from this endpoint).
export async function getRegions(): Promise<Region[]> {
  const r = await cp("/v1/regions");
  return (r.regions ?? []).map((x: any) => ({
    region: String(x.region || ""), label: String(x.label || ""),
    available: Boolean(x.available), capacity: toCapacity(x.capacity ?? {}),
    freeAvailable: Boolean(x.freeAvailable),
  }));
}
// Live free-tier slot availability per region (free-tier public funnel spec,
// Task C1) — backs the /free landing page. Anonymous/unscoped, like getRegions.
export type RegionFreeSlots = { region: string; freeSlotsTotal: number; freeSlotsOpen: number; wakeSlots: number };
export type FreeAvailability = { regions: RegionFreeSlots[] };
// timeoutMs: the landing's Free card passes a short budget (FreeRegions.tsx),
// same reason as getPublicServerStatus below — cp() is no-store.
export async function getFreeAvailability(timeoutMs: number = DEFAULT_TIMEOUT_MS): Promise<FreeAvailability> {
  const r = await cp("/v1/free-availability", undefined, undefined, timeoutMs);
  return {
    regions: (r.regions ?? []).map((x: any) => ({
      region: String(x.region || ""),
      freeSlotsTotal: num(x.freeSlotsTotal),
      freeSlotsOpen: num(x.freeSlotsOpen),
      // Concurrent wake-capacity cap (Task 2/scale-up spec) — distinct from
      // freeSlotsTotal/Open, which are the EXISTENCE cap. Absent field (older
      // control-plane build) defaults to 0, same fail-soft idiom as the other
      // num() coercions here — never invented, just honestly zero.
      wakeSlots: num(x.wakeSlots),
    })),
  };
}
// Anonymous fleet-wide aggregates for the public /status page — no per-server data.
export type FleetStats = { activeServers: number; liveSamples: number; avgTps: number; minTps: number; coresUsable: number; coresUsed: number; cpusPerServer: number };
export async function getFleetStats(): Promise<FleetStats> {
  const r = await cp("/v1/fleet-stats");
  return {
    activeServers: num(r.activeServers), liveSamples: num(r.liveSamples),
    avgTps: num(r.avgTps), minTps: num(r.minTps),
    coresUsable: num(r.coresUsable), coresUsed: num(r.coresUsed), cpusPerServer: num(r.cpusPerServer),
  };
}
// Shared ServerMetrics row-mapper — reused by both the owner-side endpoint and
// the admin forensics endpoint (same shape, different scoping account).
function toMetrics(m: any): ServerMetrics {
  return {
    tps: num(m.tps), mspt: num(m.mspt), players: num(m.players),
    live: !!m.live, tpsSource: m.tpsSource,
    targetTps: num(m.targetTps), msptP95: num(m.msptP95), tickStatus: m.tickStatus ?? "",
    headlineTps: num(m.headlineTps), headlineWindowSeconds: num(m.headlineWindowSeconds),
    cpuPercent: m.cpuPercent === undefined ? -1 : num(m.cpuPercent),
    memUsedMb: num(m.memUsedMb), memLimitMb: num(m.memLimitMb),
    heapUsedMb: num(m.heapUsedMb), heapMaxMb: num(m.heapMaxMb),
    series: (m.series ?? []).map((s: any) => ({
      tps: num(s.tps), mspt: num(s.mspt), players: num(s.players), ts: String(s.ts ?? ""),
      tpsSource: s.tpsSource,
      targetTps: num(s.targetTps), msptP95: num(s.msptP95), tickStatus: s.tickStatus ?? "",
      cpuPercent: s.cpuPercent === undefined ? -1 : num(s.cpuPercent),
      memUsedMb: num(s.memUsedMb), memLimitMb: num(s.memLimitMb),
      heapUsedMb: num(s.heapUsedMb), heapMaxMb: num(s.heapMaxMb),
    })),
  };
}
export async function getServerMetrics(id: string, caller: CallerCtx): Promise<ServerMetrics> {
  return toMetrics(await cp(`/v1/servers/${encodeURIComponent(id)}/metrics`, undefined, caller));
}

// TickMinute is one minute-bucket row from GetServerTickHistory (honest-tick-
// metrics Task 7/10) — the tick-history chart's data source: bucketized by
// lib/tick-buckets.ts's bucketize and drawn by components/server/
// TickChart.tsx (TickHistoryChart.tsx, the original consumer, was replaced
// by that pair in the metrics-ux-redesign branch). A row exists ONLY for a minute
// internal/serverstats/buckets.go's aggregateMinute could honestly compute a
// rate for; a minute the server was asleep, or where a rate couldn't be
// computed (a single reading, a resuming step, two readings that don't span
// the window), writes NO row at all — the CALLER must render the missing
// minute as a gap, never a fabricated zero.
export type TickMinute = {
  minute: string;
  tps: number;
  msptMean: number;
  // Absent (not 0) when the core prints no percentile tail at all: Forge,
  // NeoForge and Pumpkin at any version, plus Paper/Purpur below 1.20.3 (see
  // lib/minecraft.ts's neverReportsP95Tail, which is this same set). Vanilla
  // and Fabric below 1.20.3 are NOT that case — they report no tick stats at
  // all, so they yield no row here in the first place. Same zero-means-absent
  // convention as ServerMetrics.msptP95, and for the same reason: a fabricated
  // 0.0 here would read as a perfectly smooth minute.
  msptP95?: number;
  players: number;
  lagging: boolean;
  // How many polls fed this bucket — a row built from 2 polls is a weaker
  // claim than one built from 12 (the nominal count at the default poll
  // cadence). bucketize (lib/tick-buckets.ts) marks a bucket "thin" below
  // THIN_SAMPLES_FLOOR (half that), and TickChart draws it as a faint dot
  // when each bucket is a single minute.
  samples: number;
};
export type TickHistory = { minutes: TickMinute[]; hours: number };
// hours is clamped server-side to [1, 720] (0/omitted -> 24); the response's
// own `hours` always reports what was ACTUALLY applied, never the raw ask.
export async function getServerTickHistory(id: string, hours: number, caller: CallerCtx): Promise<TickHistory> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/tick-history?hours=${hours}`, undefined, caller);
  return {
    hours: num(r.hours),
    minutes: (r.minutes ?? []).map((m: any) => ({
      minute: String(m.minute ?? ""),
      tps: num(m.tps),
      msptMean: num(m.msptMean),
      msptP95: m.msptP95 == null ? undefined : num(m.msptP95),
      players: num(m.players),
      lagging: !!m.lagging,
      samples: num(m.samples),
    })),
  };
}

// Diagnostic is one lag diagnosis of one server at one moment
// (lag-diagnostics Task 9's controlplane.v1.Diagnostic on the wire — see
// that message's own doc-comment). Every measured field is optional: absent
// means "not measured", and platformAbsent/contentAbsent name why. Absence is
// NOT the same claim as a measured zero — the two exonerate or implicate the
// platform differently, and a dashboard that collapses them lies either way.
//
// loadedChunks is deliberately NOT a field here: task-9 review (Important 2)
// removed it from the wire (`reserved 22` in the proto) because no RCON
// command sources a chunk count. Adding it back to this type with no wire
// source would be inventing a field, not mapping one — re-add only alongside
// a real measured source on the wire.
export type Diagnostic = {
  id: string; createdAt: string; kind: "auto" | "manual"; depth: string;
  nodeId: string; coreType: string; mcVersion: string;
  platformAbsent: string;
  throttledPct?: number; gcWallPct?: number;
  heapUsedBytes?: number; heapMaxBytes?: number;
  // windowSeconds is how long throttledPct/gcWallPct above were actually
  // measured over (controlplane.v1.Diagnostic.window_seconds). Absent means
  // no platform block was measured at all (platformAbsent != "") — it is
  // NEVER a zero-second window, since a real one is never exactly zero. A
  // component reading this must not fall back to a hardcoded constant when
  // it is undefined; the honest move is to not show a window at all.
  windowSeconds?: number;
  contentAbsent: string;
  tickingEntities?: number;
  mobCaps: { category: string; current: number; cap: number }[];
  topEntities: { type: string; count: number }[];
};
// mapDiagnostic converts one wire Diagnostic to the panel's type. This is
// the last hop before the wire's truthful "we did not measure this" either
// stays honest or becomes an invented number — the same class of bug that
// once shipped in the extra-port mapper, which dropped `onDisk` and made the
// panel show an installed plugin that wasn't really on disk. NEVER collapse
// an absent optional field with `?? 0` / `|| 0` / a bare `Number(x)`: those
// all turn `undefined` into `0`, which is the opposite claim. The `== null`
// guard below is the only correct test for "was this key present at all" —
// it catches both a missing key (undefined) and an explicit JSON `null`.
export function mapDiagnostic(raw: any): Diagnostic {
  return {
    id: String(raw.id ?? ""),
    createdAt: String(raw.createdAt ?? ""),
    kind: raw.kind === "manual" ? "manual" : "auto",
    depth: String(raw.depth ?? ""),
    nodeId: String(raw.nodeId ?? ""),
    coreType: String(raw.coreType ?? ""),
    mcVersion: String(raw.mcVersion ?? ""),
    platformAbsent: String(raw.platformAbsent ?? ""),
    throttledPct: raw.throttledPct == null ? undefined : num(raw.throttledPct),
    gcWallPct: raw.gcWallPct == null ? undefined : num(raw.gcWallPct),
    // uint64 on the wire (protojson encodes as a string) — num() coerces
    // either shape, same as ramMb/balanceMicros elsewhere in this file.
    heapUsedBytes: raw.heapUsedBytes == null ? undefined : num(raw.heapUsedBytes),
    heapMaxBytes: raw.heapMaxBytes == null ? undefined : num(raw.heapMaxBytes),
    windowSeconds: raw.windowSeconds == null ? undefined : num(raw.windowSeconds),
    contentAbsent: String(raw.contentAbsent ?? ""),
    tickingEntities: raw.tickingEntities == null ? undefined : num(raw.tickingEntities),
    mobCaps: (raw.mobCaps ?? []).map((c: any) => ({
      category: String(c.category ?? ""), current: num(c.current), cap: num(c.cap),
    })),
    topEntities: (raw.topEntities ?? []).map((e: any) => ({
      type: String(e.type ?? ""), count: num(e.count),
    })),
  };
}
// listServerDiagnostics returns the server's recent lag diagnoses, newest
// first (server-side limit enforced by the control-plane, not here).
export async function listServerDiagnostics(id: string, caller: CallerCtx): Promise<Diagnostic[]> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/diagnostics`, undefined, caller);
  return (r.diagnostics ?? []).map(mapDiagnostic);
}
// runServerDiagnostic takes one manual lag diagnosis right now. The
// control-plane rate-limits this per server (a cooldown) and answers
// ResourceExhausted while one is in effect — surfaced to callers as an
// ApiError with status 429 (grpc-gateway's default status mapping), which
// the route handler forwards as-is so the panel can render an honest
// "try again later" instead of an error page.
export async function runServerDiagnostic(id: string, caller: CallerCtx): Promise<Diagnostic> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/diagnostics`, { method: "POST", body: "{}" }, caller);
  return mapDiagnostic(r);
}

// ServerBuild is what is installed on disk right now (read from itzg's
// manifest on the owning node). installedBuild "" means nothing provably
// installed — the caller must render nothing, not "unknown". latestBuild ""
// means the vendor did not answer; updateAvailable is only ever true when
// both numbers are real (see internal/api/files.go GetServerBuild).
export type ServerBuild = { installedBuild: string; latestBuild: string; updateAvailable: boolean };
export async function getServerBuild(id: string, caller: CallerCtx): Promise<ServerBuild> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/build`, undefined, caller);
  return {
    installedBuild: r.installedBuild ?? "",
    latestBuild: r.latestBuild ?? "",
    updateAvailable: !!r.updateAvailable,
  };
}
export type PublicServerStatus = {
  displayLabel: string; state: string; live: boolean;
  tps: number; mspt: number; players: number;
  // Same wire value/gate as ServerMetrics.tpsSource (lib/tps.ts's
  // TPSSourceWire/hasTPSReading) — this is the MOST public surface in the
  // product (the /s/<slug> page, its badge.svg, and its OG card), so every
  // renderer of `tps` here (badge.ts, og-status.ts, PublicStatus.tsx) MUST
  // gate on hasTPSReading(tpsSource), not on `live` alone.
  tpsSource?: TPSSourceWire;
  // targetTps/msptP95/tickStatus — see ServerMetrics for the field meaning
  // and the "0/"" IS the absence signal" convention (honest-tick-metrics
  // Task 4). Optional like tpsSource, for the same fixture-compat reason.
  // Carried on the MOST public surface in the product, same as tpsSource
  // above.
  targetTps?: number;
  msptP95?: number;
  tickStatus?: string;
  // Per-POINT tpsSource — see ServerMetrics.series. Both sparkline renderers
  // of this type (PublicStatus.tsx and badge.ts, which feeds the embeddable
  // badge.svg) must filter through tpsSeriesValues (lib/tps.ts) before
  // plotting; an unmeasured point's tps is 0 as a zero value, not a dip.
  // targetTps/msptP95/tickStatus ride per-point the same way.
  series: { tps: number; mspt: number; players: number; ts: string; tpsSource?: TPSSourceWire;
    targetTps?: number; msptP95?: number; tickStatus?: string }[];
  version: string; flavor: string; uptimeSeconds: number;
  region: string; nodeLabel: string; addr: string;
  // Uptime% (24h/7d, server_events-derived) + peak concurrent players
  // (24h/7d, control-node sampler) — badge/OG enrichment (SEO Phase 1b).
  // Absent field (older control-plane build without this data yet) defaults
  // to 0, same fail-soft idiom as the other num() coercions here — never
  // invented, just honestly zero (renders as the "—" empty state upstream).
  uptimePct24h: number; uptimePct7d: number;
  peakPlayers24h: number; peakPlayers7d: number;
  // True iff the server is not running and its owner left wake-on-join on —
  // the ONLY basis for "starts when a player joins" on a public surface
  // (state collapses stopped/error/hibernated into "sleeping"). Absent on an
  // older control plane = false: say nothing rather than promise a wake.
  wakesOnJoin: boolean;
};
// Anonymous (unscoped) — the public status page. No x-account-id, like getFleetStats.
//
// timeoutMs defaults to DEFAULT_TIMEOUT_MS (20s), same as every other cp()
// call — but a caller rendered on every request with no cache backing it
// (I1, final whole-branch review: the landing hero, via HeroLive.tsx) should
// pass a short one. cp() already hardcodes `cache: "no-store"` (below), so
// there is no cached copy to fall back on while a slow control plane is
// waited out — a long timeout there is a long, uncached TTFB for every
// visitor and crawler.
export async function getPublicServerStatus(slug: string, timeoutMs: number = DEFAULT_TIMEOUT_MS): Promise<PublicServerStatus> {
  const m = await cp(`/v1/public/servers/${encodeURIComponent(slug)}/status`, undefined, undefined, timeoutMs);
  return {
    displayLabel: m.displayLabel ?? "", state: m.state ?? "sleeping", live: !!m.live,
    tps: num(m.tps), mspt: num(m.mspt), players: num(m.players), tpsSource: m.tpsSource,
    targetTps: num(m.targetTps), msptP95: num(m.msptP95), tickStatus: m.tickStatus ?? "",
    series: (m.series ?? []).map((s: any) => ({
      tps: num(s.tps), mspt: num(s.mspt), players: num(s.players), ts: s.ts, tpsSource: s.tpsSource,
      targetTps: num(s.targetTps), msptP95: num(s.msptP95), tickStatus: s.tickStatus ?? "",
    })),
    version: m.version ?? "", flavor: m.flavor ?? "", uptimeSeconds: num(m.uptimeSeconds),
    region: m.region ?? "", nodeLabel: m.nodeLabel ?? "", addr: m.addr ?? "",
    uptimePct24h: num(m.uptimePct24h), uptimePct7d: num(m.uptimePct7d),
    peakPlayers24h: num(m.peakPlayers24h), peakPlayers7d: num(m.peakPlayers7d),
    wakesOnJoin: m.wakesOnJoin === true,
  };
}
// TickWait reports (ADR-0105) — anonymous like getPublicServerStatus: a report is
// public to anyone holding its link, so no caller/account is sent. payloadJson is
// the API-validated upload; lib/tickwait.ts parses it and computes what the page
// shows from its sums.
export type TickWaitReportMeta = {
  id: string; createdAtUnix: number; pluginVersion: string;
  hostLabel: string; planLabel: string; serverSoftware: string; mcVersion: string; cpuModel: string;
  // Set by the API from the upload's source address when it came from one of
  // our nodes — never from anything the uploader sent. "" for every other host.
  fleetRegion: string;
  windowStartUnix: number; windowEndUnix: number; minutes: number; payloadJson: string;
};
function toTickWaitMeta(r: any): TickWaitReportMeta {
  return {
    id: String(r.id ?? ""), createdAtUnix: num(r.createdAtUnix), pluginVersion: String(r.pluginVersion ?? ""),
    hostLabel: String(r.hostLabel ?? ""), planLabel: String(r.planLabel ?? ""),
    serverSoftware: String(r.serverSoftware ?? ""), mcVersion: String(r.mcVersion ?? ""), cpuModel: String(r.cpuModel ?? ""),
    fleetRegion: String(r.fleetRegion ?? ""),
    windowStartUnix: num(r.windowStartUnix), windowEndUnix: num(r.windowEndUnix), minutes: num(r.minutes),
    payloadJson: String(r.payloadJson ?? ""),
  };
}
export async function getTickWaitReport(id: string, timeoutMs: number = DEFAULT_TIMEOUT_MS): Promise<TickWaitReportMeta> {
  return toTickWaitMeta(await cp(`/v1/tickwait/reports/${encodeURIComponent(id)}`, undefined, undefined, timeoutMs));
}
export async function listTickWaitFleetReports(limit = 20, timeoutMs: number = DEFAULT_TIMEOUT_MS): Promise<TickWaitReportMeta[]> {
  const r = await cp(`/v1/tickwait/fleet-reports?limit=${Math.max(1, Math.min(50, Math.floor(limit)))}`, undefined, undefined, timeoutMs);
  return (r.reports ?? []).map(toTickWaitMeta);
}
export async function setPublicStatus(id: string, enabled: boolean, showAddress: boolean, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:set-public-status`, { method: "POST", body: JSON.stringify({ enabled, showAddress }) }, caller));
}
export async function setWakeOnJoin(id: string, enabled: boolean, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:set-wake-on-join`, { method: "POST", body: JSON.stringify({ enabled }) }, caller));
}
export type ResizeQuote = {
  ramMb: number;
  cpuCores: number;
  hourlyMicros: number;
  dailyMicros: number;
  prorationMicros: number;
  // Partner discount (ADR-0076): the LIST price at 0% discount for the same
  // hourly/daily/proration figures above — hourlyMicros/dailyMicros/
  // prorationMicros are ALREADY discounted; these are what they'd be without
  // discountBps. Always present (0 when the account has no discount, same as
  // discountBps itself), unlike LedgerEntry.listAmountMicros which is only
  // sometimes on the wire.
  listHourlyMicros: number;
  listDailyMicros: number;
  listProrationMicros: number;
  discountBps: number;
  fits: boolean;
  allowed: boolean;
  reason?: string;
};

// Honest resize pricing (hard rule 5): the panel renders ONLY these numbers.
//
// timeoutMs defaults to cp()'s 20 s. The quote asks the server's node for
// capacity (GetResizeQuote -> CapacityForNode), and a remote node's
// GetCapacity has no deadline of its own, so a caller that must not hold its
// tab's action queue that long passes a shorter bound (getPlanPriceAction).
export async function getResizeQuote(id: string, ramMb: number, caller: CallerCtx, timeoutMs: number = DEFAULT_TIMEOUT_MS): Promise<ResizeQuote> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/resize-quote?ram_mb=${ramMb}`, undefined, caller, timeoutMs);
  return {
    ramMb: num(r.ramMb),
    cpuCores: Number(r.cpuCores ?? 0),
    hourlyMicros: num(r.hourlyMicros),
    dailyMicros: num(r.dailyMicros),
    prorationMicros: num(r.prorationMicros),
    listHourlyMicros: num(r.listHourlyMicros),
    listDailyMicros: num(r.listDailyMicros),
    listProrationMicros: num(r.listProrationMicros),
    discountBps: num(r.discountBps),
    fits: !!r.fits,
    allowed: !!r.allowed,
    reason: r.reason || undefined,
  };
}

// expectedProrationMicros (optional): the proration the panel just quoted
// and showed the owner. The server refuses (before any write) if the price
// computed at apply time is higher than this — the day's first flat-day tick
// may have landed between quote and apply. Omit the key when undefined so
// API/CLI callers that never fetched a quote keep working unconditionally.
export async function resizeServerRam(id: string, ramMb: number, caller: CallerCtx, expectedProrationMicros?: number): Promise<Server> {
  const body: { ramMb: number; expectedProrationMicros?: number } = { ramMb };
  if (expectedProrationMicros !== undefined) body.expectedProrationMicros = expectedProrationMicros;
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:resize-ram`, {
    method: "POST", body: JSON.stringify(body),
  }, caller, LONG_OP_TIMEOUT_MS));
}
export async function startServer(id: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:start`, { method: "POST", body: "{}" }, caller));
}
export async function stopServer(id: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:stop`, { method: "POST", body: "{}" }, caller));
}
// Owner-triggered rescue move (ADR-0073, task 5/6): the RPC re-derives the
// target itself (ownerMoveResolve) rather than taking one from the caller —
// there is no input here that selects a node, on purpose. Returns as soon as
// the move is accepted; the pipeline runs in the background and the returned
// `moving` is timing-dependent (the goroutine may not have taken the
// in-flight latch yet), so callers must not key optimistic UI off it — poll/
// revalidate like every other transitional state instead.
//
// Uses the DEFAULT 20 s timeout, not LONG_OP_TIMEOUT_MS, and that was checked
// rather than assumed (whole-branch review). The RPC returns before the copy
// starts — the pipeline runs on a detached context — so the only work on the
// response path is the GetServer projection: a handful of in-memory/gRPC
// capacity reads, one blocker lookup, and the data-dir size, which is served
// from api.moveSizeMB's per-server memo that the render which produced this
// very button filled seconds earlier. The one uncheap case left is a cold
// memo (the page sat open past the TTL, or the control plane restarted
// between render and click): one directory walk, the same synchronous cost
// StartServer's reactive rescue already pays under the same default timeout.
export async function moveToNodeWithRoom(id: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:move-to-node-with-room`, { method: "POST", body: "{}" }, caller));
}
// Owner-facing region change (ADR-0079): ListServerMoveRegions answers, live,
// per region, whether THIS server could move there right now and why not
// (internal/api/regionmove.go: moveRegionVerdict) — nothing here is derived
// client-side, so a region that fills up (or a server that's running, in
// cooldown, or already moving) retracts/refuses itself on the API's own say.
export type ServerMoveRegion = { region: string; label: string; eligible: boolean; reason: string };
export type ServerMoveRegions = { regions: ServerMoveRegion[]; moveSizeMb: number };

export async function listServerMoveRegions(id: string, caller: CallerCtx): Promise<ServerMoveRegions> {
  const r = (await cp(`/v1/servers/${encodeURIComponent(id)}/move-regions`, {}, caller)) as {
    regions?: ServerMoveRegion[];
    moveSizeMb?: number | string;
  };
  return {
    regions: (r.regions ?? []).map((x) => ({
      region: x.region ?? "",
      label: x.label ?? "",
      eligible: Boolean(x.eligible),
      reason: x.reason ?? "",
    })),
    // 0 = not measured (see the proto comment on move_size_mb). The card
    // prints no size then — a measured-looking zero would not be a measurement.
    moveSizeMb: Number(r.moveSizeMb ?? 0),
  };
}

// ChangeServerRegion moves a HIBERNATED server to another region — world,
// backups and address included (ADR-0079). Owner-ranked on the API side
// (requireMemberOf(..., "owner")); refuses a running server, an in-flight
// move, a 24h region-change cooldown, or a target region with no room —
// every refusal carries a specific reason, surfaced by the caller below.
export async function changeServerRegion(id: string, region: string, caller: CallerCtx): Promise<Server> {
  return toServer(
    await cp(`/v1/servers/${encodeURIComponent(id)}:change-region`, { method: "POST", body: JSON.stringify({ region }) }, caller),
  );
}
// Rename a hibernated server (ADR-0083) — its id, address and container name
// all change; world, backups, plugins, ports and billing don't. Owner- or
// admin-gated on the API side (api.Service.canOwnerRename).
export async function renameServer(id: string, newName: string, caller: CallerCtx): Promise<Server> {
  return toServer(
    await cp(`/v1/servers/${encodeURIComponent(id)}:rename`, { method: "POST", body: JSON.stringify({ newName }) }, caller),
  );
}

export type ServerNameLookup = { available: boolean; reason: string; redirectId: string };

// Live availability check for the rename field AND the redirect target for a
// renamed server's old URL (ADR-0083, spec §8): redirectId is filled only
// when name is a live reservation of a server THIS caller can see — an
// outsider gets "" (rule 7, no more disclosure than server creation gives).
export async function lookupServerName(name: string, caller: CallerCtx): Promise<ServerNameLookup> {
  const r = await cp(`/v1/server-names/${encodeURIComponent(name)}`, undefined, caller);
  return { available: !!r.available, reason: String(r.reason ?? ""), redirectId: String(r.redirectId ?? "") };
}
export async function restartServer(id: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:restart`, { method: "POST", body: "{}" }, caller));
}
export async function createServer(input: {
  id: string; hostname: string; container: string; addr: string; ramMb: number; accountId: string;
  type: string; version: string; plan?: "metered" | "flat" | "free";
  modpackPlatform?: string; modpackRef?: string; modpackVersion?: string;
  motd?: string; properties?: Record<string, string>;
  region?: string;
}, caller: CallerCtx): Promise<Server> {
  // Account-scoped: the API checks x-account-id == input.accountId.
  return toServer(await cp("/v1/servers", { method: "POST", body: JSON.stringify(input) }, caller));
}
export async function setServerPlan(id: string, plan: "metered" | "flat", caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:set-plan`, { method: "POST", body: JSON.stringify({ plan }) }, caller));
}
export async function updateServerVersion(id: string, type: string, version: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:set-version`, { method: "POST", body: JSON.stringify({ type, version }) }, caller, LONG_OP_TIMEOUT_MS));
}
export async function setServerAlertWebhook(id: string, url: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:set-alert-webhook`, { method: "POST", body: JSON.stringify({ url }) }, caller));
}
export async function setServerMotd(id: string, motd: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:set-motd`, { method: "POST", body: JSON.stringify({ motd }) }, caller));
}
export async function addServerPort(id: string, proto: "tcp" | "udp", containerPort: number, label: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:add-port`, { method: "POST", body: JSON.stringify({ proto, containerPort, label }) }, caller));
}
export async function removeServerPort(id: string, slot: number, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:remove-port`, { method: "POST", body: JSON.stringify({ slot }) }, caller));
}
// Custom domains (2026-09-08-custom-domains). state is "pending" | "verified" |
// "failed"; lastError is a MACHINE CODE the panel maps to words (never shown
// raw) — "" when there's nothing to report. lastCheckedAt is RFC3339, "" =
// never checked.
export type ServerDomain = { domain: string; state: string; lastError: string; lastCheckedAt: string };
// ServerDomainSetup is the exact DNS record to show the customer, computed
// server-side from the SAME source the verifier checks (see domains.go) —
// either field may be "" (unknown node IP / no public domain configured) and
// the panel must omit that row rather than invent a placeholder.
export type ServerDomainSetup = { cnameTarget: string; aRecordIp: string };
export type ServerDomainList = { domains: ServerDomain[]; setup: ServerDomainSetup };
function toDomainList(r: any): ServerDomainList {
  return {
    domains: (r.domains ?? []).map((d: any) => ({
      domain: d.domain ?? "",
      state: d.state ?? "pending",
      lastError: d.lastError ?? "",
      lastCheckedAt: d.lastCheckedAt ?? "",
    })),
    setup: {
      cnameTarget: r.setup?.cnameTarget ?? "",
      aRecordIp: r.setup?.aRecordIp ?? "",
    },
  };
}
export async function addServerDomain(id: string, domain: string, caller: CallerCtx): Promise<ServerDomainList> {
  return toDomainList(await cp(`/v1/servers/${encodeURIComponent(id)}:add-domain`, { method: "POST", body: JSON.stringify({ domain }) }, caller));
}
export async function removeServerDomain(id: string, domain: string, caller: CallerCtx): Promise<ServerDomainList> {
  return toDomainList(await cp(`/v1/servers/${encodeURIComponent(id)}:remove-domain`, { method: "POST", body: JSON.stringify({ domain }) }, caller));
}
export async function listServerDomains(id: string, caller: CallerCtx): Promise<ServerDomainList> {
  return toDomainList(await cp(`/v1/servers/${encodeURIComponent(id)}/domains`, undefined, caller));
}
// Bedrock crossplay one-click: atomically flips the bedrock_crossplay flag
// (which provision.BuildEnv turns into an itzg PLUGINS install of Geyser +
// Floodgate) and the 19132/udp port (internal/api/bedrock_rpc.go). Flat-only,
// idempotent both ways; account is asserted explicitly in the body (unlike the
// other server-scoped calls above) because SetBedrockCrossplayRequest carries
// account_id itself — see proto.
export async function setBedrockCrossplay(caller: CallerCtx, id: string, enabled: boolean): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}/bedrock-crossplay`, { method: "POST", body: JSON.stringify({ accountId: caller.account, enabled }) }, caller));
}
// External backend one-click (2026-07-21 design, internal/api/externalbackend_rpc.go):
// flips the deterministic public port an external Velocity/BungeeCord proxy on
// another host dials to reach this server directly. Flat + Paper-family only on
// enable (disable always allowed), idempotent both ways. account is asserted
// explicitly in the body because SetExternalBackendRequest carries account_id
// itself — same shape as setBedrockCrossplay above.
export async function setExternalBackend(caller: CallerCtx, id: string, enabled: boolean): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}/external-backend`, { method: "POST", body: JSON.stringify({ accountId: caller.account, enabled }) }, caller));
}
export async function setServerProperties(id: string, properties: Record<string, string>, idleTimeoutMinutes: number, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:set-properties`, { method: "POST", body: JSON.stringify({ properties, idleTimeoutMinutes }) }, caller));
}
export async function resetServerWorld(id: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:reset-world`, { method: "POST", body: "{}" }, caller, LONG_OP_TIMEOUT_MS));
}
export async function deleteServer(id: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}`, { method: "DELETE" }, caller);
}
// prefer_console: true is the panel opting into console-pipe delivery (see the
// prefer_console proto comment) — every OTHER caller of this same public
// :command endpoint (SDK/CLI/MCP) omits it and keeps the synchronous RCON reply.
export async function runCommand(id: string, command: string, caller: CallerCtx): Promise<{ output: string; delivery: string }> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}:command`, { method: "POST", body: JSON.stringify({ command, prefer_console: true }) }, caller);
  return { output: r.output ?? "", delivery: r.delivery ?? "" };
}
export async function getWallet(caller: CallerCtx): Promise<Wallet> {
  return toWallet(await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/wallet`, undefined, caller));
}
// Referral summary: the caller's own inbound-share code + aggregate invited/earned
// counts. Account-scoped GET like getWallet/listServers — account_id is a query
// param (not part of the path) and x-account-id asserts the caller so the API's
// requireMemberOf gate passes; called anonymously it would 401/permission-fail.
// earnedMicros is int64 -> proto3 JSON STRING, coerce via num().
export type ReferralInfo = { code: string; invitedCount: number; earnedMicros: number };
export async function getReferralInfo(caller: CallerCtx): Promise<ReferralInfo> {
  const r = await cp(`/v1/referral?account_id=${encodeURIComponent(caller.account)}`, undefined, caller);
  return { code: r.code ?? "", invitedCount: num(r.invitedCount), earnedMicros: num(r.earnedMicros) };
}
// Credits-for-contributions program (earn-credits, 2026-08-28): a user submits
// a link to a post/video/modpack, a human reviews it, approval credits the
// wallet. See internal/api/contribution_rpc.go for the full server-side
// contract this mirrors (caps, sentinels, dedup) — this client only coerces
// the wire shape, it does not re-derive any of that logic.
// int64 fields (rewardMicros, createdAtUnix, the *Micros fields below) are
// proto3 JSON STRINGS — coerce via num(). status is strictly
// "pending" | "approved" | "rejected" per the proto comment.
export type Contribution = {
  id: string; kind: string; url: string; note: string; status: string;
  rewardMicros: number; rejectReason: string; createdAtUnix: number;
};
// -1 sentinels pass through AS-IS (never clamped here): accountCapMicros < 0
// means submissions are closed for this account, and a rate <= 0 means that
// kind is switched off — see web/lib/earnUtils.ts for how the panel reads
// them. monthlySubmissionsLeft === -1 means no monthly limit.
export type EarnStatus = {
  postMicros: number; videoMicros: number; modpackMicros: number;
  accountCapMicros: number; accountUsedMicros: number;
  programPaused: boolean; monthlySubmissionsLeft: number;
};

export async function getEarnStatus(caller: CallerCtx): Promise<EarnStatus> {
  const r = await cp(`/v1/earn?account_id=${encodeURIComponent(caller.account)}`, undefined, caller);
  return {
    postMicros: num(r.postMicros), videoMicros: num(r.videoMicros), modpackMicros: num(r.modpackMicros),
    accountCapMicros: num(r.accountCapMicros), accountUsedMicros: num(r.accountUsedMicros),
    programPaused: !!r.programPaused, monthlySubmissionsLeft: num(r.monthlySubmissionsLeft),
  };
}
export async function listContributions(caller: CallerCtx): Promise<Contribution[]> {
  const r = await cp(`/v1/contributions?account_id=${encodeURIComponent(caller.account)}`, undefined, caller);
  return (r.contributions ?? []).map((c: Record<string, unknown>) => ({
    id: String(c.id ?? ""), kind: String(c.kind ?? ""), url: String(c.url ?? ""), note: String(c.note ?? ""),
    status: String(c.status ?? ""), rewardMicros: num(c.rewardMicros), rejectReason: String(c.rejectReason ?? ""),
    createdAtUnix: num(c.createdAtUnix),
  }));
}
// disclosureConfirmed is threaded from the form rather than hardcoded: the wire
// must carry what the user actually answered, not what the client assumes
// (SDD ruling, task-8: a hardcoded true would send a false disclosure claim).
export async function submitContribution(caller: CallerCtx, kind: string, url: string, note: string, disclosureConfirmed: boolean): Promise<Contribution> {
  const r = await cp(`/v1/contributions`, { method: "POST", body: JSON.stringify({ accountId: caller.account, kind, url, note, disclosureConfirmed }) }, caller);
  return { id: String(r.id ?? ""), kind: String(r.kind ?? ""), url: String(r.url ?? ""), note: String(r.note ?? ""), status: String(r.status ?? ""), rewardMicros: num(r.rewardMicros), rejectReason: "", createdAtUnix: num(r.createdAtUnix) };
}
export async function listLedger(caller: CallerCtx): Promise<LedgerEntry[]> {
  return ((await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/ledger?limit=50`, undefined, caller)).entries ?? []).map(toLedger);
}
export async function topUp(caller: CallerCtx, amountMicros: number): Promise<Wallet> {
  return toWallet(await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/wallet:topup`, { method: "POST", body: JSON.stringify({ amountMicros }) }, caller));
}
export async function redeemPromo(caller: CallerCtx, code: string): Promise<{ creditedMicros: number }> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/wallet:redeem`, { method: "POST", body: JSON.stringify({ code: code.trim() }) }, caller);
  return { creditedMicros: num(r.creditedMicros) };
}
// Paddle checkout for a custom top-up amount (whole USD, $5-$100 — the RPC is
// the validation authority). transactionId opens the Paddle.js overlay client-side.
export async function createCheckoutLink(caller: CallerCtx, amountUsd: number): Promise<{ checkoutUrl: string; transactionId: string }> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/checkout-link`, { method: "POST", body: JSON.stringify({ amountUsd }) }, caller);
  return { checkoutUrl: r.checkoutUrl ?? "", transactionId: r.transactionId ?? "" };
}
// Auto top-up settings (owner-only RPC) + spend forecast (any member). Both are
// panel-only endpoints (keyDenied for API keys) — reachable only via the trusted
// x-api-key + x-account-id gateway. int64 fields (thresholdMicros/amountMicros/
// monthlyCapMicros/weeklyBurnMicros/activeDays) are proto3 JSON STRINGS — coerce
// via num().
export type AutoTopUpSettings = {
  enabled: boolean;
  thresholdMicros: number;
  amountMicros: number;
  monthlyCapMicros: number;
};
function toAutoTopUp(j: Record<string, unknown>): AutoTopUpSettings {
  const s = (j.settings ?? {}) as Record<string, unknown>;
  return {
    enabled: Boolean(s.enabled),
    thresholdMicros: num(s.thresholdMicros),
    amountMicros: num(s.amountMicros),
    monthlyCapMicros: num(s.monthlyCapMicros),
  };
}
export async function getAutoTopUp(caller: CallerCtx): Promise<AutoTopUpSettings> {
  return toAutoTopUp(await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/autotopup`, undefined, caller));
}
export async function setAutoTopUp(caller: CallerCtx, s: AutoTopUpSettings): Promise<AutoTopUpSettings> {
  return toAutoTopUp(await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/autotopup`,
    { method: "POST", body: JSON.stringify({ accountId: caller.account, settings: s }) }, caller));
}
export async function getSpendForecast(caller: CallerCtx): Promise<{ weeklyBurnMicros: number; activeDays: number }> {
  const j = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/spend-forecast`, undefined, caller);
  return { weeklyBurnMicros: num(j.weeklyBurnMicros), activeDays: num(j.activeDays) };
}
// Free-tier usage for the create-server form's Free chip + wallet/plan pages:
// the operator-configured monthly grant (grantSeconds) and the account's
// accumulated awake-seconds so far this UTC calendar month (usedSeconds).
// int64 fields are proto3 JSON STRINGS — coerce via num(). Meaningful
// regardless of the caller's current plan.
export type FreeUsage = { grantSeconds: number; usedSeconds: number };
export async function getFreeUsage(caller: CallerCtx): Promise<FreeUsage> {
  const j = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/free-usage`, undefined, caller);
  return { grantSeconds: num(j.grantSeconds), usedSeconds: num(j.usedSeconds) };
}
// Monthly spend cap (owner-only RPC; panel-only, keyDenied for API keys —
// mirrors auto top-up). capMicros === 0 means the cap is disabled.
// monthSpendMicros is the account's live metered spend since the start of
// the current UTC calendar month (excludes flat charges). int64 fields are
// proto3 JSON STRINGS — coerce via num().
export type SpendCap = { capMicros: number; monthSpendMicros: number };
function toSpendCap(j: Record<string, unknown>): SpendCap {
  return { capMicros: num(j.capMicros), monthSpendMicros: num(j.monthSpendMicros) };
}
export async function getSpendCap(caller: CallerCtx): Promise<SpendCap> {
  return toSpendCap(await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/spend-cap`, undefined, caller));
}
export async function setSpendCap(caller: CallerCtx, capMicros: number): Promise<SpendCap> {
  return toSpendCap(await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/spend-cap`,
    { method: "POST", body: JSON.stringify({ accountId: caller.account, capMicros }) }, caller));
}
// Free waitlist (free-tier public funnel spec, Task B3): owner-only RPCs;
// panel-only, keyDenied for API keys (mirrors spend cap). position is the
// account's 1-based GLOBAL FIFO position across free regions — it matches
// the notify order (one global FIFO); region is the requested region, not a
// queue partition. 0/onList=false when the account isn't on any list (honest
// empty state, not an error).
export type WaitlistStatus = { onList: boolean; position: number; region: string };
export async function joinFreeWaitlist(caller: CallerCtx, region: string): Promise<void> {
  await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/waitlist:join`,
    { method: "POST", body: JSON.stringify({ accountId: caller.account, region }) }, caller);
}
export async function getWaitlistStatus(caller: CallerCtx): Promise<WaitlistStatus> {
  const j = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/waitlist`, undefined, caller);
  return { onList: !!j.onList, position: num(j.position), region: j.region ?? "" };
}
export async function leaveFreeWaitlist(caller: CallerCtx): Promise<void> {
  await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/waitlist:leave`,
    { method: "POST", body: JSON.stringify({ accountId: caller.account }) }, caller);
}
// Discord account linking. proto3 JSON encodes int64 (expiresInSeconds) as a
// STRING — coerce via num() so the UI does arithmetic, not concatenation.
export async function createDiscordLinkCode(caller: CallerCtx): Promise<{ code: string; expiresInSeconds: number }> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/discord/link-code`, { method: "POST", body: "{}" }, caller);
  return { code: r.code, expiresInSeconds: num(r.expiresInSeconds) };
}
export async function getDiscordLinkStatus(caller: CallerCtx): Promise<{ linked: boolean; linkedAt?: string }> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/discord`, undefined, caller);
  return { linked: !!r.linked, linkedAt: r.linkedAt };
}
export async function unlinkDiscord(caller: CallerCtx): Promise<void> {
  await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/discord:unlink`, { method: "POST", body: "{}" }, caller);
}

// Discord community bot (guild binding) — server-scoped, panel-facing (Task 2/3
// REST routes). account_id is the SERVER OWNER's account (see cp()'s doc
// comment); accountId here is a body field on POST (protojson accepts either
// original-name or camelCase — this codebase's convention is camelCase, see
// setSpendCap/joinFreeWaitlist above) but MUST be a snake_case query param on
// the GET below (grpc-gateway resolves query params by original proto field
// name, not json_name — confirmed by the working `?account_id=` reads above).
export type GuildBinding = {
  bound: boolean;
  guildId?: string;
  bridgeChannelId?: string;
  whitelistRoleIds?: string[];
  broken?: boolean;
};
export async function createGuildLinkCode(caller: CallerCtx, serverId: string): Promise<{ code: string; expiresInSeconds: number }> {
  const r = await cp(`/v1/servers/${encodeURIComponent(serverId)}/discord-guild/link-code`,
    { method: "POST", body: JSON.stringify({ accountId: caller.account }) }, caller);
  return { code: r.code, expiresInSeconds: num(r.expiresInSeconds) };
}
export async function getServerGuildBinding(caller: CallerCtx, serverId: string): Promise<GuildBinding> {
  const r = await cp(`/v1/servers/${encodeURIComponent(serverId)}/discord-guild?account_id=${encodeURIComponent(caller.account)}`, undefined, caller);
  if (!r.bound) return { bound: false };
  const b = r.binding ?? {};
  return {
    bound: true,
    guildId: b.guildId,
    bridgeChannelId: b.bridgeChannelId || undefined,
    whitelistRoleIds: b.whitelistRoleIds ?? [],
    broken: !!b.broken,
  };
}
export async function unbindGuildServer(caller: CallerCtx, serverId: string): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(serverId)}/discord-guild:unbind`,
    { method: "POST", body: JSON.stringify({ accountId: caller.account }) }, caller);
}

// File browser. proto3 JSON encodes `bytes` (content) as a base64 STRING and
// int64 (size) as a STRING — convert at the boundary so callers get utf8 text
// and numeric sizes.
export async function listFiles(id: string, path: string, caller: CallerCtx): Promise<FileEntry[]> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/files?path=${encodeURIComponent(path)}`, undefined, caller);
  return (r.entries ?? []).map((e: any) => ({ name: e.name, isDir: !!e.isDir, size: num(e.size), modTime: num(e.modTime) }));
}
// StatPath measures a subtree so a destructive action can state its scope.
// truncated means the node's walk stopped early — either it hit its entry bound
// or a subdirectory could not be read — so the counts are a LOWER BOUND and the
// UI must never present them as a total. Note the walk aborts ENTIRELY at the
// first unreadable subdirectory, so a truncated result can be {files: 0,
// dirs: 1, bytes: 0} for a 40 GB tree: a lower bound of zero is not "empty".
// The wording that carries this is folderDeleteBody() in web/lib/files.ts. A
// "more than N" prefix does NOT carry it — "more than" does not distribute
// over a comma list, and at zero it reads as an empty folder.
export type PathStat = { files: number; dirs: number; bytes: number; truncated: boolean };

export async function statPath(id: string, path: string, caller: CallerCtx): Promise<PathStat> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/file/stat?path=${encodeURIComponent(path)}`, undefined, caller);
  return { files: num(r.files), dirs: num(r.dirs), bytes: num(r.bytes), truncated: !!r.truncated };
}
export async function readFile(id: string, path: string, caller: CallerCtx): Promise<{ content: string; truncated: boolean }> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/file?path=${encodeURIComponent(path)}`, undefined, caller);
  return { content: r.content ? Buffer.from(r.content, "base64").toString("utf8") : "", truncated: !!r.truncated };
}
export async function writeFile(id: string, path: string, content: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/file`, { method: "POST", body: JSON.stringify({ path, content: Buffer.from(content, "utf8").toString("base64") }) }, caller);
}
// CreateFile is WriteFile's exclusive-create twin (S2b-2c): the control-plane
// refuses with AlreadyExists (409) instead of overwriting when anything
// already occupies path — see the CreateFile rpc's own comment in
// controlplane.proto and internal/api/files.go's fileErr for the mapping.
// Same request/response shape as writeFile above (proto3 base64 for bytes).
export async function createFile(id: string, path: string, content: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/file:create`, { method: "POST", body: JSON.stringify({ path, content: Buffer.from(content, "utf8").toString("base64") }) }, caller);
}
// LONG_OP_TIMEOUT_MS, like copyPath below: a delete is a recursive RemoveAll of
// whatever was selected, and world/ on a played-in server is tens of thousands
// of region files. On the default 20s budget the fetch aborts while the node
// keeps deleting — the customer is told it timed out for an operation that
// succeeded, and the abort propagates into the handler's context (which is why
// the API detaches its audit write from that context, internal/api/files.go).
export async function deleteFile(id: string, path: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/file:delete`, { method: "POST", body: JSON.stringify({ path }) }, caller, LONG_OP_TIMEOUT_MS);
}
export async function renamePath(id: string, from: string, to: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/file:rename`, { method: "POST", body: JSON.stringify({ id, from, to }) }, caller);
}
export async function mkdir(id: string, path: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/file:mkdir`, { method: "POST", body: JSON.stringify({ id, path }) }, caller);
}
export async function copyPath(id: string, from: string, to: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/file:copy`, { method: "POST", body: JSON.stringify({ id, from, to }) }, caller, LONG_OP_TIMEOUT_MS);
}
// LONG_OP_TIMEOUT_MS, same reasoning as copyPath/deleteFile above: extracting
// a large archive (up to the 2 GiB decompressed ceiling, internal/backup's
// defaultExtractCap) runs for minutes, and the default 20s budget would abort
// the fetch while the node keeps writing. `path` is the archive's own file
// (inside `dest`, or anywhere else the jail allows — the panel always sends
// the archive's own folder); `dest` is the folder to extract into. Response
// counts are exactly what ExtractArchive wrote, INCLUDING a partial write on
// failure (surfaced via the thrown ApiError's message, not this return value —
// see extractArchiveAction, app/actions.ts).
export async function extractArchive(id: string, path: string, dest: string, caller: CallerCtx): Promise<{ files: number; dirs: number; bytes: number }> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/file:extract`,
    { method: "POST", body: JSON.stringify({ id, path, dest }) }, caller, LONG_OP_TIMEOUT_MS);
  return { files: num(r.files), dirs: num(r.dirs), bytes: num(r.bytes) };
}

// Backups. proto3 JSON encodes int64 (sizeBytes) as a STRING — coerce via num().
// kind/reason pass through (R-N4 B1): the list's labels read them. proto3
// JSON omits an empty reason, so it arrives undefined — and an unset keptAt
// (a backup not kept) the same way.
function toBackup(r: any): Backup {
  return { id: r.id, serverId: r.serverId, createdAt: r.createdAt, sizeBytes: num(r.sizeBytes), kind: r.kind, reason: r.reason, keptAt: r.keptAt };
}
export async function createBackup(id: string, caller: CallerCtx): Promise<Backup> {
  return toBackup(await cp(`/v1/servers/${encodeURIComponent(id)}/backups`, { method: "POST", body: "{}" }, caller, LONG_OP_TIMEOUT_MS));
}
export async function listBackups(id: string, caller: CallerCtx): Promise<Backup[]> {
  return ((await cp(`/v1/servers/${encodeURIComponent(id)}/backups`, undefined, caller)).backups ?? []).map(toBackup);
}
export async function restoreBackup(id: string, backupId: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/backups/${encodeURIComponent(backupId)}:restore`, { method: "POST", body: "{}" }, caller, LONG_OP_TIMEOUT_MS);
}
export async function deleteBackup(id: string, backupId: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/backups/${encodeURIComponent(backupId)}:delete`, { method: "POST", body: "{}" }, caller);
}
// Keep (kept: true) or unkeep a backup — the account's owner only (R-N4 B9).
export async function setBackupKept(id: string, backupId: string, kept: boolean, caller: CallerCtx): Promise<Backup> {
  return toBackup(await cp(`/v1/servers/${encodeURIComponent(id)}/backups/${encodeURIComponent(backupId)}:set-kept`, { method: "POST", body: JSON.stringify({ kept }) }, caller));
}

// Player management (whitelist / ops / bans / kick). All routes return the full
// PlayerLists snapshot after mutation so the UI can stay in sync without a
// separate fetch. Missing arrays default to [] so callers never see undefined.
function toPlayerLists(r: any): PlayerLists {
  return {
    whitelist: (r.whitelist ?? []).map((e: any) => ({ uuid: e.uuid ?? "", name: e.name ?? "" })),
    ops: (r.ops ?? []).map((e: any) => ({
      uuid: e.uuid ?? "", name: e.name ?? "",
      level: num(e.level), bypassesPlayerLimit: !!e.bypassesPlayerLimit,
    })),
    banned: (r.banned ?? []).map((e: any) => ({
      uuid: e.uuid ?? "", name: e.name ?? "",
      created: e.created ?? "", source: e.source ?? "",
      expires: e.expires ?? "", reason: e.reason ?? "",
    })),
    bannedIps: (r.bannedIps ?? []).map((e: any) => ({
      ip: e.ip ?? "",
      created: e.created ?? "", source: e.source ?? "",
      expires: e.expires ?? "", reason: e.reason ?? "",
    })),
    online: (r.online ?? []) as string[],
    whitelistEnforced: !!r.whitelistEnforced,
    running: !!r.running,
    // Carried separately from the names because it can exceed them: a server may
    // truncate its own list (ADR-0048). grpc-gateway omits zero/false, so an absent
    // count stays unknown here rather than turning into a fabricated "0 online".
    onlineCount: num(r.onlineCount),
    onlineCountKnown: !!r.onlineCountKnown,
  };
}

export async function getServerPlayers(id: string, caller: CallerCtx): Promise<PlayerLists> {
  return toPlayerLists(await cp(`/v1/servers/${encodeURIComponent(id)}/players`, undefined, caller));
}
export async function setWhitelistEntry(id: string, name: string, allowed: boolean, caller: CallerCtx): Promise<PlayerLists> {
  return toPlayerLists(await cp(`/v1/servers/${encodeURIComponent(id)}:set-whitelist-entry`, { method: "POST", body: JSON.stringify({ name, allowed }) }, caller));
}
export async function setOpEntry(id: string, name: string, op: boolean, caller: CallerCtx): Promise<PlayerLists> {
  return toPlayerLists(await cp(`/v1/servers/${encodeURIComponent(id)}:set-op-entry`, { method: "POST", body: JSON.stringify({ name, op }) }, caller));
}
export async function setBanEntry(id: string, name: string, banned: boolean, reason: string, caller: CallerCtx): Promise<PlayerLists> {
  return toPlayerLists(await cp(`/v1/servers/${encodeURIComponent(id)}:set-ban-entry`, { method: "POST", body: JSON.stringify({ name, banned, reason }) }, caller));
}
export async function setIpBanEntry(id: string, ip: string, banned: boolean, reason: string, caller: CallerCtx): Promise<PlayerLists> {
  return toPlayerLists(await cp(`/v1/servers/${encodeURIComponent(id)}:set-ip-ban-entry`, { method: "POST", body: JSON.stringify({ ip, banned, reason }) }, caller));
}
export async function setWhitelistEnforced(id: string, enforced: boolean, caller: CallerCtx): Promise<PlayerLists> {
  return toPlayerLists(await cp(`/v1/servers/${encodeURIComponent(id)}:set-whitelist-enforced`, { method: "POST", body: JSON.stringify({ enforced }) }, caller));
}
export async function kickPlayer(id: string, name: string, reason: string, caller: CallerCtx): Promise<PlayerLists> {
  return toPlayerLists(await cp(`/v1/servers/${encodeURIComponent(id)}:kick-player`, { method: "POST", body: JSON.stringify({ name, reason }) }, caller));
}

// Catalog (Modrinth / CurseForge proxy on the control-plane)
export type ModpackHit = {
  platform: string; id: string; slug: string; name: string;
  iconUrl?: string; description?: string; downloads: number;
};
export type PackVersion = { id: string; name: string; mcVersion: string; loader: string };
export type ProjectHit = {
  platform: string; id: string; slug: string; name: string; iconUrl?: string; description?: string;
  // Set by browse only: this project is installed on at least the threshold
  // number of distinct servers here. A bool by design — see ProjectHit in the
  // proto for why no count crosses the wire.
  usedHere?: boolean;
};
export type ServerMod = {
  source: string; projectId: string; name: string; versionSpec: string;
  // The pinned build's version number / CF file name, recorded when the pin
  // was set; "" when none was (unpinned, or pinned before this existed).
  versionLabel?: string;
  // Last compatibility verdict for this entry, if it was ever checked. ""
  // (never checked) round-trips as undefined, not a falsy empty string.
  installState?: string;
  // Unix seconds of that verdict. 0 (never checked) round-trips as undefined
  // — the panel renders this as an age, so a real 0 would misread as "just
  // checked" instead of "never".
  checkedAtUnix?: number;
};

export async function searchModpacks(query: string, platform: string): Promise<ModpackHit[]> {
  const r = await cp(`/v1/catalog/modpacks?query=${encodeURIComponent(query)}&platform=${encodeURIComponent(platform)}`);
  return (r.hits ?? []).map((h: any) => ({
    platform: h.platform, id: h.id, slug: h.slug, name: h.name,
    iconUrl: h.iconUrl, description: h.description, downloads: num(h.downloads),
  }));
}
export async function getModpackVersions(platform: string, project: string): Promise<PackVersion[]> {
  const r = await cp(`/v1/catalog/modpacks/${encodeURIComponent(platform)}/${encodeURIComponent(project)}/versions`);
  return (r.versions ?? []).map((v: any) => ({ id: v.id, name: v.name, mcVersion: v.mcVersion ?? "", loader: v.loader ?? "" }));
}
// degraded: the upstream search index was down and the hits come from the
// exact-slug fallback alone — a partial answer the UI has to label.
export async function searchProjects(query: string, platform: string, serverType: string, mcVersion: string): Promise<{ hits: ProjectHit[]; degraded: boolean }> {
  const r = await cp(`/v1/catalog/projects?query=${encodeURIComponent(query)}&platform=${encodeURIComponent(platform)}&server_type=${encodeURIComponent(serverType)}&mc_version=${encodeURIComponent(mcVersion)}`);
  return {
    hits: (r.hits ?? []).map((h: any) => ({
      platform: h.platform, id: h.id, slug: h.slug, name: h.name, iconUrl: h.iconUrl, description: h.description,
    })),
    degraded: r.searchDegraded === true,
  };
}
// Browse: no text query, most downloaded first. Unlike searchProjects there is
// no degraded mode — with no name to probe, a dead index simply has nothing to
// show.
export async function browseProjects(category: string, platform: string, serverType: string, mcVersion: string): Promise<{ hits: ProjectHit[] }> {
  const r = await cp(`/v1/catalog/projects/browse?category=${encodeURIComponent(category)}&platform=${encodeURIComponent(platform)}&server_type=${encodeURIComponent(serverType)}&mc_version=${encodeURIComponent(mcVersion)}`);
  return {
    hits: (r.hits ?? []).map((h: any) => ({
      platform: h.platform, id: h.id, slug: h.slug, name: h.name,
      iconUrl: h.iconUrl, description: h.description, usedHere: h.usedHere === true,
    })),
  };
}
// Live Minecraft release list (Mojang manifest proxy on the control-plane).
// Unscoped, like the catalog endpoints. Backs the version dropdown so it stays
// fresh without hand-edits; callers fall back to FALLBACK_VERSIONS on failure.
export async function getMinecraftVersions(): Promise<{ versions: string[]; latest: string }> {
  const r = await cp(`/v1/minecraft/versions`);
  return { versions: (r.versions ?? []) as string[], latest: (r.latest ?? "") as string };
}

export async function listServerMods(id: string, caller: CallerCtx): Promise<ServerMod[]> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/mods`, undefined, caller);
  return (r.mods ?? []).map((m: any) => ({
    source: m.source, projectId: m.projectId, name: m.name ?? "", versionSpec: m.versionSpec ?? "",
    // "" (none recorded) round-trips as undefined, like installState below.
    versionLabel: m.versionLabel || undefined,
    installState: m.installState || undefined,
    // m.checkedAtUnix is an int64 and travels the wire as a STRING (e.g.
    // "0"), which is truthy in JS — `m.checkedAtUnix ? ... : undefined` would
    // let "0" through as a real timestamp. Convert first, then test falsiness
    // on the number.
    checkedAtUnix: Number(m.checkedAtUnix) || undefined,
  }));
}
// One build of a catalog project this server can pin. id goes into
// addServerMod's versionSpec; number is the author's version string. type is
// "release" | "beta" | "alpha", or "" when the upstream states none.
// publishedUnix is 0 when unknown.
export type ModVersion = { id: string; number: string; type: string; publishedUnix: number };
// partial: the upstream has more builds for this server than were read
// (CurseForge pages its files) — the list is the newest part only.
export async function listModVersions(id: string, source: string, projectId: string, caller: CallerCtx): Promise<{ versions: ModVersion[]; partial: boolean }> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/mods/versions?source=${encodeURIComponent(source)}&project_id=${encodeURIComponent(projectId)}`, undefined, caller);
  return {
    versions: (r.versions ?? []).map((v: any) => ({
      id: v.id, number: v.number ?? "", type: v.versionType ?? "",
      // int64 travels as a string (see listServerMods above)
      publishedUnix: Number(v.publishedUnix) || 0,
    })),
    partial: r.partial === true,
  };
}
export async function addServerMod(id: string, mod: { source: string; projectId: string; name?: string; versionSpec?: string }, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/mods`, { method: "POST", body: JSON.stringify(mod) }, caller);
}
export async function removeServerMod(id: string, source: string, projectId: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/servers/${encodeURIComponent(id)}/mods:remove`, { method: "POST", body: JSON.stringify({ source, projectId }) }, caller);
}
export async function retryInstall(id: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:retry-install`, { method: "POST", body: "{}" }, caller, LONG_OP_TIMEOUT_MS));
}

// Sub-user / multi-account endpoints. Every call passes BOTH account (active accountId)
// and userId so the backend gates (owner-check on invite/member ops) get x-user-id.
// frozen mirrors accounts.frozen_at (admin-ops, slice 3, Task 6): true when
// an admin has suspended the account. The dashboard shows only this boolean —
// the internal freeze reason is never sent to the owner.
export type AccountMembership = { accountId: string; name: string; role: string; frozen: boolean };
// serverIds is the per-server scope of a "limited" member (ADR-0077); empty
// for owner/member, who reach the whole account. grpc-gateway omits the field
// entirely (not an empty array) when the scope is empty — read it
// defensively (`?? []`) at every call site, never assume it's present.
// accountHolder: this is the member's home account — the API refuses to remove
// or demote them here (ADR-0085).
export type Member = { userId: string; email: string; role: string; serverIds: string[]; accountHolder?: boolean };
export type Invite = { token: string; email: string; role: string; serverIds: string[] };

export async function listMyAccounts(caller: CallerCtx): Promise<AccountMembership[]> {
  const r = await cp("/v1/my-accounts", undefined, caller);
  return (r.accounts ?? []).map((a: any) => ({ accountId: a.accountId, name: a.name ?? "", role: a.role ?? "", frozen: !!a.frozen }));
}
// Membership changes on the active account, newest first (owner-only,
// migration 0086). Emails are resolved by the API at read time and are ""
// for a user who no longer exists. action: member.remove | member.role |
// member.join | member.servers.
export type AccountAuditEntry = {
  actorUserId: string;
  actorEmail: string;
  actorKind: string;
  action: string;
  targetUserId: string;
  targetEmail: string;
  detail: string;
  createdAt: string;
};
export async function listAccountAudit(caller: CallerCtx, limit = 50): Promise<AccountAuditEntry[]> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/audit?limit=${limit}`, undefined, caller);
  return (r.entries ?? []).map((e: any) => ({
    actorUserId: e.actorUserId ?? "",
    actorEmail: e.actorEmail ?? "",
    actorKind: e.actorKind ?? "",
    action: e.action ?? "",
    targetUserId: e.targetUserId ?? "",
    targetEmail: e.targetEmail ?? "",
    detail: e.detail ?? "",
    createdAt: e.createdAt ?? "",
  }));
}
export async function listMembers(caller: CallerCtx): Promise<Member[]> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/members`, undefined, caller);
  return (r.members ?? []).map((m: any) => ({ userId: m.userId, email: m.email ?? "", role: m.role ?? "", serverIds: m.serverIds ?? [], accountHolder: !!m.accountHolder }));
}
export async function createInvite(caller: CallerCtx, email: string, role: string, serverIds: string[] = []): Promise<{ token: string }> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/invites`, { method: "POST", body: JSON.stringify({ email, role, server_ids: serverIds }) }, caller);
  return { token: r.token };
}
export async function removeMember(caller: CallerCtx, targetUserId: string): Promise<void> {
  await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/members/${encodeURIComponent(targetUserId)}`, { method: "DELETE" }, caller);
}
export async function setMemberRole(caller: CallerCtx, targetUserId: string, role: string): Promise<void> {
  await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/members/${encodeURIComponent(targetUserId)}:set-role`, { method: "POST", body: JSON.stringify({ role }) }, caller);
}
// Full replacement of a "limited" member's per-server scope (ADR-0077).
// Owner-only server-side; the API refuses a target whose role isn't
// "limited" with FailedPrecondition. An empty serverIds array is a valid
// replacement (clears the scope, not a no-op).
export async function setMemberServers(caller: CallerCtx, targetUserId: string, serverIds: string[]): Promise<void> {
  await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/members/${encodeURIComponent(targetUserId)}:set-servers`, { method: "POST", body: JSON.stringify({ server_ids: serverIds }) }, caller);
}
export async function listInvites(caller: CallerCtx): Promise<Invite[]> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/invites`, undefined, caller);
  return (r.invites ?? []).map((i: any) => ({ token: i.token, email: i.email ?? "", role: i.role ?? "", serverIds: i.serverIds ?? [] }));
}
export async function revokeInvite(caller: CallerCtx, token: string): Promise<void> {
  await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/invites/${encodeURIComponent(token)}`, { method: "DELETE" }, caller);
}
export async function acceptInvite(caller: CallerCtx, token: string): Promise<{ accountId: string; role: string }> {
  const r = await cp(`/v1/invites:accept`, { method: "POST", body: JSON.stringify({ token }) }, caller);
  return { accountId: r.accountId, role: r.role ?? "" };
}

// API key management. Account-scoped: owner issues/revokes keys for their account.
export type ApiKey = {
  id: string; name: string; prefix: string; scopes: string[];
  createdAtUnix: number; lastUsedAtUnix: number; revoked: boolean;
};

export async function listApiKeys(caller: CallerCtx): Promise<ApiKey[]> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/api-keys`, undefined, caller);
  return (r.keys ?? []).map((k: any) => ({
    id: k.id, name: k.name, prefix: k.prefix, scopes: k.scopes ?? [],
    createdAtUnix: num(k.createdAtUnix), lastUsedAtUnix: num(k.lastUsedAtUnix), revoked: !!k.revoked,
  }));
}
export async function createApiKey(caller: CallerCtx, name: string, scopes: string[]): Promise<{ secret: string; key: ApiKey }> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/api-keys`, { method: "POST", body: JSON.stringify({ name, scopes }) }, caller);
  return {
    secret: r.secret,
    key: { id: r.key.id, name: r.key.name, prefix: r.key.prefix, scopes: r.key.scopes ?? [], createdAtUnix: 0, lastUsedAtUnix: 0, revoked: false },
  };
}
export async function revokeApiKey(caller: CallerCtx, id: string): Promise<void> {
  await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/api-keys/${encodeURIComponent(id)}`, { method: "DELETE" }, caller);
}

// Device-flow approval. Owner-only: mints a CLI API key and binds it to the
// waiting device_code identified by `userCode`. Called by the panel /cli-auth page.
export async function approveDeviceCode(caller: CallerCtx, userCode: string): Promise<void> {
  await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/device-grants:approve`, {
    method: "POST",
    body: JSON.stringify({ accountId: caller.account, userCode }),
  }, caller);
}

// App sign-in (ADR-0084): a third-party launcher's device grant, distinct from
// the CLI's account-scoped device-grants above. These RPCs are SESSION-only —
// the API's requireSessionUser refuses any declared actor kind (ttk_ keys and
// tta_ app tokens alike) and gates on x-user-id alone, not on an account role,
// so any signed-in member (not just the owner) may look up, approve or deny
// their own consent. `cp`
// isn't generic (see its signature above); responses are read field-by-field
// and defaulted rather than cast, matching every other helper in this file.
export interface DeviceGrant { clientId: string; clientName: string; homepageUrl: string; scopes: string[] }
export async function getDeviceGrant(caller: CallerCtx, code: string): Promise<DeviceGrant> {
  const r = await cp(`/v1/me/device-grants/${encodeURIComponent(code)}`, undefined, caller);
  return { clientId: r.clientId ?? "", clientName: r.clientName ?? "", homepageUrl: r.homepageUrl ?? "", scopes: r.scopes ?? [] };
}
export async function approveAppDeviceCode(caller: CallerCtx, code: string): Promise<void> {
  await cp(`/v1/me/device-grants/${encodeURIComponent(code)}:approve`, { method: "POST", body: JSON.stringify({}) }, caller);
}
export async function denyDeviceCode(caller: CallerCtx, code: string): Promise<void> {
  await cp(`/v1/me/device-grants/${encodeURIComponent(code)}:deny`, { method: "POST", body: JSON.stringify({}) }, caller);
}
// createdAtUnix/lastUsedAtUnix stay strings end-to-end (proto3 int64 -> JSON
// string, see the `num()` helper above) since ConnectedApps only ever formats
// them as dates/"Never used" — never arithmetic — so no precision is at risk
// and no silent truncation is possible.
export interface AppTokenInfo { id: string; clientId: string; clientName: string; prefix: string; scopes: string[]; createdAtUnix: string; lastUsedAtUnix: string }
export async function listAppTokens(caller: CallerCtx): Promise<AppTokenInfo[]> {
  const r = await cp(`/v1/me/app-tokens`, undefined, caller);
  return (r.tokens ?? []).map((t: any) => ({
    id: t.id, clientId: t.clientId ?? "", clientName: t.clientName ?? "", prefix: t.prefix ?? "",
    scopes: t.scopes ?? [], createdAtUnix: String(t.createdAtUnix ?? "0"), lastUsedAtUnix: String(t.lastUsedAtUnix ?? "0"),
  }));
}
export async function revokeAppToken(caller: CallerCtx, id: string): Promise<void> {
  await cp(`/v1/me/app-tokens/${encodeURIComponent(id)}`, { method: "DELETE" }, caller);
}

// Admin endpoints. Trusted-gateway: same x-api-key, and the API verifies the
// caller's DB role via x-user-id (the ACTING user, not an account match — see
// requirePlatformRank in internal/api/platformrole.go) — so every admin helper
// forwards the caller's own session account AND user id. Two platform ranks
// read these RPCs: twelve of the helpers below (the read-only Admin* RPCs —
// AdminGetStats, AdminListAccounts, AdminListServers, AdminListPromos,
// AdminListNodes, AdminFleetSpend, AdminAnalytics, AdminGetServer,
// AdminServerTimeline, AdminServerMetrics, AdminGetServerLogs,
// AdminListContributions — gated `requireStaff` server-side) accept a `staff`
// caller as well as `admin`; the panel gates their pages/actions with
// `requireStaff` to match. Every mutating helper here stays `admin`-only, gated
// with `requireAdmin` on both sides, as defense-in-depth.
// proto3 JSON encodes int64 fields as STRINGS — coerce via num() everywhere.
export type AdminStats = {
  usersTotal: number; usersNew: number; serversTotal: number;
  serversByState: Record<string, number>;
  topupMicros: number; chargeMicros: number; days: number;
};
export type AdminAccount = {
  accountId: string; email: string; balanceMicros: number; serversCount: number; createdAt?: string;
  emailVerified: boolean;
  // frozen mirrors accounts.frozen_at (admin-ops, slice 3, Task 6); frozenReason
  // is the operator-entered note (admin-only — never sent to the owner, see
  // AccountMembership.frozen in the owner-facing listMyAccounts below).
  frozen: boolean; frozenReason: string;
};
export type AdminServer = {
  server: Server; ownerEmail: string;
  tps: number; mspt: number; players: number; live: boolean; statsTs?: string;
  // See ServerMetrics.tpsSource — same always-present wire value, same
  // hasTPSReading() gate. Surfaced in the admin table too, so the fleet view
  // doesn't silently mix a measured TPS, a core-reported one, and an
  // unmeasured 0.0 as if they were the same kind of number.
  tpsSource?: TPSSourceWire;
  // targetTps/msptP95/tickStatus — see ServerMetrics for the field meaning
  // and the "0/"" IS the absence signal" convention (honest-tick-metrics
  // Task 4). Optional like tpsSource, for the same fixture-compat reason.
  targetTps?: number;
  msptP95?: number;
  tickStatus?: string;
};
export type TimelineEntry = { ts: string; source: "system" | "user"; kind: string; detail: string; actor: string };

export async function adminGetStats(caller: CallerCtx, days = 30): Promise<AdminStats> {
  const r = await cp(`/v1/admin/stats?days=${days}`, undefined, caller);
  const states: Record<string, number> = {};
  for (const [k, v] of Object.entries(r.serversByState ?? {})) states[k] = num(v);
  return {
    usersTotal: num(r.usersTotal), usersNew: num(r.usersNew), serversTotal: num(r.serversTotal),
    serversByState: states, topupMicros: num(r.topupMicros), chargeMicros: num(r.chargeMicros), days: num(r.days),
  };
}

export async function adminListAccounts(caller: CallerCtx): Promise<AdminAccount[]> {
  return ((await cp(`/v1/admin/accounts`, undefined, caller)).accounts ?? []).map((a: any) => ({
    accountId: a.accountId, email: a.email ?? "", balanceMicros: num(a.balanceMicros),
    serversCount: num(a.serversCount), createdAt: a.createdAt, emailVerified: !!a.emailVerified,
    frozen: !!a.frozen, frozenReason: a.frozenReason ?? "",
  }));
}

export async function adminListServers(caller: CallerCtx): Promise<AdminServer[]> {
  return ((await cp(`/v1/admin/servers`, undefined, caller)).servers ?? []).map((x: any) => ({
    server: toServer(x.server), ownerEmail: x.ownerEmail ?? "",
    tps: num(x.tps), mspt: num(x.mspt), players: num(x.players), live: !!x.live, statsTs: x.statsTs,
    tpsSource: x.tpsSource,
    targetTps: num(x.targetTps), msptP95: num(x.msptP95), tickStatus: x.tickStatus ?? "",
  }));
}

// Admin forensics — single-server drill-down (Task 4 REST routes). All scoped
// via x-account-id = the admin's own session account; the API does the
// role/ownership check server-side (admins may read any account's server).
export async function adminGetServer(id: string, caller: CallerCtx): Promise<AdminServer> {
  const x = await cp(`/v1/admin/servers/${encodeURIComponent(id)}`, undefined, caller);
  return {
    server: toServer(x.server), ownerEmail: x.ownerEmail ?? "",
    tps: num(x.tps), mspt: num(x.mspt), players: num(x.players), live: !!x.live, statsTs: x.statsTs,
    // AdminGetServer fills tps_source (internal/api/admin_forensics.go) exactly
    // like AdminListServers above. Dropping it here left the detail page unable
    // to tell an unmeasured 0 from a core-reported zero, so it printed one.
    tpsSource: x.tpsSource,
    targetTps: num(x.targetTps), msptP95: num(x.msptP95), tickStatus: x.tickStatus ?? "",
  };
}

export async function adminServerTimeline(id: string, caller: CallerCtx, limit = 100): Promise<TimelineEntry[]> {
  const r = await cp(`/v1/admin/servers/${encodeURIComponent(id)}/timeline?limit=${limit}`, undefined, caller);
  return (r.entries ?? []).map((e: any) => ({
    ts: e.ts ?? "", source: e.source === "user" ? "user" : "system",
    kind: e.kind ?? "", detail: e.detail ?? "", actor: e.actor ?? "",
  }));
}

export async function adminServerMetrics(id: string, caller: CallerCtx): Promise<ServerMetrics> {
  return toMetrics(await cp(`/v1/admin/servers/${encodeURIComponent(id)}/metrics`, undefined, caller));
}

export async function adminGetServerLogs(id: string, cursor: string, caller: CallerCtx): Promise<{ lines: string[]; cursor: string; containerMissing: boolean }> {
  const q = cursor ? `?cursor=${encodeURIComponent(cursor)}` : "";
  const r = await cp(`/v1/admin/servers/${encodeURIComponent(id)}/logs${q}`, undefined, caller);
  return { lines: r.lines ?? [], cursor: r.cursor ?? "", containerMissing: !!r.containerMissing };
}

// Partner discount (ADR-0076): discountBps/discountUntil/discountNote are the
// backend's EFFECTIVE discount — the API already zeroes discountBps once
// discountUntil passes, so the panel never re-derives "is this still active"
// from a client-side clock comparison. discountUntil is only ever present
// while the discount is active (RFC3339 string); discountNote is the
// admin-set free-text reason, absent when none was set.
export type AccountLimits = { maxRamMb: number; maxServers: number; discountBps: number; discountUntil?: string; discountNote?: string };
export async function getAccountLimits(caller: CallerCtx): Promise<AccountLimits> {
  const r = await cp(`/v1/accounts/${encodeURIComponent(caller.account)}/limits`, undefined, caller);
  return {
    maxRamMb: num(r.maxRamMb), maxServers: num(r.maxServers),
    discountBps: num(r.discountBps), discountUntil: r.discountUntil || undefined, discountNote: r.discountNote || undefined,
  };
}

export async function adminSetAccountMaxRam(accountId: string, maxRamMb: number, caller: CallerCtx): Promise<{ maxRamMb: number }> {
  const r = await cp(`/v1/admin/accounts/${encodeURIComponent(accountId)}/max-ram`, {
    method: "POST", body: JSON.stringify({ maxRamMb }),
  }, caller);
  return { maxRamMb: num(r.maxRamMb) };
}

// AdminSetAccountMaxServers (final review #3, 2026-08-16): mirrors
// adminSetAccountMaxRam above — the per-account server-count cap override
// had a reader (getCapacity's maxServersPerAccount) but no writer anywhere
// in the panel.
export async function adminSetAccountMaxServers(accountId: string, maxServers: number, caller: CallerCtx): Promise<{ maxServers: number }> {
  const r = await cp(`/v1/admin/accounts/${encodeURIComponent(accountId)}/max-servers`, {
    method: "POST", body: JSON.stringify({ maxServers }),
  }, caller);
  return { maxServers: num(r.maxServers) };
}

// AdminSetAccountDiscount (ADR-0076): discountBps 0 clears; discountUntil is
// an RFC3339 string, required by the API when discountBps > 0.
export async function adminSetAccountDiscount(accountId: string, discountBps: number, discountUntil: string | undefined, note: string, caller: CallerCtx): Promise<{ discountBps: number; discountUntil?: string; discountNote?: string }> {
  const r = await cp(`/v1/admin/accounts/${encodeURIComponent(accountId)}/discount`, {
    method: "POST", body: JSON.stringify({ discountBps, discountUntil, note }),
  }, caller);
  return { discountBps: num(r.discountBps), discountUntil: r.discountUntil || undefined, discountNote: r.discountNote || undefined };
}

export async function adminAdjustWallet(accountId: string, amountMicros: number, reason: string, adminEmail: string, caller: CallerCtx): Promise<Wallet> {
  return toWallet(await cp(`/v1/admin/accounts/${encodeURIComponent(accountId)}/wallet:adjust`, {
    method: "POST", body: JSON.stringify({ amountMicros, reason, adminEmail }),
  }, caller));
}

export async function adminSetServerDiskQuota(serverId: string, quotaMb: number, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/admin/servers/${encodeURIComponent(serverId)}/disk-quota`, {
    method: "POST", body: JSON.stringify({ quotaMb }),
  }, caller));
}

// Admin ops (slice 3, Task 7): server power/resize/plan/version overrides +
// account freeze. Same trusted-gateway convention as the rest of this admin
// block — adminAccountId is the ADMIN's own session account (role verified
// server-side), not the target server's owner.
export async function adminResizeServerRam(serverId: string, ramMb: number, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/admin/servers/${encodeURIComponent(serverId)}:resize-ram`, {
    method: "POST", body: JSON.stringify({ ramMb }),
  }, caller, LONG_OP_TIMEOUT_MS));
}
export async function adminServerPower(serverId: string, action: "start" | "stop" | "restart", caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/admin/servers/${encodeURIComponent(serverId)}:power`, {
    method: "POST", body: JSON.stringify({ action }),
  }, caller));
}
export async function adminSetServerPlan(serverId: string, plan: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/admin/servers/${encodeURIComponent(serverId)}:set-plan`, {
    method: "POST", body: JSON.stringify({ plan }),
  }, caller));
}
export async function adminSetServerVersion(serverId: string, type: string, version: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/admin/servers/${encodeURIComponent(serverId)}:set-version`, {
    method: "POST", body: JSON.stringify({ type, version }),
  }, caller, LONG_OP_TIMEOUT_MS));
}
// serversStopped is int32 in proto (AdminSetAccountFrozenResponse) — grpc-gateway
// emits it as a JSON number, but num() coerces defensively like every other
// int field in this file (cheap insurance against a future int64 widening).
export async function adminSetAccountFrozen(accountId: string, frozen: boolean, reason: string, caller: CallerCtx): Promise<{ frozen: boolean; serversStopped: number }> {
  const r = await cp(`/v1/admin/accounts/${encodeURIComponent(accountId)}:set-frozen`, {
    method: "POST", body: JSON.stringify({ frozen, reason }),
  }, caller);
  return { frozen: !!r.frozen, serversStopped: num(r.serversStopped) };
}

export type AdminPromo = { code: string; amountMicros: number; source: string; maxUses: number; used: number; expiresAtUnix: number; createdAtUnix: number; disabled: boolean };
export async function adminListPromos(caller: CallerCtx): Promise<AdminPromo[]> {
  const r = await cp(`/v1/admin/promos`, undefined, caller);
  return (r.promos ?? []).map((p: any) => ({
    code: p.code, amountMicros: num(p.amountMicros), source: p.source, maxUses: num(p.maxUses),
    used: num(p.used), expiresAtUnix: num(p.expiresAtUnix), createdAtUnix: num(p.createdAtUnix),
    disabled: !!p.disabled,
  }));
}
export async function adminCreatePromo(code: string, amountMicros: number, source: string, maxUses: number, expiresAtUnix: number, caller: CallerCtx): Promise<void> {
  await cp(`/v1/admin/promos`, { method: "POST", body: JSON.stringify({ code, amountMicros, source, maxUses, expiresAtUnix }) }, caller);
}
export async function adminDisablePromo(code: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/admin/promos/${encodeURIComponent(code)}:disable`, { method: "POST" }, caller);
}
export async function adminDeletePromo(code: string, caller: CallerCtx): Promise<void> {
  await cp(`/v1/admin/promos/${encodeURIComponent(code)}`, { method: "DELETE" }, caller);
}

// Admin contribution review queue (Task 9): the pending queue plus the
// program's monthly ceiling, so the reviewer can see remaining headroom
// BEFORE deciding — mirrors internal/api/contribution_admin.go's
// AdminListContributions. accountId is populated on THIS listing only
// (Contribution.account_id proto comment), unlike the owner-side
// listContributions/Contribution type above.
export type AdminContributionQueue = {
  contributions: (Contribution & { accountId: string })[];
  programCapMicros: number;
  programUsedMicros: number;
  // Every submission belonging to the accounts in `contributions` (the queued
  // rows themselves included), flat, each carrying its accountId so the page
  // can group it. The server reads this for every queued account and hard-fails
  // rather than returning a partial list, so an account absent from here really
  // has nothing else on file — that is what makes the panel's "None" honest.
  accountHistory: (Contribution & { accountId: string })[];
};
export async function adminListContributions(caller: CallerCtx): Promise<AdminContributionQueue> {
  const r = await cp(`/v1/admin/contributions?limit=100`, undefined, caller);
  const toAdminContribution = (c: Record<string, unknown>) => ({
    id: String(c.id ?? ""), kind: String(c.kind ?? ""), url: String(c.url ?? ""), note: String(c.note ?? ""),
    status: String(c.status ?? ""), rewardMicros: num(c.rewardMicros), rejectReason: String(c.rejectReason ?? ""),
    createdAtUnix: num(c.createdAtUnix), accountId: String(c.accountId ?? ""),
  });
  return {
    contributions: (r.contributions ?? []).map(toAdminContribution),
    accountHistory: (r.accountHistory ?? []).map(toAdminContribution),
    // programCapMicros < 0 passes through AS-IS (never clamped here) — same
    // sentinel convention as EarnStatus.accountCapMicros: it means the
    // program is switched off, not a $0 (or negative) budget. The caller
    // must render it in words, never as arithmetic with programUsedMicros.
    programCapMicros: num(r.programCapMicros), programUsedMicros: num(r.programUsedMicros),
  };
}
// approve: true credits the wallet for rewardMicros (0 = use the amount the
// submission reserved at accept time — AdminReviewContributionRequest's own
// sentinel, internal/api/contribution_admin.go); approve: false requires a
// non-empty reason. The server bounds an approval by the ROW's own
// reward_micros (what the program/account caps admitted at submission time)
// and by nothing else — the live tariff is not consulted in either direction,
// so a rate cut after acceptance cannot shrink the payout. See that file's
// AdminReviewContribution comment for why.
export async function adminReviewContribution(caller: CallerCtx, id: string, approve: boolean, rewardMicros: number, reason: string): Promise<void> {
  await cp(`/v1/admin/contributions/${encodeURIComponent(id)}:review`, { method: "POST", body: JSON.stringify({ id, approve, rewardMicros, reason }) }, caller);
}

// Admin growth-dashboard analytics (admin analytics, slice 4, Task 3). `day` is
// a plain "YYYY-MM-DD" string (already UTC-bucketed server-side, see
// internal/api/admin_analytics.go's dayPointsFromMicros/dayPointsFromCounts) —
// passed through unchanged, never re-parsed as a Date here (that would risk a
// local-timezone shift turning e.g. "2026-07-01" into a different day).
export type DayPoint = { day: string; micros: number; count: number };
export type PayingRow = { accountId: string; email: string; topupMicros: number; spendMicros: number };
export type AdminAnalytics = {
  revenueByDay: DayPoint[];
  chargesByDay: DayPoint[];
  signupsByDay: DayPoint[];
  signupSources: { source: string; count: number }[];
  paying: PayingRow[];
  topSpenders: PayingRow[];
  freeActive: number;
  freeWaitlist: number;
  freeUsedNowPaying: number;
  days: number;
};

function toDayPoints(rows: any[]): DayPoint[] {
  return (rows ?? []).map((r: any) => ({ day: r.day, micros: num(r.micros), count: num(r.count) }));
}
function toPayingRows(rows: any[]): PayingRow[] {
  return (rows ?? []).map((r: any) => ({
    accountId: r.accountId, email: r.email ?? "", topupMicros: num(r.topupMicros), spendMicros: num(r.spendMicros),
  }));
}

export async function adminAnalytics(caller: CallerCtx, days = 30): Promise<AdminAnalytics> {
  const r = await cp(`/v1/admin/analytics?days=${days}`, undefined, caller);
  return {
    revenueByDay: toDayPoints(r.revenueByDay),
    chargesByDay: toDayPoints(r.chargesByDay),
    signupsByDay: toDayPoints(r.signupsByDay),
    signupSources: (r.signupSources ?? []).map((s: any) => ({ source: s.source ?? "", count: num(s.count) })),
    paying: toPayingRows(r.paying),
    topSpenders: toPayingRows(r.topSpenders),
    freeActive: num(r.freeActive),
    freeWaitlist: num(r.freeWaitlist),
    freeUsedNowPaying: num(r.freeUsedNowPaying),
    days: num(r.days),
  };
}

// ── Admin analytics v2 (overview / activity / cohorts) ─────────────────────
// Staff-readable. from/to are inclusive UTC days "YYYY-MM-DD"; empty → the
// server's default (last 30 days). The server echoes the resolved range — draw
// that, not what was asked for. Ledger amounts keep the raw ledger sign
// (charges, clawbacks and refunds negative). Category / metric / type names:
// see the AdminAnalyticsOverviewRequest comment in controlplane.proto.
export type AnalyticsRangeParams = { from?: string; to?: string };
export type AnalyticsAmount = { category: string; micros: number; count: number };
export type AnalyticsTotals = {
  ledger: AnalyticsAmount[];
  counts: { metric: string; count: number }[];
  payers: number; firstPayers: number; billedAccounts: number; billedServers: number;
};
export type AnalyticsSeriesPoint = { bucket: string; metric: string; value: number; count: number };
export type AnalyticsRosterRow = {
  accountId: string; email: string; createdAt?: string;
  paidMicros: number; creditMicros: number; spendMicros: number; firstPaidAt?: string;
};
export type AnalyticsOverview = {
  from: string; to: string; bucket: "day" | "week"; prevFrom: string; prevTo: string;
  current: AnalyticsTotals; previous: AnalyticsTotals;
  ledgerSeries: AnalyticsSeriesPoint[]; countSeries: AnalyticsSeriesPoint[];
  topPaid: AnalyticsRosterRow[]; topSpend: AnalyticsRosterRow[];
  coverage: { ledgerSince?: string; accountsSince?: string; serverCreateSince?: string; serverEventsSince?: string };
};
export type AnalyticsActivityEvent = {
  ts: string; type: string; accountId: string; email: string; serverId: string; hostname: string;
  amountMicros: number; detail: string; ref: string;
};
export type AnalyticsActivity = {
  from: string; to: string; events: AnalyticsActivityEvent[];
  typeCounts: { metric: string; count: number }[];
  hasMore: boolean; limit: number; offset: number;
};
export type AnalyticsCohortRow = {
  key: string; signups: number; createdServer: number; billedUsage: number; paid: number;
  paidMicros: number; medianDaysToPay?: number;
};
export type AnalyticsCohorts = {
  from: string; to: string; byWeek: AnalyticsCohortRow[]; bySource: AnalyticsCohortRow[]; byUtm: AnalyticsCohortRow[];
};

function rangeQuery(p: AnalyticsRangeParams): URLSearchParams {
  const q = new URLSearchParams();
  if (p.from) q.set("from", p.from);
  if (p.to) q.set("to", p.to);
  return q;
}
function toTotals(r: any): AnalyticsTotals {
  return {
    ledger: (r?.ledger ?? []).map((a: any) => ({ category: a.category ?? "", micros: num(a.micros), count: num(a.count) })),
    counts: (r?.counts ?? []).map((c: any) => ({ metric: c.metric ?? "", count: num(c.count) })),
    payers: num(r?.payers), firstPayers: num(r?.firstPayers),
    billedAccounts: num(r?.billedAccounts), billedServers: num(r?.billedServers),
  };
}
function toSeries(rows: any[]): AnalyticsSeriesPoint[] {
  return (rows ?? []).map((p: any) => ({ bucket: p.bucket, metric: p.metric ?? "", value: num(p.value), count: num(p.count) }));
}
function toRoster(rows: any[]): AnalyticsRosterRow[] {
  return (rows ?? []).map((r: any) => ({
    accountId: r.accountId, email: r.email ?? "", createdAt: r.createdAt,
    paidMicros: num(r.paidMicros), creditMicros: num(r.creditMicros), spendMicros: num(r.spendMicros),
    firstPaidAt: r.firstPaidAt,
  }));
}
function toCohortRows(rows: any[]): AnalyticsCohortRow[] {
  return (rows ?? []).map((r: any) => ({
    key: r.key ?? "", signups: num(r.signups), createdServer: num(r.createdServer),
    billedUsage: num(r.billedUsage), paid: num(r.paid), paidMicros: num(r.paidMicros),
    medianDaysToPay: r.medianDaysToPay == null ? undefined : Number(r.medianDaysToPay),
  }));
}

export async function adminAnalyticsOverview(
  caller: CallerCtx, p: AnalyticsRangeParams & { bucket?: "day" | "week" } = {},
): Promise<AnalyticsOverview> {
  const q = rangeQuery(p);
  if (p.bucket) q.set("bucket", p.bucket);
  const r = await cp(`/v1/admin/analytics/overview?${q}`, undefined, caller);
  return {
    from: r.from, to: r.to, bucket: r.bucket === "week" ? "week" : "day", prevFrom: r.prevFrom, prevTo: r.prevTo,
    current: toTotals(r.current), previous: toTotals(r.previous),
    ledgerSeries: toSeries(r.ledgerSeries), countSeries: toSeries(r.countSeries),
    topPaid: toRoster(r.topPaid), topSpend: toRoster(r.topSpend),
    coverage: r.coverage ?? {},
  };
}

export async function adminAnalyticsActivity(
  caller: CallerCtx,
  p: AnalyticsRangeParams & { types?: string[]; query?: string; limit?: number; offset?: number } = {},
): Promise<AnalyticsActivity> {
  const q = rangeQuery(p);
  for (const t of p.types ?? []) q.append("types", t);
  if (p.query) q.set("query", p.query);
  if (p.limit) q.set("limit", String(p.limit));
  if (p.offset) q.set("offset", String(p.offset));
  const r = await cp(`/v1/admin/analytics/activity?${q}`, undefined, caller);
  return {
    from: r.from, to: r.to,
    events: (r.events ?? []).map((e: any) => ({
      ts: e.ts, type: e.type ?? "", accountId: e.accountId ?? "", email: e.email ?? "",
      serverId: e.serverId ?? "", hostname: e.hostname ?? "", amountMicros: num(e.amountMicros),
      detail: e.detail ?? "", ref: e.ref ?? "",
    })),
    typeCounts: (r.typeCounts ?? []).map((c: any) => ({ metric: c.metric ?? "", count: num(c.count) })),
    hasMore: !!r.hasMore, limit: num(r.limit), offset: num(r.offset),
  };
}

export async function adminAnalyticsCohorts(caller: CallerCtx, p: AnalyticsRangeParams = {}): Promise<AnalyticsCohorts> {
  const r = await cp(`/v1/admin/analytics/cohorts?${rangeQuery(p)}`, undefined, caller);
  return {
    from: r.from, to: r.to,
    byWeek: toCohortRows(r.byWeek), bySource: toCohortRows(r.bySource), byUtm: toCohortRows(r.byUtm),
  };
}

// Fleet autoscaling — admin endpoints (Task F7b).
// proto3 JSON encodes int64 (costPerHourMicros, provisionedAtUnix,
// runRateMicrosPerHour, projectedMonthMicros, budgetCapMicrosMonth) as STRINGS —
// coerce via num() at the boundary so callers do arithmetic, not concatenation.
export type AdminNode = {
  id: string; region: string; state: string; role: string; provider: string;
  costPerHourMicros: number; provisionedAtUnix: number; publicIp: string;
  serversTotal: number; runningServers: number;
};
export type AdminFleetSpend = {
  enabled: boolean; runRateMicrosPerHour: number; projectedMonthMicros: number;
  budgetCapMicrosMonth: number; activeBurstNodes: number; totalNodes: number;
};

export async function adminListNodes(caller: CallerCtx): Promise<AdminNode[]> {
  return ((await cp(`/v1/admin/nodes`, undefined, caller)).nodes ?? []).map((n: any) => ({
    id: n.id ?? "", region: n.region ?? "", state: n.state ?? "", role: n.role ?? "",
    provider: n.provider ?? "", costPerHourMicros: num(n.costPerHourMicros),
    provisionedAtUnix: num(n.provisionedAtUnix), publicIp: n.publicIp ?? "",
    serversTotal: num(n.serversTotal), runningServers: num(n.runningServers),
  }));
}
export async function adminFleetSpend(caller: CallerCtx): Promise<AdminFleetSpend> {
  const r = await cp(`/v1/admin/fleet-spend`, undefined, caller);
  return {
    enabled: !!r.enabled, runRateMicrosPerHour: num(r.runRateMicrosPerHour),
    projectedMonthMicros: num(r.projectedMonthMicros), budgetCapMicrosMonth: num(r.budgetCapMicrosMonth),
    activeBurstNodes: num(r.activeBurstNodes), totalNodes: num(r.totalNodes),
  };
}

// Task 13: the deflection metric — recent assistant threads across every
// account, for platform admins only (the control plane 404s anyone else).
// This route is plain JSON from internal/assistant/handler.go (not
// grpc-gateway), so costMicros arrives as a JSON number, not a proto3 int64
// string; num() accepts either.
export type AssistantThreadRow = {
  id: string; serverId: string; accountId: string; userId: string; model: string;
  createdAt: string; lastAt: string; escalated: boolean; solved: boolean | null;
  costMicros: number; messages: number;
};
export async function adminListAssistantThreads(caller: CallerCtx): Promise<AssistantThreadRow[]> {
  const r = await cp(`/v1/admin/assistant/threads`, undefined, caller);
  return (r.threads ?? []).map((t: any) => ({
    id: t.id ?? "", serverId: t.serverId ?? "", accountId: t.accountId ?? "", userId: t.userId ?? "",
    model: t.model ?? "", createdAt: t.createdAt ?? "", lastAt: t.lastAt ?? "",
    escalated: !!t.escalated, solved: t.solved === null || t.solved === undefined ? null : !!t.solved,
    costMicros: num(t.costMicros), messages: num(t.messages),
  }));
}

// One escalated conversation for the admin support view (404 unless the owner
// sent it to a human — the drawer promises support reads only those).
export type AdminAssistantThread = {
  id: string; serverId: string; accountId: string; userId: string; ownerEmail: string;
  model: string; createdAt: string; escalatedAt: string; closed: boolean;
  // visibleToOwner: a reply shows in the owner's drawer (their latest open
  // thread on the server); otherwise it only reaches them by email.
  visibleToOwner: boolean; solved: boolean | null; events: AssistantEvent[];
};
export async function adminGetAssistantThread(id: string, caller: CallerCtx): Promise<AdminAssistantThread> {
  const t = await cp(`/v1/admin/assistant/threads/${encodeURIComponent(id)}`, undefined, caller);
  return {
    id: t.id ?? "", serverId: t.serverId ?? "", accountId: t.accountId ?? "", userId: t.userId ?? "",
    ownerEmail: t.ownerEmail ?? "", model: t.model ?? "", createdAt: t.createdAt ?? "", escalatedAt: t.escalatedAt ?? "",
    closed: !!t.closed, visibleToOwner: !!t.visibleToOwner,
    solved: t.solved === null || t.solved === undefined ? null : !!t.solved, events: t.events ?? [],
  };
}
export async function adminReplyAssistantThread(id: string, text: string, caller: CallerCtx): Promise<{ emailed: boolean; emailError: string; visibleToOwner: boolean }> {
  const r = await cp(`/v1/admin/assistant/threads/${encodeURIComponent(id)}/reply`, { method: "POST", body: JSON.stringify({ text }) }, caller);
  return { emailed: !!r.emailed, emailError: r.emailError ?? "", visibleToOwner: !!r.visibleToOwner };
}

// SFTP subsystem. Enable/rotate return the one-time credentials directly (never
// stored client-side beyond the response). Disable returns the updated Server.
export async function enableSftp(id: string, caller: CallerCtx): Promise<{ password: string; host: string; port: number; username: string }> {
  return cp(`/v1/servers/${encodeURIComponent(id)}:enable-sftp`, { method: "POST", body: JSON.stringify({}) }, caller) as Promise<{ password: string; host: string; port: number; username: string }>;
}
export async function rotateSftpPassword(id: string, caller: CallerCtx): Promise<{ password: string; host: string; port: number; username: string }> {
  return cp(`/v1/servers/${encodeURIComponent(id)}:rotate-sftp-password`, { method: "POST", body: JSON.stringify({}) }, caller) as Promise<{ password: string; host: string; port: number; username: string }>;
}
export async function disableSftp(id: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:disable-sftp`, { method: "POST", body: JSON.stringify({}) }, caller));
}

// Per-server MySQL database. The gateway returns camelCase field names from proto3 JSON.
// `present` is a boolean sentinel: false means no database exists yet.
export type ServerDatabase = {
  serverId: string; dbName: string; dbUser: string; dbPassword: string;
  host: string; port: number; present: boolean;
};
function toServerDatabase(r: any): ServerDatabase {
  return {
    serverId: r.serverId ?? "",
    dbName: r.dbName ?? "",
    dbUser: r.dbUser ?? "",
    dbPassword: r.dbPassword ?? "",
    host: r.host ?? "",
    port: num(r.port),
    present: !!r.present,
  };
}
export async function getServerDatabase(id: string, caller: CallerCtx): Promise<ServerDatabase> {
  return toServerDatabase(await cp(`/v1/servers/${encodeURIComponent(id)}/database`, undefined, caller));
}
export async function createServerDatabase(id: string, caller: CallerCtx): Promise<ServerDatabase> {
  return toServerDatabase(await cp(`/v1/servers/${encodeURIComponent(id)}:create-database`, { method: "POST", body: "{}" }, caller));
}
export async function rotateServerDatabasePassword(id: string, caller: CallerCtx): Promise<ServerDatabase> {
  return toServerDatabase(await cp(`/v1/servers/${encodeURIComponent(id)}:rotate-database-password`, { method: "POST", body: "{}" }, caller));
}
export async function dropServerDatabase(id: string, caller: CallerCtx): Promise<ServerDatabase> {
  return toServerDatabase(await cp(`/v1/servers/${encodeURIComponent(id)}:drop-database`, { method: "POST", body: "{}" }, caller));
}

// Scheduled tasks. The list endpoint returns `{schedules:[...]}` and every
// mutation returns either a single Schedule or the updated ScheduleList.
export async function listServerSchedules(id: string, caller: CallerCtx): Promise<Schedule[]> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/schedules`, undefined, caller);
  return (r.schedules ?? []).map(toSchedule);
}
export async function createSchedule(id: string, kind: string, cronExpr: string, command: string, caller: CallerCtx): Promise<Schedule> {
  return toSchedule(await cp(`/v1/servers/${encodeURIComponent(id)}/schedules`, { method: "POST", body: JSON.stringify({ kind, cronExpr, command }) }, caller));
}
export async function deleteSchedule(id: string, scheduleId: string, caller: CallerCtx): Promise<Schedule[]> {
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}:delete-schedule`, { method: "POST", body: JSON.stringify({ scheduleId }) }, caller);
  return (r.schedules ?? []).map(toSchedule);
}
export async function setScheduleEnabled(id: string, scheduleId: string, enabled: boolean, caller: CallerCtx): Promise<Schedule> {
  return toSchedule(await cp(`/v1/servers/${encodeURIComponent(id)}:set-schedule-enabled`, { method: "POST", body: JSON.stringify({ scheduleId, enabled }) }, caller));
}
export async function runScheduleNow(id: string, scheduleId: string, caller: CallerCtx): Promise<Schedule> {
  return toSchedule(await cp(`/v1/servers/${encodeURIComponent(id)}:run-schedule-now`, { method: "POST", body: JSON.stringify({ scheduleId }) }, caller));
}

// World management. listServerWorlds returns the full world list; setActiveWorld
// returns the updated Server (same as other :set-* RPCs); deleteServerWorld returns
// the updated world list.
export async function listServerWorlds(id: string, caller: CallerCtx): Promise<ServerWorldList> {
  return toWorldList(await cp(`/v1/servers/${encodeURIComponent(id)}/worlds`, undefined, caller));
}
function toWorldList(r: any): ServerWorldList {
  return {
    worlds: (r.worlds ?? []).map((w: any) => ({
      name: w.name ?? "", active: !!w.active, hardcore: !!w.hardcore, path: w.path ?? w.name ?? "",
    })),
    activeName: r.activeName ?? "",
    activeMissing: !!r.activeMissing,
  };
}
export async function setActiveWorld(id: string, name: string, caller: CallerCtx): Promise<Server> {
  return toServer(await cp(`/v1/servers/${encodeURIComponent(id)}:set-active-world`, { method: "POST", body: JSON.stringify({ name }) }, caller));
}
// LONG_OP_TIMEOUT_MS, like resetServerWorld: the deletion snapshots the
// server's files first (R-N4 B7), and the API answers "still running" only
// after backupHandoffWait (100 s) — cp()'s 20 s default gave up long before,
// and the panel reported a deletion that went on to finish as failed.
export async function deleteServerWorld(id: string, name: string, caller: CallerCtx): Promise<ServerWorldList> {
  return toWorldList(await cp(`/v1/servers/${encodeURIComponent(id)}:delete-world`, { method: "POST", body: JSON.stringify({ name }) }, caller, LONG_OP_TIMEOUT_MS));
}

// Per-server audit log. Returns the most recent entries (newest first).
// The optional limit param caps how many entries the server returns.
export async function listServerAudit(id: string, caller: CallerCtx, limit?: number): Promise<AuditEntry[]> {
  const qs = limit != null ? `?limit=${limit}` : "";
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/audit${qs}`, undefined, caller);
  return (r.entries ?? []).map((e: any) => ({
    accountId: e.accountId ?? "", userId: e.userId ?? "",
    action: e.action ?? "", detail: e.detail ?? "", createdAt: e.createdAt ?? "",
  }));
}

// Docker logs tail. Returns new lines since `cursor` (opaque token from the
// previous response). `tail` sets how many lines to fetch on the first call
// (cursor empty). grpc-gateway encodes the response as camelCase JSON.
export async function getServerLogs(id: string, caller: CallerCtx, cursor = "", tail = 500): Promise<{ lines: string[]; cursor: string; containerMissing: boolean }> {
  const qs = new URLSearchParams();
  if (cursor) qs.set("cursor", cursor);
  qs.set("tail", String(tail));
  const r = await cp(`/v1/servers/${encodeURIComponent(id)}/logs?${qs.toString()}`, undefined, caller);
  return { lines: r.lines ?? [], cursor: r.cursor ?? "", containerMissing: !!r.containerMissing };
}

// Server-networks (ADR-0050 phase 1d): create/list/delete a network and
// attach/detach backend servers to it. CreateNetwork derives the account and
// region from the proxy server the caller must already own (mirrors
// DeleteServer's ownership pattern), so accountId here is asserted via the
// trusted-gateway header the same way as every other account-scoped call —
// ListNetworksRequest carries no account_id field, the header is the only
// scoping. Attach/Detach return the updated backend Server.
export async function createNetwork(caller: CallerCtx, proxyServerId: string): Promise<Network> {
  return toNetwork(await cp("/v1/networks", {
    method: "POST", body: JSON.stringify({ proxyServerId }),
  }, caller));
}
export async function deleteNetwork(caller: CallerCtx, id: string): Promise<void> {
  await cp(`/v1/networks/${encodeURIComponent(id)}`, { method: "DELETE" }, caller);
}
export async function listNetworks(caller: CallerCtx): Promise<Network[]> {
  return ((await cp("/v1/networks", undefined, caller)).networks ?? []).map(toNetwork);
}
export async function attachServerToNetwork(caller: CallerCtx, networkId: string, serverId: string, isPrivate: boolean): Promise<Server> {
  return toServer(await cp(`/v1/networks/${encodeURIComponent(networkId)}/servers`, {
    method: "POST", body: JSON.stringify({ serverId, private: isPrivate }),
  }, caller));
}
export async function detachServerFromNetwork(caller: CallerCtx, networkId: string, serverId: string): Promise<Server> {
  return toServer(await cp(`/v1/networks/${encodeURIComponent(networkId)}/servers/${encodeURIComponent(serverId)}`, {
    method: "DELETE",
  }, caller));
}
// AttachProxy (multi-region networks, task 12): adds an owned VELOCITY server
// as networkId's proxy for its own node, growing the network into a new
// region. Mirrors attachServerToNetwork's shape; returns the updated Network
// (its proxyServerIds now includes serverId).
export async function attachProxyToNetwork(caller: CallerCtx, networkId: string, serverId: string): Promise<Network> {
  return toNetwork(await cp(`/v1/networks/${encodeURIComponent(networkId)}/proxies`, {
    method: "POST", body: JSON.stringify({ serverId }),
  }, caller));
}
// A proxy the owner could attach as a NEW region of networkId (final review
// #1): id/hostname plus the same human-readable nodeLabel already on Server
// — never node_id or any other topology.
export type AttachableProxy = { id: string; hostname: string; nodeLabel: string };
// ListAttachableProxies (final review #1, 2026-08-16): server-side
// replacement for the panel's own client-side candidate computation, which
// grouped by nodeLabel — a display string, not a key (see the Server.networkProxyId
// doc above) — and could offer a candidate on a node the network already has
// a proxy on, or hide a legitimately free one. The eligibility rule lives
// entirely on the backend (proxyEligibleForNetwork, shared with AttachProxy
// itself), so a candidate this returns is one AttachProxy will accept.
export async function listAttachableProxies(caller: CallerCtx, networkId: string): Promise<AttachableProxy[]> {
  const r = await cp(`/v1/networks/${encodeURIComponent(networkId)}/attachable-proxies`, undefined, caller);
  return (r.proxies ?? []).map((p: any) => ({
    id: p.id ?? "", hostname: p.hostname ?? "", nodeLabel: p.nodeLabel ?? "",
  }));
}
// SetNetworkAuthMode (task 6/8): mode is "premium" | "offline", validated
// server-side (InvalidArgument on anything else) — the panel does not
// duplicate that check, it surfaces the API's own rejection. Property of the
// whole NETWORK (design spec §5): the returned Network carries the fresh
// authMode/configChangedAt the caller should re-render from.
export async function setNetworkAuthMode(caller: CallerCtx, networkId: string, mode: string): Promise<Network> {
  return toNetwork(await cp(`/v1/networks/${encodeURIComponent(networkId)}:set-auth-mode`, {
    method: "POST", body: JSON.stringify({ mode }),
  }, caller));
}
