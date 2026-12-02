package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"mchost/internal/backup"
	"mchost/internal/catalog"
	"mchost/internal/clouddns"
	"mchost/internal/cluster"
	"mchost/internal/diag"
	"mchost/internal/diagnose"
	"mchost/internal/domainverify"
	"mchost/internal/email"
	"mchost/internal/files"
	"mchost/internal/fleet"
	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/payments"
	"mchost/internal/players"
	"mchost/internal/provision"
	"mchost/internal/registry"
	"mchost/internal/serverprops"
	"mchost/internal/serverstats"
	"mchost/internal/sftp"
	"mchost/internal/startup"
	"mchost/internal/store"
)

// Compile-time assertion: *Service must implement ControlPlaneServer.
var _ pb.ControlPlaneServer = (*Service)(nil)

// Cache is the subset of *registry.Cache the service uses.
type Cache interface {
	CreateServer(ctx context.Context, s store.Server) (store.Server, error)
	DeleteServer(ctx context.Context, id string) error
	ListServers(ctx context.Context) ([]store.Server, error)
	ListServersByAccount(ctx context.Context, accountID string) ([]store.Server, error)
	// GetServer reads the store row (a database read, not the in-memory
	// index).
	GetServer(ctx context.Context, id string) (store.Server, bool)
	// ResolveByID is the in-memory routing entry — what cluster.Router
	// resolves every id-routed call through. It can name another node than
	// the store row when a node flip committed without reaching it
	// (moveFlipLanded reads both).
	ResolveByID(id string) (registry.Backend, bool)
	SetAddr(ctx context.Context, id, addr string) error
	SetServerPlan(ctx context.Context, id, plan string) (store.Server, error)
	SetServerRam(ctx context.Context, id string, ramMb int) (store.Server, error)
	ResizeServerWithCharge(ctx context.Context, eventID, note, accountID, serverID string, micros, listMicros int64, ramMb int) (store.Server, error)
	SetServerAlertWebhook(ctx context.Context, id, url string) (store.Server, error)
	SetServerMotd(ctx context.Context, id, motd string) (store.Server, error)
	SetPublicStatus(ctx context.Context, id string, enabled, showAddress bool, slug string) (store.Server, error)
	SetWakeOnJoin(ctx context.Context, id string, enabled bool) (store.Server, error)
	SetBedrockCrossplay(ctx context.Context, id string, enabled bool) (store.Server, error)
	// RequestBuildUpdate opens the time-boxed window (provision.buildUpdateWindow)
	// that lets the NEXT start take itzg's networked jar-install path (Task 2).
	// Only called from requestBuildUpdateIfVendorUp, and only after the vendor
	// probe just answered — see that method's doc for why the ordering matters.
	RequestBuildUpdate(ctx context.Context, id string) (store.Server, error)
	// ClearBuildUpdate undoes a marker RequestBuildUpdate opened, for when the
	// router call it was opened for turns out to refuse the start (transient
	// admission gates — over-quota, node capacity, spend-cap — checked deeper,
	// inside that call). Only called from StartServer/RestartServer's
	// router-error path, and only for a marker THIS request set. Task 4
	// review finding.
	ClearBuildUpdate(ctx context.Context, id string) (store.Server, error)
	GetServerBySlug(ctx context.Context, slug string) (store.Server, bool)
	// PatchServerProperties writes only the keys it names — set written, clear
	// removed, every other key as the row holds it at write time — and the
	// idle timeout only when idleTimeoutMinutes is non-nil
	// (registry.Cache.PatchServerProperties; 2026-09-23 review of B08, I1).
	// It is the only properties write this package has: the whole-map
	// registry.Cache.SetServerProperties is left out of this interface on
	// purpose, because a map read earlier and written back whole undoes any
	// key another writer stored in between.
	PatchServerProperties(ctx context.Context, id string, set map[string]string, clear []string, idleTimeoutMinutes *int) (store.Server, error)
	SetServerTypeVersion(ctx context.Context, id, typ, version string) (store.Server, error)
	// Extra ports (extra-ports feature).
	AddServerPort(ctx context.Context, p store.ServerPort) error
	DeleteServerPort(ctx context.Context, id string, slot int) (int64, error)
	CountServerPorts(ctx context.Context, id string) (int64, error)
	ListServerPorts(ctx context.Context, id string) ([]store.ServerPort, error)
	// Disk quota override (per-server-disk-quota).
	SetServerDiskQuota(ctx context.Context, id string, mb int64) (store.Server, error)
	// SFTP (ADR-0031): enable/disable per-server SFTP + store password hash.
	SetServerSftp(ctx context.Context, id string, enabled bool, passwordHash string) (store.Server, error)
	// UpdateHostname persists a new primary hostname + alias list and refreshes
	// the resolve cache (region-less hostnames, Task 3's write-through). Used by
	// ReconcileDNS to backfill servers still on a legacy per-node hostname.
	UpdateHostname(ctx context.Context, id, hostname string, aliases []string) (store.Server, error)
	// RenameServer commits a rename and re-keys the cache (ADR-0083).
	RenameServer(ctx context.Context, p store.RenameParams) (store.Server, error)
	// AdoptRename re-keys the cache for a rename whose commit landed although
	// the call that made it reported an error. alreadyKeyed: the cache had
	// nothing under oldID and already indexed newID (Task 16b fix round 1,
	// M2) — RenameServer's re-index half
	// without the store call (ADR-0083, Task 16 ruling R5).
	AdoptRename(ctx context.Context, oldID, newID string) (srv store.Server, alreadyKeyed bool, err error)
	// ReleaseNameHold frees an expired hold of serverID: its aliases and the
	// hold row go in ONE store transaction, then the cache re-indexes and the
	// node hears PUT (ADR-0083, final review C1). released=false: the store's
	// re-check found the hold moved on, and nothing changed.
	ReleaseNameHold(ctx context.Context, name, serverID string) (released bool, srv store.Server, err error)
	// Public-status enrichment (SEO Phase 1b, Task 3): peak-players + uptime%
	// windows read by GetPublicServerStatus. Best-effort — callers treat any
	// error as "no data" and leave the field at its honest zero.
	PeakPlayersSince(ctx context.Context, id string, since time.Time) (int32, error)
	ListServerEventsSince(ctx context.Context, id string, since time.Time) ([]store.ServerEvent, error)
	LastEventBefore(ctx context.Context, id string, before time.Time) (store.ServerEvent, bool, error)
	// Server-networks (ADR-0050; task-6 fix wave I1): routed through the
	// cache, not the store directly, so attach/detach/cascade-delete repush
	// the affected server(s)' spec to their owning agent (registry.Cache's
	// write-through wrapper around the store) — the same class of bug fixed
	// for region-less hostnames: a DB-less agent (eu-1, na-2) never sees a
	// store-direct write until it reconnects.
	SetServerNetwork(ctx context.Context, id, networkID string, publicJoinDisabled bool) (store.Server, error)
	DeleteNetworkCascade(ctx context.Context, id, accountID string) (int64, error)
	// AttachServerToNetwork attaches id to networkID, allocating it the
	// lowest free node-local Velocity edge port in [portFrom,portTo] (task-3,
	// ADR-0050 phase 1b port-routing). Returns store.ErrNetworkPortsExhausted
	// if the range is fully allocated. AttachServer (networks.go) uses this
	// instead of SetServerNetwork so the port is allocated atomically with
	// the attach.
	AttachServerToNetwork(ctx context.Context, id, networkID string, private bool, portFrom, portTo int) (int, error)
	// RepushServerSpecs re-emits a fresh "put" cache event for each listed
	// server id, without changing anything on the row (task 8): used when a
	// NODE-level change — a network's proxy composition on that node — affects
	// OTHER servers' specs indirectly, unlike every write-through method above
	// that repushes only the one row it just wrote. AttachProxy calls this for
	// BackendsOnNode(networkID, nodeID) after adding a proxy to a node, so a
	// backend whose spec already carries a stale proxy id (and therefore a
	// stale forwarding.secret) gets corrected without waiting for its agent to
	// reconnect — closing the gap this package's NetworksStore doc names.
	RepushServerSpecs(ctx context.Context, ids []string)
	// ResendServerSpecs re-sends each listed server's spec to its node for a
	// change that altered nothing the cache holds — a mods add or remove
	// (mods.go). No row read, nothing written back into the cache, and no
	// state for the node to apply (registry.Cache.ResendServerSpecs).
	ResendServerSpecs(ids []string)
	// SetExternalBackend enables (allocating the lowest free port in
	// [portFrom,portTo]) or disables (clearing it) the public port an
	// external Velocity/BungeeCord proxy dials to reach this server as a
	// backend (external-backend-port work, phase 2). Returns
	// store.ErrExternalPortsExhausted if the range is fully allocated.
	SetExternalBackend(ctx context.Context, id string, enable bool, from, to int) (store.Server, error)
	// Custom domains (spec 2026-09-08-custom-domains-design.md): routed through
	// the cache, not the store directly, for the same reason as the
	// server-networks block above — a verified domain changes the alias list
	// (store.AliasesWithDomains), so a store-direct write would never reach a
	// DB-less agent node until it reconnects. AddServerDomain/RemoveServerDomain/
	// SetServerDomainState all repush the affected server's spec;
	// ListServerDomains/CountServerDomains/ListAllServerDomains are plain reads.
	AddServerDomain(ctx context.Context, d store.ServerDomain) (store.ServerDomain, error)
	RemoveServerDomain(ctx context.Context, serverID, domain string) error
	SetServerDomainState(ctx context.Context, serverID, domain, state, lastError string) error
	ListServerDomains(ctx context.Context, serverID string) ([]store.ServerDomain, error)
	CountServerDomains(ctx context.Context, serverID string) (int64, error)
	// ListAllServerDomains lists every claimed domain fleet-wide — the source
	// ReconcileDomains (domainscheck.go, Task 6) iterates every pass.
	ListAllServerDomains(ctx context.Context) ([]store.ServerDomain, error)
}

// validServerTypes is the set of server cores we provision — the single source
// for CreateServer and UpdateServerVersion validation. PUMPKIN is included here
// (it must be valid for provisioning) but is additionally gated by
// experimentalServerTypes/experimentalTypeAllowed below — it is NOT offered
// publicly.
var validServerTypes = map[string]bool{"PAPER": true, "PURPUR": true, "VANILLA": true, "FORGE": true, "NEOFORGE": true, "FABRIC": true, "VELOCITY": true, "PUMPKIN": true}

// errInvalidServerType intentionally does not mention hidden types (PUMPKIN):
// this string is public-facing copy, and a hidden type staying out of it is
// part of what keeps the type hidden.
const errInvalidServerType = "type must be PAPER, PURPUR, VANILLA, FORGE, NEOFORGE, FABRIC or VELOCITY"

// experimentalServerTypes are cores that exist in the backend but are NOT
// offered to customers: they require an explicit per-account allowlist
// (dataPlane.experimentalTypes). PUMPKIN is the Rust core we host for one
// donated community server — no upstream releases, no SLA, not a product.
var experimentalServerTypes = map[string]bool{"PUMPKIN": true}

const errModdedRAM = "modded servers need at least 4096 MB RAM"

// errProxyRAM guards VELOCITY (ADR-0050 §7): a proxy core is not modded, so
// errModdedRAM's 4096MB floor never applies to it, and no other RamMb gate on
// this path enforces a minimum for a paid, non-free server. Left unguarded, a
// small tier would reach provision.proxyHeapMB(ramMB, DefaultMemoryMB=512),
// which floors the JVM heap at 512 — equal to the container's cgroup memory
// limit the moment ramMB is also <=512, the ADR-0040 OOM class. 2048 leaves
// headroom even as that floor moves.
const errProxyRAM = "proxy servers need at least 2048 MB RAM"

// moddedServerType reports whether typ is a mod-loader core. Shared by the
// CreateServer and UpdateServerVersion RAM gates. Cross-reference: the
// registry derives the same flag from a full store row (which additionally
// counts modpack-managed servers) in registry.moddedServer — keep in sync.
func moddedServerType(typ string) bool {
	return typ == "FORGE" || typ == "NEOFORGE" || typ == "FABRIC"
}

// Auth is the subset of *store.Store for user signup/login + email verification.
type Auth interface {
	// CreateUserAccount creates a fresh account, optionally attaching an inbound
	// referral (referralCode, guarded by maxPerReferrer) in the same transaction —
	// see store.Store.CreateUserAccount for the full contract.
	CreateUserAccount(ctx context.Context, email, passwordHash string, signupCreditMicros int64, referralSource string, referralCode string, maxPerReferrer int) (accountID, userID, verifyToken string, err error)
	// SetSignupUTM records first-touch campaign tags for a fresh account
	// (first touch wins) — see store.Store.SetSignupUTM.
	SetSignupUTM(ctx context.Context, accountID string, utm store.SignupUTM) error
	GetUserByEmail(ctx context.Context, email string) (store.User, error)
	// TouchUserLogin stamps last_login_at for userID (rebalance's "owner
	// recently active" signal). Callers must only invoke this after a
	// successful password check — see store.Store.TouchUserLogin.
	TouchUserLogin(ctx context.Context, userID string) error
	GetUserByAccount(ctx context.Context, accountID string) (store.User, error)
	UpdateUserPassword(ctx context.Context, accountID, passwordHash string) error
	AccountSecurity(ctx context.Context, accountID string) (role string, sessionEpoch int64, err error)
	EmailVerified(ctx context.Context, accountID string) (bool, error)
	// VerifyEmailByToken consumes token and, when refereeBonusMicros > 0 and the
	// verified account was referred, credits the referral_bonus in the same
	// transaction (Gate 1, activation).
	VerifyEmailByToken(ctx context.Context, token string, refereeBonusMicros int64) (store.User, error)
	SetVerifyToken(ctx context.Context, email, token string) error
	// SetPasswordResetToken issues a password-reset token for email, valid until
	// expires. found=false (no error) when the email isn't registered — callers
	// must not leak that distinction to the caller (anti-enumeration).
	SetPasswordResetToken(ctx context.Context, email, token string, expires time.Time) (found bool, err error)
	// ResetPassword consumes token and sets passwordHash; store.ErrInvalidToken
	// when the token is unknown or expired.
	ResetPassword(ctx context.Context, token, passwordHash string) error
	// RequestEmailChange stages a pending email change for accountID: the new
	// (unverified) address, a single-use token, and its expiry. The live email
	// is untouched until ConfirmEmailChange consumes this token.
	RequestEmailChange(ctx context.Context, accountID, newEmail, token string, expires time.Time) error
	// ConfirmEmailChange consumes token and switches the account's live email
	// to the staged pending address, returning the affected accountID.
	// store.ErrInvalidToken when the token is unknown/expired; store.ErrEmailTaken
	// when the new address was registered by someone else in the meantime.
	ConfirmEmailChange(ctx context.Context, token string) (accountID string, err error)
}

// Provisioner is the subset the API needs (satisfied by *provision.Provisioner).
// It is injected to avoid an api -> provision import cycle.
type Provisioner interface {
	Provision(ctx context.Context, srv store.Server, usedPorts []int) (string, error)
	Deprovision(ctx context.Context, srv store.Server) error
	// ReleasePort frees a port reservation held by Provision once the addr is
	// persisted (and thus covered by future `used` snapshots) or the create
	// rolls back.
	ReleasePort(port int)
	ResetWorld(ctx context.Context, srv store.Server) error
}

// Controller is the subset of lifecycle.Controller the service uses.
type Controller interface {
	EnsureRunning(ctx context.Context, id string) (string, error)
	StartAsync(ctx context.Context, id string) error
	Hibernate(ctx context.Context, id string) error
	CapacitySnapshot() lifecycle.CapacitySnapshot
	// WithServerLock serializes fn against transitions and the reconciler;
	// create/delete run under it so a reconcile tick can't interleave.
	WithServerLock(id string, fn func() error) error
}

// BuildProbe reports the vendor's newest server-jar build for a type/version.
// Satisfied by *mcbuilds.Service.
type BuildProbe interface {
	// Latest is a DISPLAY value: ok=false means unknown (vendor unreachable and
	// nothing ever cached, or a type with no builds), but ok=true can be a warm
	// cache entry or a last-good-of-any-age fallback — it does NOT mean the
	// vendor answered just now. Used by GetServerBuild (files.go) for the panel.
	Latest(ctx context.Context, typ, version string) (string, bool)
	// LatestFresh is a LIVENESS gate: ok=true only when a fetch against the
	// vendor succeeded inside this very call — no warm-cache shortcut, no
	// last-good fallback. Used by requestBuildUpdateIfVendorUp, which needs to
	// know whether the vendor is up RIGHT NOW, not whether some past call once
	// got an answer (mcbuilds.LatestFresh's doc has the full "why").
	LatestFresh(ctx context.Context, typ, version string) (string, bool)
}

// ModsProbe is the Modrinth half of the owner-start liveness gate. Satisfied by
// *catalog.Service.
type ModsProbe interface {
	// ModrinthFresh reports whether Modrinth answered, inside this call, what a
	// boot resolving refs would ask it (catalog.Service.ModrinthFresh).
	ModrinthFresh(ctx context.Context, refs []string, serverType, mcVersion string) bool
}

// Billing is the subset of *store.Store the API needs for wallet/ledger. It also
// carries the two cheap counters the abuse gates use (ADR-0020): the per-account
// server count for the create cap and a balance>0 probe for the start gate.
type Billing interface {
	GetWallet(ctx context.Context, accountID string) (store.Wallet, error)
	TopUp(ctx context.Context, accountID string, amountMicros int64) (store.Wallet, error)
	ListLedger(ctx context.Context, accountID string, limit int32) ([]store.LedgerEntry, error)
	CountServersByAccount(ctx context.Context, accountID string) (int64, error)
	// AccountMaxServers returns the account's per-account server-cap override
	// (ADR-0020); 0 = no override, fall back to maxServersPerAccount (the
	// config default). A network spanning two regions eats 4 of the global 5
	// slots (multi-region networks spec, Task 9), and this is the point
	// override that raises one account's cap without weakening the global
	// anti-abuse default for everyone else.
	AccountMaxServers(ctx context.Context, accountID string) (int32, error)
	// CountServersByAccountAndPlan backs the free-tier one-server-per-account
	// gate (free-tier spec, Task 3).
	CountServersByAccountAndPlan(ctx context.Context, accountID, plan string) (int64, error)
	// FreeAwakeSeconds returns the account's accumulated free-tier awake-seconds
	// for monthKey ("YYYY-MM", UTC) — backs GetFreeUsage (free-tier spec, Task 9).
	FreeAwakeSeconds(ctx context.Context, accountID, monthKey string) (int64, error)
	// CountFreeServersByNode counts live plan='free' servers on a single node —
	// backs CreateServer's per-node existence gate inside pickNodeForCreate
	// (multi-node region spec §2.3, Task 3): the cap is per-node because wake
	// slots are physically per-node (§2.2).
	CountFreeServersByNode(ctx context.Context, nodeID string) (int64, error)
	// SumRamMBByNode sums ram_mb across live servers on a single node — backs
	// CreateServer's paid-plan least-provisioned-node placement inside
	// pickNodeForCreate (multi-node region spec §2.3, Task 3).
	SumRamMBByNode(ctx context.Context, nodeID string) (int64, error)
	WalletPositive(ctx context.Context, accountID string) (bool, error)
	RedeemPromo(ctx context.Context, accountID, code string) (int64, error)
	// WebhookEventExists backs idempotent resize-charge webhook handling
	// (ADR-0045, Task 3): a duplicate eventID skips the charge.
	WebhookEventExists(ctx context.Context, eventID string) (bool, error)
	// AccountDiscount returns the account's stored partner discount (ADR-0076).
	// Read side lives here next to AccountMaxServers: limits, quote and resize
	// all read it; the write is admin-only on Admin.
	AccountDiscount(ctx context.Context, accountID string) (store.AccountDiscount, error)
}

// Metrics is the subset of *serverstats.Collector the API reads.
type Metrics interface {
	Latest(id string) (serverstats.Sample, bool)
	Series(id string) []serverstats.Sample
}

// Mods is the subset of *store.Store for managed mods.
type Mods interface {
	ListServerMods(ctx context.Context, serverID string) ([]store.ServerMod, error)
	UpsertServerMod(ctx context.Context, m store.ServerMod) error
	DeleteServerMod(ctx context.Context, serverID, source, projectID string) (int64, error)
	// SetServerModInstallState stamps the compatibility verdict for one row —
	// backs the add-time gate (AddServerMod) recording the verdict it already
	// earned, and the revalidator (internal/modcheck) re-checking rows that
	// were never stamped or have gone stale. checked_at is ALWAYS stamped
	// (review round 3); the returned prevState is the row's true pre-image,
	// read and written atomically, and found is false when the row no
	// longer exists. AddServerMod's one call here always transitions away
	// from the fresh-insert "" state and never needs the row to still exist
	// (it just wrote it), so it ignores both return values.
	SetServerModInstallState(ctx context.Context, serverID, source, projectID, state string) (prevState string, found bool, err error)
	// PopularModProjects backs the used_here badge (popularMods): catalog
	// project ids installed on at least minServers distinct servers.
	PopularModProjects(ctx context.Context, minServers int64) ([]string, error)
	// InvalidateServerModVerdicts clears every verdict on one server — backs
	// UpdateServerVersion: a verdict is earned against one Minecraft version,
	// so a version change makes every existing verdict on that server a
	// statement about a version it no longer runs.
	InvalidateServerModVerdicts(ctx context.Context, serverID string) (int64, error)
}

// Catalog is the subset of *catalog.Service the API uses.
type Catalog interface {
	SearchModpacks(ctx context.Context, query, platform string) ([]catalog.Modpack, error)
	ModpackVersions(ctx context.Context, platform, project string) ([]catalog.PackVersion, error)
	SearchProjects(ctx context.Context, query, platform, serverType, mcVersion string) (catalog.ProjectResults, error)
	BrowseProjects(ctx context.Context, category, platform, serverType, mcVersion string) (catalog.ProjectResults, error)
	ResolveModpack(ctx context.Context, platform, ref, versionID string) (string, string, error)
	ProjectInstallable(ctx context.Context, platform, ref, serverType, mcVersion string) error
	// ProjectAliases resolves one ref to every name the upstream accepts for
	// that project — what AddServerMod needs to tell a second plugin apart from
	// the same plugin under its other name.
	ProjectAliases(ctx context.Context, platform, ref string) (catalog.ProjectIdentity, error)
	// ProjectInfo is ProjectAliases plus the title and whether the project runs
	// server-side at all — what AddServerMod needs to refuse a client-side-only
	// mod, and to name a dependency it adds (mods.go).
	ProjectInfo(ctx context.Context, platform, ref string) (catalog.ProjectInfo, error)
	// BuildHistory is what a project has for a server type across every
	// Minecraft version — asked only to tell a refused customer what it DOES
	// have (mods.go noBuildRefusal).
	BuildHistory(ctx context.Context, platform, ref, serverType string) (catalog.BuildHistory, error)
	// ProjectBuild is the build itzg would install for a project on a server
	// and what it requires — AddServerMod writes those requirements as rows of
	// their own (moddeps.go).
	ProjectBuild(ctx context.Context, platform, ref, versionSpec, serverType, mcVersion string) (catalog.Build, error)
	// ProjectVersions lists the builds a server can pin — ListModVersions, and
	// AddServerMod's check that a pin names one of them.
	ProjectVersions(ctx context.Context, platform, ref, serverType, mcVersion string) (catalog.VersionList, error)
	// PinFits is AddServerMod's exact check that a pin names a build published
	// for this server.
	PinFits(ctx context.Context, platform, ref, versionSpec, serverType, mcVersion string) (catalog.ModVersion, error)
	CFEnabled() bool
}

// Admin is the subset of *store.Store the admin RPCs need.
type Admin interface {
	CountUsers(ctx context.Context) (int64, error)
	CountUsersSince(ctx context.Context, days int32) (int64, error)
	SumLedgerKindSince(ctx context.Context, kind string, days int32) (int64, error)
	// SumPaddleTopupsSince returns NET real Paddle money (topups minus refunds,
	// excluding promo/admin/signup/referral credit) within the last N days —
	// backs AdminGetStats.TopupMicros (the Overview honesty fix, admin
	// analytics slice 4, Task 2).
	SumPaddleTopupsSince(ctx context.Context, days int32) (int64, error)
	AdminListAccounts(ctx context.Context) ([]store.AdminAccount, error)
	ListUserEmails(ctx context.Context) (map[string]string, error)
	AdjustWallet(ctx context.Context, accountID string, micros int64, note string) (int64, error)
	CreatePromo(ctx context.Context, code string, amountMicros int64, source string, maxUses int32, expiresAt *time.Time) error
	ListPromos(ctx context.Context) ([]store.PromoSummary, error)
	DisablePromo(ctx context.Context, code string) error
	DeletePromo(ctx context.Context, code string) error
	// AccountMaxRam returns the per-account RAM ceiling in MB (ram-tiers-24-32gb).
	AccountMaxRam(ctx context.Context, accountID string) (int32, error)
	// SetAccountMaxRam sets the per-account RAM ceiling in MB.
	SetAccountMaxRam(ctx context.Context, accountID string, mb int32) error
	// SetAccountMaxServers sets the per-account server-count cap override
	// (final review #3, 2026-08-16 — mirrors SetAccountMaxRam; the read side,
	// Billing.AccountMaxServers, already existed and stays there since the
	// abuse-gate/capacity-effective-check callers only ever need Billing).
	SetAccountMaxServers(ctx context.Context, accountID string, n int32) error
	// SetAccountDiscount stores the partner discount (ADR-0076). Policy
	// (ceiling, required expiry) is enforced by the RPC, not the store.
	SetAccountDiscount(ctx context.Context, accountID string, bps int32, until *time.Time, note string) error
	// ListNodes returns all nodes ordered by id (used by AdminListNodes).
	ListNodes(ctx context.Context) ([]store.Node, error)
}

// Members is the subset of *store.Store the subuser permission layer + member RPCs
// need (ADR-0025). Membership returns the user's role in the account, or "" if not
// a member.
type Members interface {
	Membership(ctx context.Context, accountID, userID string) (string, error)
	CountOwners(ctx context.Context, accountID string) (int64, error)
	CountMembers(ctx context.Context, accountID string) (int64, error)
	GetUserByID(ctx context.Context, id string) (store.User, error)
	AddMember(ctx context.Context, accountID, userID, role string) error
	ListMembers(ctx context.Context, accountID string) ([]store.Membership, error)
	AccountsForUser(ctx context.Context, userID string) ([]store.AccountMembership, error)
	// RemoveMember / SetMemberRole return the role the row had before the
	// write ("" when there was no such membership) — read in the same
	// statement, so the audit row reflects what the write actually did.
	RemoveMember(ctx context.Context, accountID, userID string) (string, error)
	SetMemberRole(ctx context.Context, accountID, userID, role string) (string, error)
	CreateInvite(ctx context.Context, token, accountID, email, role, invitedBy string, scopedServerIDs []string) error
	GetInvite(ctx context.Context, token string) (*store.Invite, error)
	ListInvites(ctx context.Context, accountID string) ([]store.Invite, error)
	MarkInviteAccepted(ctx context.Context, token string) error
	RevokeInvite(ctx context.Context, token string) error
	// UserSecurity returns a user's role + session epoch, keyed by user_id.
	UserSecurity(ctx context.Context, userID string) (role string, epoch int64, err error)
	UserEmailVerified(ctx context.Context, userID string) (bool, error)
	// Per-server scope for role "limited" (ADR-0077).
	ServerMemberExists(ctx context.Context, serverID, userID string) (bool, error)
	ListServerIDsForMember(ctx context.Context, accountID, userID string) ([]string, error)
	ReplaceServerMembers(ctx context.Context, accountID, userID string, serverIDs []string) error
	ClearServerMembers(ctx context.Context, accountID, userID string) error
	ServerScopesByAccount(ctx context.Context, accountID string) (map[string][]string, error)
	// Account-level audit of membership changes (migration 0086).
	InsertAccountAudit(ctx context.Context, e store.AccountAuditEntry) error
	ListAccountAudit(ctx context.Context, accountID string, limit int) ([]store.AccountAuditEntry, error)
}

// ApiKeys is the subset of *store.Store the key-management RPCs need.
type ApiKeys interface {
	CreateApiKey(ctx context.Context, accountID, name string, scopes []string) (id, secret, prefix string, err error)
	ListApiKeys(ctx context.Context, accountID string) ([]store.ApiKey, error)
	RevokeApiKey(ctx context.Context, accountID, id string) error
}

// Checkout creates Paddle checkout transactions for wallet top-ups (ADR-0034).
// nil when PADDLE_API_KEY / PADDLE_PRODUCT_ID are unset — top-up is then inert.
type Checkout interface {
	CreateCheckout(ctx context.Context, accountID string, amountUSD int) (payments.CheckoutLink, error)
}

// DeviceCodes is the store port for the CLI device-grant flow (ADR-0034) and,
// since Task 4, the app-grant (third-party launcher) half of the same flow
// (ADR-0084, RFC 8628) — see internal/store/apptokens.go for the contracts.
type DeviceCodes interface {
	CreateDeviceCode(ctx context.Context, deviceCode, userCode string, ttl time.Duration) error
	HasPendingDeviceCode(ctx context.Context, userCode string) (bool, error)
	ApproveDeviceCode(ctx context.Context, userCode, accountID, secret string) error
	PollDeviceCode(ctx context.Context, deviceCode string) (status, secret string, err error)
	GetAppClient(ctx context.Context, clientID string) (store.AppClient, error)
	CreateAppDeviceCode(ctx context.Context, deviceCode, userCode, clientID string, scopes []string, ttl time.Duration) error
	DeviceCodeClient(ctx context.Context, deviceCode string) (clientID string, scopes []string, err error)
	GetPendingDeviceGrant(ctx context.Context, userCode string) (store.DeviceGrant, bool, error)
	ApproveAppDeviceCode(ctx context.Context, userCode, userID string) error
	DenyDeviceCode(ctx context.Context, userCode string) error
	ListAppTokens(ctx context.Context, userID string) ([]store.AppToken, error)
	RevokeAppToken(ctx context.Context, id, userID string) error
}

// Referrals is the store port for the account's own referral aggregate (code +
// invited count + earned micros), read by GetReferralInfo.
type Referrals interface {
	GetReferralInfo(ctx context.Context, accountID string) (code string, invitedCount int, earnedMicros int64, err error)
}

// Contributions is the store port for the credits-for-contributions program.
type Contributions interface {
	CreateContribution(ctx context.Context, c store.Contribution) (store.Contribution, error)
	ListContributionsByAccount(ctx context.Context, accountID string, limit int32) ([]store.Contribution, error)
	ListPendingContributions(ctx context.Context, limit int32) ([]store.Contribution, error)
	ContributionMonthTotals(ctx context.Context, accountID string) (int64, int64, error)
	CountContributionsThisMonth(ctx context.Context, accountID string) (int64, error)
	GetContribution(ctx context.Context, id string) (store.Contribution, error)
	ApproveContributionAndCredit(ctx context.Context, id string, rewardMicros int64, reviewedBy string) (bool, error)
	RejectContribution(ctx context.Context, id, reason, reviewedBy string) (bool, error)
}

// ContributionRates mirrors the config block; kept as its own type so the API
// layer does not import cmd/controlplane.
type ContributionRates struct {
	Post, Video, Modpack   int64
	AccountCap, ProgramCap int64
	MonthlyLimit           int
}

// cheapestEnabledRate is the smallest positive tariff in the catalog, or 0 when
// every kind is switched off. "Is the program still open?" has to be measured
// against it: a cap with $10 of headroom is open for a $10 post and closed for a
// $30 video, and the panel needs one honest answer instead of that arithmetic.
func (r ContributionRates) cheapestEnabledRate() int64 {
	best := int64(0)
	for _, v := range []int64{r.Post, r.Video, r.Modpack} {
		if v > 0 && (best == 0 || v < best) {
			best = v
		}
	}
	return best
}

// RewardFor returns the tariff for a catalog kind, 0 for anything else.
func (r ContributionRates) RewardFor(kind string) int64 {
	switch kind {
	case "post":
		return r.Post
	case "video":
		return r.Video
	case "modpack":
		return r.Modpack
	}
	return 0
}

// AutoTopUp — настройки автопополнения + spend-forecast (rail 1).
type AutoTopUp interface {
	GetAutoTopUpSettings(ctx context.Context, accountID string) (store.AutoTopUpSettings, error)
	UpsertAutoTopUpSettings(ctx context.Context, a store.AutoTopUpSettings) error
	WalletBurn7d(ctx context.Context, accountID string) (burnMicros int64, activeDays int32, err error)
}

// SpendCap is the store port for the monthly metered-spend cap (spend-cap
// spec, Task 6): the account's configured ceiling, its setter, and the live
// month-to-date metered spend used to show "$X of $Y spent this month" in
// the panel. Satisfied by *store.Store.
type SpendCap interface {
	SpendCap(ctx context.Context, accountID string) (int64, error)
	SetSpendCap(ctx context.Context, accountID string, capMicros int64) error
	MonthSpend(ctx context.Context, accountID string) (int64, error)
}

// FreeWaitlist is the store port for the honest-scarcity free-tier waitlist
// (free-tier public funnel spec, Task B1/B3): join/lookup/position/leave for
// an account's single waitlist entry. Satisfied by *store.Store.
type FreeWaitlist interface {
	// InsertWaitlist idempotently adds accountID to region's waitlist (UNIQUE
	// account_id); inserted is false when the account was already on a list.
	InsertWaitlist(ctx context.Context, accountID, region string) (bool, error)
	// GetWaitlistByAccount returns accountID's entry, or nil if not on a list.
	GetWaitlistByAccount(ctx context.Context, accountID string) (*store.WaitlistEntry, error)
	// WaitlistPosition is accountID's 1-based FIFO position within its region,
	// or 0 if not on any list. Combined with the GetWaitlistByAccount call at
	// the call site (GetWaitlistStatus), this does extra store round-trips —
	// a Leave racing in between yields a briefly-stale position; accepted for
	// the pilot (B1 review note).
	WaitlistPosition(ctx context.Context, accountID string) (int, error)
	// DeleteWaitlist hard-removes accountID's entry (explicit Leave); a no-op
	// (not an error) when the account wasn't on a list.
	DeleteWaitlist(ctx context.Context, accountID string) error
	// OldestUnnotifiedWaitlist returns the oldest entry ACROSS ALL REGIONS
	// that hasn't been notified or claimed yet, or nil if none (Task B4's
	// slot-free notifier and periodic sweep). Selection is a single global
	// FIFO (scale-up spec §3.3): a slot opening in any free region notifies
	// the oldest waiter regardless of the region they joined for.
	OldestUnnotifiedWaitlist(ctx context.Context) (*store.WaitlistEntry, error)
	// MarkWaitlistNotified stamps notified_at on the entry with this id, once
	// its slot-open email has actually been sent (Task B4).
	MarkWaitlistNotified(ctx context.Context, id int64) error
	// MarkWaitlistClaimed stamps claimed_at on accountID's entry when it
	// successfully creates its free server (Task B4's claim-clear hook).
	MarkWaitlistClaimed(ctx context.Context, accountID string) error
}

// FreeReaperStore is the direct-to-store dependency for the free-tier reap
// warn-once marker (free-tier public funnel spec, Task B5). Bypasses the
// registry write-through cache the same way BackupStore does — reap_warned_at
// has no bearing on the proxy hot path (registry.Backend), so there's
// nothing for the in-memory cache to project. Satisfied by *store.Store.
type FreeReaperStore interface {
	// SetServerReapWarned stamps reap_warned_at = now() so a later sweep
	// never sends the "idle 27 days" warning twice for the same idle stretch.
	SetServerReapWarned(ctx context.Context, id string) (store.Server, error)
	// SetServerStartRequested stamps an owner's Start of a server that isn't
	// running, whether or not it comes up — the paid idle reaper's clock.
	SetServerStartRequested(ctx context.Context, id string) error
}

// Discord is the subset of *store.Store the Discord RPCs need (link + notifications).
type Discord interface {
	CreateDiscordLinkCode(ctx context.Context, code, accountID string, expiresAt time.Time) error
	RedeemDiscordLinkCode(ctx context.Context, discordUserID, code string) (string, error)
	ResolveDiscordAccount(ctx context.Context, discordUserID string) (string, error)
	GetDiscordLinkByAccount(ctx context.Context, accountID string) (store.DiscordLink, error)
	DeleteDiscordLink(ctx context.Context, accountID string) (int64, error)
	InsertNotification(ctx context.Context, n store.Notification) error
	ListPendingNotifications(ctx context.Context, limit int32) ([]store.PendingNotification, error)
	MarkNotificationsDelivered(ctx context.Context, ids []int64) error

	// Guild bindings (Discord community bot epic, Task 1/3): links a guild to
	// one of an account's servers for chat-bridge + whitelist-sync. See
	// internal/store/discordguild.go for the full contract of each method
	// (staleness semantics, account-scoping on delete, etc).
	UpsertGuildBinding(ctx context.Context, b store.GuildBinding) error
	GetGuildBinding(ctx context.Context, serverID string) (store.GuildBinding, error)
	ListGuildBindings(ctx context.Context, guildID string) ([]store.GuildBinding, error)
	ListBridgeBindings(ctx context.Context) ([]store.GuildBinding, error)
	DeleteGuildBinding(ctx context.Context, serverID, accountID string) (int64, error)
	MarkGuildBindingBroken(ctx context.Context, serverID string) error
	CreateGuildLinkCode(ctx context.Context, code, serverID, accountID string, expiresAt time.Time) error
	RedeemGuildLinkCode(ctx context.Context, code string) (serverID, accountID string, err error)
}

// FleetProvisioner provisions a burst node on demand (satisfied by *fleet.Manager).
// Injected via SetFleetManager; nil means fleet autoscaling is disabled.
type FleetProvisioner interface {
	Provision(ctx context.Context, region string, d fleet.Demand) (string, error)
	SpendSnapshot(ctx context.Context) fleet.SpendSnapshot
}

// startupReader is the read side of startup.Cache (set via SetStartupCache).
type startupReader interface {
	Get(id string) (startup.Progress, bool)
}

// RouterPort is the subset of *cluster.Router that api.Service uses for
// routing lifecycle and provisioning operations to the correct node.
type RouterPort interface {
	StartAsync(ctx context.Context, id string) error
	Hibernate(ctx context.Context, id string) error
	Restart(ctx context.Context, id string) error
	// HibernateAsync/RestartAsync are the panel-facing non-blocking variants:
	// the submit returns once the node accepted the job. Blocking Hibernate/
	// Restart stay for callers that must observe the actual stop (billing
	// enforcement, freeze, resize).
	HibernateAsync(ctx context.Context, id string) error
	RestartAsync(ctx context.Context, id string) error
	Provision(ctx context.Context, srv store.Server, usedPorts []int) (string, error)
	// ProvisionFresh is CreateServer's provision, and only CreateServer's: on
	// the node it moves anything already under the new id (a leftover data or
	// backup dir) aside instead of booting the new server on it
	// (cluster.Router.ProvisionFresh).
	ProvisionFresh(ctx context.Context, srv store.Server, usedPorts []int) (string, error)
	// Files
	ListFiles(ctx context.Context, serverID, path string) ([]cluster.FileEntry, error)
	// StatPath measures a subtree on the server's owning node.
	StatPath(ctx context.Context, serverID, path string) (cluster.StatResult, error)
	// GetServerBuild reports the jar installed on the server's owning node's
	// disk (read from itzg's manifest there) — the control node cannot see it.
	GetServerBuild(ctx context.Context, srv store.Server) (cluster.ServerBuild, error)
	ReadFile(ctx context.Context, serverID, path string) ([]byte, bool, error)
	WriteFile(ctx context.Context, serverID, path string, content []byte) error
	// CreateFile is WriteFile's exclusive-create twin: refuses
	// (files.ErrDestinationExists, surfaced by fileErr as AlreadyExists)
	// instead of silently overwriting when path is already occupied.
	CreateFile(ctx context.Context, serverID, path string, content []byte) error
	DeleteFile(ctx context.Context, serverID, path string) error
	RenamePath(ctx context.Context, serverID, from, to string) error
	Mkdir(ctx context.Context, serverID, path string) error
	CopyPath(ctx context.Context, serverID, from, to string, maxBytes int64) (int64, error)
	// ExtractArchive lays out an archive already uploaded under the server's
	// data dir into destRel, merging with what's there. capBytes/maxEntries
	// are computed here from account state the node has no view of (quota
	// headroom); the node still clamps to its own ceilings, this just passes
	// real values rather than relying on that clamp.
	ExtractArchive(ctx context.Context, serverID, archiveRel, destRel string, capBytes int64, maxEntries int) (backup.Extracted, error)
	// Console
	RunCommand(ctx context.Context, serverID, cmd string) (string, error)
	// RunConsoleCommand runs cmd the way an owner typing in the panel console
	// expects: prefers the container's console-in pipe, falls back to RCON.
	RunConsoleCommand(ctx context.Context, serverID, cmd string) (out string, delivery string, err error)
	// ServerLogs returns docker log lines with cursor-based pagination.
	ServerLogs(ctx context.Context, serverID, cursor string, tail int) (lines []string, nextCursor string, containerMissing bool, err error)
	// Reset
	ResetWorld(ctx context.Context, serverID string) error
	// CommitWorldImport and DiscardWorldImport are the second phase of a
	// world import (R-N4 B7b): the files the world-import route staged on
	// nodeID are swapped into the server's data dir — only while nodeID is
	// still its node (cluster.ErrStagedElsewhere otherwise) — or dropped,
	// wherever the server is by then.
	CommitWorldImport(ctx context.Context, nodeID, serverID string) error
	DiscardWorldImport(ctx context.Context, nodeID, serverID string) error
	// Install
	BeginInstall(ctx context.Context, serverID string) (bool, error)
	// Backups
	CreateBackup(ctx context.Context, serverID, kind string) (cluster.BackupMeta, error)
	// ListBackups reports what is physically on the owning node's disk —
	// distinct from BackupStore.ListBackups, which reads the central DB.
	// AdoptOrphanBackups diffs the two to find archives the DB has no row for.
	ListBackups(ctx context.Context, serverID string) ([]cluster.BackupMeta, error)
	RestoreBackup(ctx context.Context, serverID, backupID string) error
	DeleteBackup(ctx context.Context, serverID, backupID string) error
	// Deprovision removes the container for serverID on the owning node.
	Deprovision(ctx context.Context, serverID string) error
	// DeprovisionKeepBackup removes the container + data dir for serverID like
	// Deprovision, but preserves the backup directory (Task B5's free-tier
	// reaper: backup-then-delete must not destroy the backup it just took
	// before the nightly offsite-mirror cron can copy it to R2).
	DeprovisionKeepBackup(ctx context.Context, serverID string) error
	// CapacityForNode returns the capacity snapshot for the named node, or
	// false when the node is unknown / not yet registered.
	CapacityForNode(nodeID string) (lifecycle.CapacitySnapshot, bool)
	// DirSizeMB measures a server's data dir on the node that CURRENTLY owns
	// it (routed, like every other per-server RouterPort call). Used by
	// StartServer's reactive migrate-on-capacity-refusal rescue (task 13) for
	// a LIVE size check — never trust the periodic sweep's stale
	// srv.DiskUsageMB for this decision. exists=false means no data dir at
	// all on that node (e.g. a server that has never been baked), not zero
	// bytes of a real, existing dir, and not an error.
	DirSizeMB(ctx context.Context, id string) (mb int64, exists bool, err error)
	// Diagnose runs one lag diagnosis on the node that CURRENTLY owns
	// serverID (lag-diagnostics Task 8/9) — the CPU-throttle/GC/heap platform
	// block plus, where the core supports it, the entity/mobcap content
	// census. An error means "unknown": the caller must record nothing, never
	// an empty (and therefore falsely "clean") Snapshot.
	Diagnose(ctx context.Context, serverID string) (diagnose.Snapshot, error)
	// Database operations (Ф4 MySQL feature).
	// CreateDatabase provisions a new MySQL/MariaDB database on the owning node
	// and returns the host and port the container should use to connect.
	CreateDatabase(ctx context.Context, serverID, dbName, dbUser, password string) (host string, port int32, err error)
	// DropDatabase removes the database and user on the owning node.
	DropDatabase(ctx context.Context, serverID, dbName, dbUser string) error
	// RotateDatabasePassword updates the password for dbUser on the owning node.
	RotateDatabasePassword(ctx context.Context, serverID, dbUser, password string) error
	// RenameServerOnNode renames a stopped server on the named node (ADR-0083).
	RenameServerOnNode(ctx context.Context, nodeID, oldID, newID string) error
}

// BackupStore is the central-DB side of backup metadata (insert/list/delete,
// and Keep). Satisfied by *store.Store.
type BackupStore interface {
	InsertBackup(ctx context.Context, b backup.Backup) error
	ListBackups(ctx context.Context, serverID string) ([]backup.Backup, error)
	DeleteBackup(ctx context.Context, id string) error
	// SetBackupPinned keeps (at is when) or unkeeps (nil) serverID's backup
	// id; backup.ErrNotFound when it is not serverID's.
	SetBackupPinned(ctx context.Context, serverID, id string, at *time.Time) error
}

// DatabaseStore is the central-DB side of managed-database metadata (Ф4).
// Satisfied by *store.Store.
type DatabaseStore interface {
	CreateServerDatabase(ctx context.Context, db store.ServerDatabase) (store.ServerDatabase, error)
	GetServerDatabase(ctx context.Context, serverID string) (store.ServerDatabase, error)
	DeleteServerDatabase(ctx context.Context, serverID string) error
	SetServerDatabasePassword(ctx context.Context, serverID, password string) (store.ServerDatabase, error)
}

// Service implements the ControlPlane gRPC service over a Cache and a Controller.
type Service struct {
	pb.UnimplementedControlPlaneServer
	cache         Cache
	ctl           Controller
	billing       Billing
	prov          Provisioner
	metrics       Metrics
	auth          Auth
	mods          Mods
	backupStore   BackupStore
	catalog       Catalog
	admin         Admin
	members       Members
	discord       Discord
	apiKeys       ApiKeys
	networks      NetworksStore // server-networks store port (ADR-0050); nil until SetNetworksStore
	deviceCodes   DeviceCodes
	checkout      Checkout
	referrals     Referrals
	contributions Contributions
	contribRates  ContributionRates
	autotopup     AutoTopUp
	spendCap      SpendCap
	waitlist      FreeWaitlist
	reaperStore   FreeReaperStore // free-tier reap warn-marker store (Task B5); nil = ReapUnusedFreeServers no-ops
	startupCache  startupReader
	router        RouterPort
	// extractLimiter admits at most one in-flight ExtractArchive per account —
	// the operation loads the owning node's disk and CPU, and every other
	// tenant on that node shares both, so a second concurrent extract for the
	// same account is refused rather than queued. It ALSO caps the total
	// number in flight across the whole process (constructed with max=2, see
	// NewService) — Acquire's "global" reason is what fires there, distinct
	// from its "account" reason above, and ExtractArchive answers each with
	// its own text (extractAccountBusyText/extractGlobalBusyText) so a
	// refusal never claims an account has something running when the
	// process-wide cap was what's actually full (review Important 4,
	// 2026-09-07 — an earlier version discarded the reason with `ok, _ :=`).
	// Nil-safe (a Service built without NewService, e.g. some older test
	// constructions, simply skips the limiter) the same way router-adjacent
	// optional fields are elsewhere.
	extractLimiter *provision.ImportLimiter
	buildProbe     BuildProbe      // nil = jar updates never requested (see requestBuildUpdateIfVendorUp)
	modsProbe      ModsProbe       // nil = the window is never opened for Modrinth projects (see requestBuildUpdateIfVendorUp)
	mcversions     MCVersions      // nil = static fallback (see ListMinecraftVersions)
	domain         string          // public game domain (e.g. "truetick.gg"); "" = bare-label hostnames
	dns            clouddns.Client // per-server DNS record manager (region-less hostnames); nil = disabled

	// regionlessEnabled reports whether region-less <id>.<domain> addressing is
	// fully configured (domain + Cloudflare creds); false = legacy per-node
	// form, fully inert.
	regionlessEnabled bool
	backupRetention   int // number of backups to retain per server (0 = disabled)

	// ops serialises the long, disk-heavy snapshot/restore operations
	// per-server (opGuard, Task 2) with a fail-fast contract: a concurrent
	// CreateBackup for the same server is rejected immediately (FailedPrecondition)
	// rather than queued. Always non-nil — initialised in NewService.
	ops *opGuard
	// worldChanges is serverID → the world change holding its choice of
	// world (markWorldChange); worldChangeMu orders marks against level-name
	// writes (patchProperties).
	worldChanges  sync.Map
	worldChangeMu sync.Mutex

	// backupOpTimeout bounds a detached snapshot/restore (Task 3): the RPC
	// that started it is long gone by the time a 13-18 GB world finishes
	// (the panel aborts long ops at 120s; the snapshot takes ~3 min), so this
	// is the only thing that stops a wedged operation. Defaults to 30 minutes
	// in NewService; SetBackupOpTimeout overrides it from config.
	backupOpTimeout time.Duration

	// auditWriteTimeout bounds each detached-backup audit write in
	// CreateBackup (Task 3 round 2/3). Internal safety bound, not an operator
	// knob — deliberately NOT wired into config/yaml. Defaults to 5 seconds
	// in NewService; SetAuditWriteTimeout overrides it (tests only, so far).
	auditWriteTimeout time.Duration

	// backupHandoffWait is how long CreateBackup/RestoreBackup hold the request
	// open before letting the operation finish on its own and answering
	// codes.DeadlineExceeded (the 504 the panel renders as "still running").
	// Same shape and same rationale as auditWriteTimeout: an internal bound,
	// deliberately NOT wired into config/yaml. It was a package const until the
	// whole-branch review (I4) pointed out that this made the branch's headline
	// behaviour — the handoff itself — unreachable from any test. Defaults to
	// 100 seconds in NewService; SetBackupHandoffWait overrides it (tests only).
	backupHandoffWait time.Duration

	// now is the injectable clock, originally added for the free-tier reaper
	// (ReapUnusedFreeServers, Task B5) and now also used by ResizeServerRam's
	// ADR-0045 flat-upsize proration (resize.go) — every other Service method
	// still calls time.Now()/time.Since() inline. Defaults to time.Now in
	// NewService; tests in this package may overwrite it directly (no setter
	// needed — freereaper_test.go and resize_test.go are package api) to
	// simulate elapsed idle time / a fixed billing day without a real clock
	// dependency.
	now func() time.Time

	// onServerDeleted, when set, is invoked after a server row is deleted so
	// collaborators can drop per-server state (e.g. the idle monitor's entry,
	// which would otherwise leak across create/delete churn). Nil-safe.
	onServerDeleted func(id string)

	// onModVerdictsInvalidated, when set, is invoked from
	// applyServerVersion right after a version/type change actually
	// invalidated one or more of a server's plugin-install verdicts. internal/api
	// cannot import internal/modcheck directly to call SweepServer itself — that
	// package's Store port is satisfied by *store.Store, and wiring it in here
	// would need a second, narrower Mods-shaped dependency just for this one
	// call, for a subsystem this package otherwise has no reason to know about.
	// A callback set from main.go (the same shape as onServerDeleted /
	// pressureSignal) keeps the coupling one-directional: main.go knows about
	// both api.Service and modcheck.Checker, neither package needs to know
	// about the other. Nil-safe; wired in main.go to fire SweepServer in its
	// own goroutine on the process-lifetime ctx, never on this call's request
	// context, so a slow catalog can never block or fail the version-change RPC.
	onModVerdictsInvalidated func(serverID string)

	// Abuse gates (ADR-0020). A non-positive cap/disk value disables that gate.
	maxServersPerAccount int
	minFreeDiskMB        int64
	signupCreditMicros   int64
	dataRoot             string
	freeDiskFn           func(string) (int64, error)
	totalDiskFn          func(string) (int64, error)
	cpuTiers             lifecycle.CPUTiers
	diskTiers            lifecycle.DiskTiers
	globalDiskMB         int64

	// Billing display/proration rates (µ$), wired from the same config the
	// billers use — one source of price (ADR-0045). Zero = quote shows 0.
	meterRateMicrosPerGBHour int64
	flatRateMicrosPerGBMonth int64

	// maxDiscountBps is the policy ceiling AdminSetAccountDiscount enforces
	// (ADR-0076, config maxDiscountBps). 0 = no discount can be set.
	maxDiscountBps int32

	// freeGrantSeconds is the monthly free-tier awake-hour grant (cfg.FreeGrantHours
	// * 3600), surfaced verbatim by GetFreeUsage (free-tier spec, Task 9). Zero
	// means unconfigured (GetFreeUsage still returns the honest used_seconds;
	// grant_seconds reads 0, not an invented default). Wired via SetFreeGrantSeconds.
	freeGrantSeconds int64

	// referralRefereeBonusMicros is the referee-side activation bonus (Gate 1,
	// "activation" spec) credited on email-verify when the account was referred.
	// Zero disables the bonus entirely (VerifyEmailByToken treats <=0 as off).
	// Wired post-construction via SetReferralConfig (see cmd/controlplane/main.go).
	referralRefereeBonusMicros int64

	// referralMaxPerReferrer caps how many completed referrals a single referrer
	// may be credited for; forwarded into CreateUserAccount on signup so an
	// inbound referral over the cap silently doesn't attach. Zero effectively
	// disables new attachments (CountCompletedReferralsByReferrer >= 0 always).
	// Wired post-construction via SetReferralConfig.
	referralMaxPerReferrer int

	// Email verification (ADR-0020 layer 2). mailer == nil means no email is sent
	// (verification links unavailable); emailVerifyRequired gates start/bake only
	// when true (symmetric to the balance gate); publicBaseURL builds the link.
	mailer              email.Mailer
	emailVerifyRequired bool
	publicBaseURL       string

	// Support widget (spec 2026-07-03): destination inbox + its 5/hour
	// window limiter. Both set via SetSupportEmail; empty supportEmail (or a
	// nil mailer) leaves SubmitSupportRequest in FailedPrecondition.
	supportEmail   string
	supportLimiter *windowLimiter

	// nodeMu guards nodeRegistry and nodeByID against concurrent reads/writes.
	// SetNodeRegistry (writer) acquires a write lock; all readers take a read lock.
	// Use a dedicated mutex — do NOT reuse any other mutex on Service.
	nodeMu sync.RWMutex

	// nodeRegistry maps region → every active store.Node of that region,
	// sorted by ID (deterministic order; multi-node spec §2.1). Populated via
	// SetNodeRegistry (called from main.go after listing nodes). An empty map
	// means region selection always fails (no nodes configured). Consumers
	// that only need one node use nodesForRegion(region)[0] — see that
	// function's doc for the interim single-node semantics. Must be accessed
	// under nodeMu.
	nodeRegistry map[string][]store.Node

	// nodeByID maps nodeID → store.Node (inverse of nodeRegistry).
	// Built by SetNodeRegistry alongside nodeRegistry so toPB can resolve
	// Region and NodeLabel from a server's NodeID without a store round-trip.
	// Must be accessed under nodeMu.
	nodeByID map[string]store.Node

	// localNodeID is the store.Node ID this control-plane process runs as
	// (cfg.NodeID in main.go), set via SetLocalNodeID. ListRegions uses it to
	// know which region's capacity snapshot is THIS host's own, so it can
	// probe real disk numbers (probeDisk) the same way GetCapacity does — the
	// router boundary (lifecycle.CapacitySnapshot) carries no disk fields for
	// any node, local or remote. Empty string ("" not set) means no region is
	// treated as local; disk stays at the honest zero value for all of them.
	localNodeID string

	// resolver looks up Mojang UUIDs for offline/online whitelist adds.
	resolver *players.Resolver

	// Discord redeem rate-limit (lazy-init via redeemLimiter). redeemLimit/
	// redeemWindow override the defaults (defaultRedeemLimit/Window) when > 0;
	// tests set them low. See internal/api/discord.go.
	redeemOnce   sync.Once
	redeem       *redeemAttempts
	redeemLimit  int
	redeemWindow time.Duration

	// Extra-port derivation offsets + per-server cap (extra-ports feature).
	// Set via SetExtraPortConfig after construction; zero means feature is
	// unconfigured (toPB emits zero host ports, Add handler uses a max of 0 =
	// unlimited — harmless until configured).
	extraPortBaseOffset    int
	extraPortStride        int
	maxExtraPortsPerServer int

	// Custom domains (spec 2026-09-08-custom-domains-design.md). Set via
	// SetCustomDomainConfig after construction. maxDomainsPerServer mirrors
	// maxExtraPortsPerServer's convention exactly: the gate only fires when it
	// is >0, so zero (a Service built without calling the setter — every test
	// that doesn't, and any construction that predates config wiring) means
	// "unlimited", not "refuse every add". In production config.go always
	// applies a positive default (3), so this only matters before that wiring
	// runs. domainFailuresBeforeDemote/domainCheckInterval are read by the
	// verification sweep (a later task), not by this task's RPCs, but are
	// wired here together since they come from the same config block.
	maxDomainsPerServer        int
	domainFailuresBeforeDemote int
	domainCheckInterval        time.Duration

	// domainResolver is the DNS surface ReconcileDomains checks against
	// (domainscheck.go, Task 6). Defaults to &net.Resolver{} in NewService,
	// which satisfies domainverify.Resolver as-is (no adapter needed).
	// Package api's tests overwrite this field directly (no setter, same
	// convention as `now` above) with a fake so they never touch live DNS.
	domainResolver domainverify.Resolver

	// domainFailuresMu guards domainFailures.
	domainFailuresMu sync.Mutex
	// domainFailures counts CONSECUTIVE non-timeout failed checks for a
	// VERIFIED domain since its last successful check, keyed by domain alone
	// (server_domains.domain is the table's PRIMARY KEY, migration 0076 — a
	// domain belongs to exactly one server fleet-wide, so there is no
	// collision to disambiguate with a server id).
	//
	// This lives in memory, on the running process, and NOT as a column on
	// server_domains, on purpose: the count is a property of THIS PROCESS'S
	// CURRENT RUN, not a fact about the domain. It resets to zero on every
	// restart — which is fine, even correct: the next pass re-measures
	// reality from scratch, and an operator bounce forgiving a domain's bad
	// streak is not a bug. Persisting it would need a migration for a number
	// that is not supposed to survive anything, and its only consumer
	// (ReconcileDomains, in this same process) never needs to read a stale
	// value written by a process that already exited. Do not "fix" this by
	// adding a column — see ReconcileDomains for the full read/reset/bump
	// lifecycle.
	//
	// Task 6 review, finding 3: taken together with a 6h checkInterval, a
	// counter that resets on every restart made demotion close to
	// unreachable in production — this repo ships several releases a week,
	// and failuresBeforeDemote=3 consecutive checks needed ~18h of
	// UNINTERRUPTED uptime to ever fire even at 6h (worse at the old 24h
	// default). The fix is NOT to persist the counter (that would still be
	// the wrong kind of state — see above); it's to seed it from evidence
	// the row already carries across a restart: server_domains.last_error is
	// written on every failing pass (the steady-state write), so a VERIFIED
	// row whose last_error is already non-empty when this process sees it
	// for the FIRST time is proof at least one failure already happened
	// before this process started. recheckDomain seeds the in-memory streak
	// at 1 (instead of the zero-value 0) for exactly that first-observation
	// case, so it takes one fewer failing pass post-restart to reach
	// threshold — the counter itself still starts at zero every restart, but
	// it no longer has to re-earn evidence the row already recorded.
	domainFailures map[string]int

	// experimentalTypes gates hidden server types (PUMPKIN) to specific
	// accounts: type -> set of account ids. Set via SetExperimentalTypes after
	// construction (from dataPlane.experimentalTypes). Absent/empty entry =
	// closed to everyone, so a forgotten config never silently opens the type.
	experimentalTypes map[string]map[string]bool

	// sftpPort is the advertised SFTP port returned in SftpCredential responses.
	// Set via SetSftpConfig after construction (from dataPlane.sftp.listen).
	sftpPort int

	// fleet provisions burst nodes on demand (fleet autoscaling).
	// Wired via SetFleetManager after construction; nil when feature is disabled.
	fleet FleetProvisioner

	// pressureSignal, when set, is called at capacity-rejection sites to signal
	// the autoscaler that a region needs an extra node. Nil-safe; inert when unset.
	pressureSignal func(region string, d fleet.Demand)

	// networkPortFrom/networkPortTo bound the node-local Velocity edge port
	// range AttachServer allocates from (task-3, ADR-0050 phase 1b
	// port-routing). Set via SetNetworkPortRange after construction (from
	// dataPlane.networkPortRange). Zero/zero (unset) means AttachServer will
	// always fail with ResourceExhausted — SetNetworkPortRange is wired
	// unconditionally in main.go (config validation defaults it to
	// 33000-33999), so this only matters for tests that construct a Service
	// directly and skip the setter.
	networkPortFrom int
	networkPortTo   int

	// extPortFrom/extPortTo bound the node-local public external-backend port
	// range SetExternalBackend allocates from (external-backend-port work,
	// phase 2). Set via SetExternalBackendPortRange after construction (from
	// dataPlane.externalPortRange). Zero/zero (unset) means enabling will
	// always fail with ResourceExhausted — main.go wires this unconditionally
	// (config validation defaults it to 33000-33511), same as networkPortFrom/To.
	extPortFrom int
	extPortTo   int

	// scheduleStore is the central-DB side of schedule CRUD (Ф3).
	// Wired via SetScheduleStore after construction.
	scheduleStore ScheduleStore

	// scheduleRunner executes a schedule action on demand (run-now path).
	// Wired via SetScheduleRunner after construction.
	scheduleRunner ScheduleRunner

	// databaseStore is the central-DB side of managed-database CRUD (Ф4).
	// Wired via SetDatabaseStore after construction.
	databaseStore DatabaseStore

	// auditStore is the central-DB side of server audit log CRUD (Ф7).
	// Wired via SetAuditStore after construction.
	auditStore AuditStore

	// forensics is the central-DB side of the server_events forensic log
	// (admin forensics, Task 4). Wired via SetForensicsStore after
	// construction (mirrors SetAuditStore). Nil means AdminServerTimeline
	// contributes no system-event entries (audit entries still show).
	forensics ForensicsStore

	// adminOps is the central-DB side of the admin-ops surface (freeze/unfreeze,
	// slice 3 of the admin revamp). Wired via SetAdminOpsStore after
	// construction (mirrors SetForensicsStore). Nil disables the freeze
	// pre-checks in CreateServer/StartServer/RestartServer AND the admin-ops
	// RPCs added by later tasks in this epic — existing tests/deployments that
	// never call the setter are unaffected.
	adminOps AdminOpsStore

	// adminAnalytics is the central-DB side of the admin growth-dashboard
	// analytics surface (admin analytics, slice 4, Task 2). Wired via
	// SetAdminAnalyticsStore after construction (mirrors SetAdminOpsStore).
	// nil means AdminAnalytics returns Internal — the RPC is useless without it.
	adminAnalytics AdminAnalyticsStore

	// adminInsights backs the admin analytics v2 RPCs (overview / activity /
	// cohorts). nil → those RPCs return Internal.
	adminInsights AdminInsightsStore

	// SSE log streaming (Stage 3b). Zero values → sseDefault* constants in sselogs.go.
	sseMaxStreams   int           // per-key concurrent stream cap (default 3)
	sseMaxDuration  time.Duration // max stream lifetime (default 30m)
	ssePollInterval time.Duration // cursor-poll cadence (default 1s)

	// mover runs the node-move pipeline for the admin-only MigrateServer RPC
	// (node-rebalance, task 7). Wired via SetMover after construction (mirrors
	// SetAdminOpsStore); nil means MigrateServer always fails Internal
	// ("node migration is not configured") instead of panicking.
	mover Mover

	// moves reports whether a node move is currently in flight for a server
	// (owner-move-on-capacity-refusal, task 4). Wired via SetMoveWatcher after
	// construction with the SAME *servermove.Inflight main.go hands to
	// servermove.New; nil means toPB's Moving is always false, the correct
	// answer for a control-plane with no mover wired.
	moves MoveWatcher

	// names is the ADR-0083 namespace store (server_names). Wired via
	// SetNameStore; nil means renames are unconfigured.
	names NameStore
	// renameLatch: the in-flight set a rename holds both ids in — the SAME
	// *servermove.Inflight moves use, so wakes, writes and moves stay out.
	renameLatch RenameLatch
	// renameOwnerEnabled gates the owner path (config serverRenameOwnerEnabled);
	// platform admins may always rename.
	renameOwnerEnabled bool
	// renameStuck holds the renames left incomplete (old id -> record) whose
	// two ids stay in renameLatch until a retry of the same pair or the
	// settler (SettleHeldRenames) settles them (Task 16 ruling R4). The map is
	// in memory; its durable half is server_rename_intents, from which main
	// re-latches and RestoreHeldRenames re-records every pair after a restart
	// (Task 16b). Guarded by renameStuckMu.
	renameStuckMu sync.Mutex
	renameStuck   map[string]*stuckRename
	// renameUnrecorded holds intents latched at boot whose rows could not be
	// read yet; SettleHeldRenames retries their records. Guarded by
	// renameStuckMu.
	renameUnrecorded map[string]store.RenameIntent
	// renameInFlight marks ids latched by a FRESH rename attempt that has not
	// yet reached settleRename (M5): a fresh attempt is not stuck until it
	// fails, so renameStuck/renameUnrecorded alone would answer false for the
	// entire span of a rename that is simply running. Guarded by
	// renameStuckMu, like the two maps above.
	renameInFlight map[string]bool
	// renameAlert sends the operator alert for a pair that stays held
	// (SetRenameAlert); nil sends nothing.
	renameAlert func(subject, body string)
	// renameRereadWait pauses between the commit re-reads of ruling R3; nil =
	// time.Sleep. Tests record instead of sleeping.
	renameRereadWait func(time.Duration)

	// regionMoveStore stamps region_changed_at once ChangeServerRegion's
	// background pipeline completes (ADR-0079, task 8). Wired via
	// SetRegionMoveStore after construction (mirrors SetFreeReaperStore); nil
	// means a completed region change never stamps the cooldown column — see
	// RegionMoveStore's own doc (regionmove.go) for why this is a narrow,
	// direct-to-store port rather than a Cache method.
	regionMoveStore RegionMoveStore

	// moveSizeCache memoises the LIVE data-dir measurement the move offer
	// displays (ownermove.go's moveSizeMB), guarded by moveSizeMu. Not a
	// convenience: router.DirSizeMB is a full filepath.WalkDir on the node
	// holding the server, and the panel re-renders the server detail page
	// every 4 s per open tab — so before this cache the customer whose node
	// is already full made that node walk their entire world tree fifteen
	// times a minute, degrading the running servers of everyone else on the
	// same box (final fix wave, IMPORTANT 3). A world does not meaningfully
	// change size inside moveSizeTTL.
	moveSizeMu    sync.Mutex
	moveSizeCache map[string]moveSizeEntry

	// moveRegionsCache memoises ListServerMoveRegions' per-server verdict set
	// for the same moveSizeTTL, guarded by moveRegionsMu — same shape, same
	// reason, one field over (whole-branch review, IMPORTANT 8). Every verdict
	// reaches router.CapacityForNode, an uncached live cluster GetCapacity per
	// candidate node, and the panel re-renders the server detail page every
	// 4 s per open tab. See moveRegionVerdicts (regionmove.go) for why a
	// verdict up to a minute stale is the right trade.
	moveRegionsMu    sync.Mutex
	moveRegionsCache map[string]moveRegionsEntry

	// tickHistory is the central-DB side of the minute-bucket tick history
	// (honest-tick-metrics Task 5's server_tick_minutes, written by the Task 6
	// aggregator). Wired via SetTickHistoryStore after construction (mirrors
	// SetForensicsStore); nil means GetServerTickHistory always fails Internal
	// instead of panicking.
	tickHistory TickHistoryStore

	// diagnostics is the central-DB side of lag-diagnosis snapshots
	// (lag-diagnostics Task 5/9's server_diagnostics). Wired via
	// SetDiagnosticsStore after construction (mirrors SetTickHistoryStore
	// above); nil means ListServerDiagnostics/RunServerDiagnostic always fail
	// Internal instead of panicking.
	diagnostics DiagnosticsStore

	// diagnoseGuard closes the check-then-act race a DB-only cooldown check
	// cannot close on its own (review Important 1, lag-diagnostics Task 9):
	// see RunServerDiagnostic's own comment for the full reasoning. Reuses
	// windowLimiter (onboardlimit.go) — the same in-process, mutex-guarded,
	// atomic test-and-set already used for the signup/login/device-code
	// limiters — keyed by server id instead of client IP, limit=1 per
	// manualDiagnosticCooldown. Always non-nil (constructed in NewService).
	diagnoseGuard *windowLimiter

	// popular is the used_here badge source (BrowseProjects): the set of
	// catalog project ids installed on at least a threshold number of distinct
	// servers, refreshed lazily on read. Always non-nil — initialised in
	// NewService.
	popular *popularMods

	// TickWait reports (ADR-0105); nil until SetTickWaitStore. tickwaitLocalNode
	// is this box's node id, credited for uploads arriving from a private address.
	tickwait          TickWaitStore
	tickwaitLocalNode string
}

// NewService constructs a Service from a cache, a lifecycle controller, a billing
// store, a data-plane provisioner, a metrics collector, an auth store, a mods
// store, a backup store (central-DB side), a catalog service, an admin store,
// and a members store. The trailing args wire the abuse gates (ADR-0020):
// per-account server cap, min free disk (MB) on dataRoot, signup trial credit
// (micros), the data root path, and the free-disk probe. A nil freeDiskFn
// defaults to provision.FreeDiskMB; tests inject a stub. The next three args
// wire email verification (ADR-0020 layer 2): a mailer (nil = email off),
// whether verification gates start/bake, and the public base URL used to build
// the verify link. backupRetention is the number of backups to keep per server
// (0 disables central-side pruning). router routes node-local operations to the
// correct node.
func NewService(cache Cache, ctl Controller, billing Billing, prov Provisioner, metrics Metrics, auth Auth, mods Mods, backupStore BackupStore, cat Catalog, admin Admin, members Members, maxServersPerAccount int, minFreeDiskMB int64, signupCreditMicros int64, dataRoot string, freeDiskFn func(string) (int64, error), mailer email.Mailer, emailVerifyRequired bool, publicBaseURL string, cpuTiers lifecycle.CPUTiers, backupRetention int, router RouterPort) *Service {
	if freeDiskFn == nil {
		freeDiskFn = provision.FreeDiskMB
	}
	// totalDiskFn mirrors freeDiskFn: it has no constructor arg (keeps call-sites
	// unchanged) and always defaults to provision.TotalDiskMB; tests that need a
	// stub assign s.totalDiskFn directly after construction.
	return &Service{cache: cache, ctl: ctl, billing: billing, prov: prov, metrics: metrics, auth: auth, mods: mods, backupStore: backupStore, catalog: cat, admin: admin, members: members, maxServersPerAccount: maxServersPerAccount, minFreeDiskMB: minFreeDiskMB, signupCreditMicros: signupCreditMicros, dataRoot: dataRoot, freeDiskFn: freeDiskFn, totalDiskFn: provision.TotalDiskMB, mailer: mailer, emailVerifyRequired: emailVerifyRequired, publicBaseURL: publicBaseURL, cpuTiers: cpuTiers, backupRetention: backupRetention, router: router, extractLimiter: provision.NewImportLimiter(2), resolver: players.NewResolver(), domainResolver: &net.Resolver{}, now: time.Now, ops: newOpGuard(), diagnoseGuard: newWindowLimiter(1, manualDiagnosticCooldown), backupOpTimeout: 30 * time.Minute, auditWriteTimeout: 5 * time.Second, backupHandoffWait: 100 * time.Second,
		// 5 distinct servers before a project earns the badge, refreshed at most
		// every 15 minutes — both from
		// docs/superpowers/specs/2026-08-10-plugin-browse-and-provenance-design.md.
		// Freshness decides nothing here, so the TTL is not a config knob. The
		// threshold is five distinct SERVERS, not five accounts: the query groups
		// by server_id (internal/store PopularModProjects), so one account running
		// five servers with the same plugin lights the badge by itself. It raises
		// the floor above trivial single-server noise without claiming any account
		// diversity — this aggregate does not measure that.
		popular: newPopularMods(mods, 5, 15*time.Minute),
	}
}

// SetBackupOpTimeout bounds detached snapshot/restore work (Task 3). Zero or
// negative keeps the 30 minute default set in NewService.
func (s *Service) SetBackupOpTimeout(d time.Duration) {
	if d > 0 {
		s.backupOpTimeout = d
	}
}

// BackupOpBusy reports whether any operation holds serverID's guard — a
// snapshot, restore, rename, reap or world change (see opGuard). Exported for
// the adoption sweep, which must not touch a server whose archive may still be
// being written.
func (s *Service) BackupOpBusy(serverID string) bool { return s.ops.Busy(serverID) }

// BackupOpTryAcquire claims the per-server long-operation guard for serverID.
// Exported for the callers outside this package: the automatic backup sweep
// and backup schedules (cmd/controlplane), which must not snapshot a server
// while a user's backup, restore or world change runs on it — two concurrent
// multi-GB tars on one node, or a tar of a world being deleted, is exactly
// what opGuard exists to prevent — and the world-import handler. Same
// contract as opGuard.TryAcquire: the returned release is nil when ok is
// false, so callers must check ok before deferring anything.
func (s *Service) BackupOpTryAcquire(serverID string) (func(), bool) {
	return s.ops.TryAcquire(serverID)
}

// SetAuditWriteTimeout bounds each detached-backup audit write in
// CreateBackup (Task 3 round 3). Zero or negative keeps the 5 second default
// set in NewService. Test-only so far — deliberately not wired into config,
// since this is an internal safety bound, not an operator knob.
func (s *Service) SetAuditWriteTimeout(d time.Duration) {
	if d > 0 {
		s.auditWriteTimeout = d
	}
}

// SetBackupHandoffWait bounds how long CreateBackup/RestoreBackup hold the
// request open before handing the operation off (whole-branch review, I4). Zero
// or negative keeps the 100 second default set in NewService. Test-only —
// deliberately not wired into config, for the same reason as
// SetAuditWriteTimeout: this is an internal bound tied to the panel's own
// LONG_OP_TIMEOUT_MS, not an operator knob.
func (s *Service) SetBackupHandoffWait(d time.Duration) {
	if d > 0 {
		s.backupHandoffWait = d
	}
}

// SetStartupCache wires the boot-progress cache read by GetServer/ListServers.
func (s *Service) SetStartupCache(c startupReader) { s.startupCache = c }

// SetBillingRates wires the metered (µ$/GB-hour) and flat (µ$/GB-month)
// rates for resize quotes and ADR-0045 proration — the same values
// billing.New / billing.NewFlatBiller receive.
func (s *Service) SetBillingRates(meterMicrosPerGBHour, flatMicrosPerGBMonth int64) {
	s.meterRateMicrosPerGBHour = meterMicrosPerGBHour
	s.flatRateMicrosPerGBMonth = flatMicrosPerGBMonth
}

// SetMaxDiscountBps wires the policy ceiling for AdminSetAccountDiscount
// (config maxDiscountBps, ADR-0076). 0 = no discount can be set.
func (s *Service) SetMaxDiscountBps(bps int32) { s.maxDiscountBps = bps }

// SetSupportEmail wires the support-widget destination inbox and arms its
// limiter. Empty addr keeps the RPC disabled (FailedPrecondition).
func (s *Service) SetSupportEmail(addr string) {
	s.supportEmail = strings.TrimSpace(addr)
	if s.supportLimiter == nil {
		s.supportLimiter = newWindowLimiter(5, time.Hour)
	}
}

// SetExtraPortConfig wires the extra-port derivation offsets + per-server cap
// (extra-ports feature). Mirrors the dataPlane config; used by Add/RemoveServerPort
// and toPB. Call once from main.go after construction.
func (s *Service) SetExtraPortConfig(baseOffset, stride, max int) {
	s.extraPortBaseOffset = baseOffset
	s.extraPortStride = stride
	s.maxExtraPortsPerServer = max
}

// SetCustomDomainConfig sets the per-server domain cap, how many consecutive
// failed re-checks demote a verified domain, and how often the re-check runs
// (spec 2026-09-08-custom-domains-design.md). Call once from main.go after
// construction. maxPerServer=0 leaves the per-server cap unenforced (see the
// Service.maxDomainsPerServer field doc) — it is not a switch to disable
// custom domains, that gate is the plan allowlist in AddServerDomain.
func (s *Service) SetCustomDomainConfig(maxPerServer, failuresBeforeDemote int, checkInterval time.Duration) {
	s.maxDomainsPerServer = maxPerServer
	s.domainFailuresBeforeDemote = failuresBeforeDemote
	s.domainCheckInterval = checkInterval
}

// SetExperimentalTypes wires the hidden-type allowlist (dataPlane.experimentalTypes).
// Call once from main.go after construction; a nil/empty map keeps every
// experimental type closed to everyone.
func (s *Service) SetExperimentalTypes(m map[string][]string) {
	out := map[string]map[string]bool{}
	for typ, accounts := range m {
		set := map[string]bool{}
		for _, a := range accounts {
			set[a] = true
		}
		out[typ] = set
	}
	s.experimentalTypes = out
}

// experimentalTypeAllowed reports whether accountID may use serverType.
// Non-experimental types are always allowed; experimental ones only for
// allowlisted accounts.
func (s *Service) experimentalTypeAllowed(serverType, accountID string) bool {
	if !experimentalServerTypes[serverType] {
		return true
	}
	return s.experimentalTypes[serverType][accountID]
}

// SetSftpConfig sets the advertised SFTP port shown to clients (from dataPlane.sftp.listen).
func (s *Service) SetSftpConfig(port int) { s.sftpPort = port }

// SetNetworkPortRange wires the node-local Velocity edge port band
// AttachServer allocates from (task-3, ADR-0050 phase 1b port-routing; from
// dataPlane.networkPortRange, config.networkPortRange()). Call once from
// main.go after construction.
func (s *Service) SetNetworkPortRange(from, to int) {
	s.networkPortFrom = from
	s.networkPortTo = to
}

// SetDiscord wires the Discord link + notification store (gated to the bot RPCs).
func (s *Service) SetDiscord(d Discord) { s.discord = d }

// SetApiKeys wires the API key store (key-management RPCs, owner-only).
func (s *Service) SetApiKeys(a ApiKeys) { s.apiKeys = a }

// SetDeviceCodes wires the device-code store (CLI device-grant flow, ADR-0034).
func (s *Service) SetDeviceCodes(d DeviceCodes) { s.deviceCodes = d }

// SetCheckout wires the Paddle checkout client (panel overlay + CLI top-up link).
// When not set (PADDLE_API_KEY unset) CreateCheckoutLink returns FailedPrecondition.
func (s *Service) SetCheckout(c Checkout) { s.checkout = c }

// SetDomain sets the public game domain used to derive server hostnames in
// CreateServerFromTemplate (e.g. "<id>.truetick.gg"). Empty → bare-label id.
func (s *Service) SetDomain(d string) { s.domain = d }

// SetCloudDNS wires the per-server DNS record manager (region-less hostnames).
// Nil / unset disables all DNS record management (dev, or no Cloudflare token).
func (s *Service) SetCloudDNS(c clouddns.Client) { s.dns = c }

// SetRegionlessHostnames toggles region-less <id>.<domain> addressing. When false
// (default), servers keep the legacy per-node hostname and no DNS records are managed.
func (s *Service) SetRegionlessHostnames(on bool) { s.regionlessEnabled = on }

// SetBuildProbe wires the latest-build probe. nil → jar updates are never
// requested and servers keep booting whatever is on disk (safe default).
func (s *Service) SetBuildProbe(p BuildProbe) { s.buildProbe = p }

// SetModsProbe wires the Modrinth liveness probe. nil → the owner's update
// window is never opened for a server's Modrinth projects, and they keep
// booting from what is on disk.
func (s *Service) SetModsProbe(p ModsProbe) { s.modsProbe = p }

// modrinthRefs lists srv's Modrinth rows the way BuildEnv joins them into
// MODRINTH_PROJECTS; nil when there is no probe to ask them of. An error means
// the rows could not be read, and the caller must not open the window on it: a
// windowed boot of rows nobody probed is the failure the window exists to gate.
func (s *Service) modrinthRefs(ctx context.Context, srv store.Server) ([]string, error) {
	if s.modsProbe == nil || s.mods == nil {
		return nil, nil
	}
	rows, err := s.mods.ListServerMods(ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	if cluster.SkipFatalModsEnabled() {
		// provision.Spec builds the container env from the same filtered set;
		// a row the boot will never ask for must not hold the window shut.
		rows, _ = store.InstallableMods(rows)
	}
	var refs []string
	for _, m := range rows {
		if m.Source != "modrinth" {
			continue
		}
		ref := m.ProjectID
		if m.VersionSpec != "" {
			ref += ":" + m.VersionSpec
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// requestBuildUpdateIfVendorUp opens the time-boxed window that lets THIS boot
// take itzg's networked install path, but only when the vendor answered THIS
// call, right now — it asks buildProbe.LatestFresh, not Latest, specifically
// because Latest's ok=true can be a warm cache entry or a last-good-of-any-age
// fallback and would still read "up" straight through a real outage (a warm
// cache is not a rare case either: GetServerBuild calls Latest on every
// server-detail page load). LatestFresh bypasses both, so ok=true here really
// does mean the vendor just answered. That ordering is the fail-open: if
// fill.papermc.io is down (or merely slow enough that this call's own fetch
// doesn't land) we never open the window, so the start boots the on-disk jar
// and succeeds anyway.
//
// Callers must invoke this only after every gate that could still refuse the
// start has passed, and immediately before the call that actually issues it
// (router.StartAsync / router.Restart) — the boot decision (provision.installedFor)
// is made synchronously inside that same call, so the window must already be
// open by then. Best-effort by design — every failure here must leave the
// start working.
//
// The window also decides whether the boot re-resolves the server's Modrinth
// projects (provision.skipModrinthRun), so "the vendor" means every vendor the
// windowed boot would call: the jar vendor, for a server whose jar the window
// reinstalls (provision.JarUpdatable), and Modrinth, for a server with Modrinth
// rows. Each one that applies must have just answered; the two are asked
// concurrently so an outage costs the owner's request one probe deadline, not
// two. A server with neither never gets a window — for it the window would
// change nothing.
//
// Returns whether THIS call actually opened the marker. Callers use that to
// decide whether to clear it if the router call right after turns out to
// refuse the start (see clearBuildUpdateBestEffort) — a marker an EARLIER
// request legitimately opened must never be cleared by this one.
func (s *Service) requestBuildUpdateIfVendorUp(ctx context.Context, srv store.Server) bool {
	jar := provision.JarUpdatable(srv)
	refs, err := s.modrinthRefs(ctx, srv)
	if err != nil {
		log.Printf("requestBuildUpdateIfVendorUp: list mods %q: %v", srv.ID, err)
		return false
	}
	if !jar && len(refs) == 0 {
		return false
	}
	if jar && s.buildProbe == nil {
		return false
	}
	jarUp, modsUp := !jar, len(refs) == 0
	var wg sync.WaitGroup
	if jar {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, jarUp = s.buildProbe.LatestFresh(ctx, srv.Type, srv.Version)
		}()
	}
	if len(refs) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			modsUp = s.modsProbe.ModrinthFresh(ctx, refs, srv.Type, srv.Version)
		}()
	}
	wg.Wait()
	if !jarUp || !modsUp {
		return false
	}
	if _, err := s.cache.RequestBuildUpdate(ctx, srv.ID); err != nil {
		log.Printf("requestBuildUpdateIfVendorUp: request build update %q: %v", srv.ID, err)
		return false
	}
	return true
}

// clearBuildUpdateBestEffort undoes a jar-update marker THIS request opened,
// when the router call it was opened for (router.StartAsync / router.Restart)
// turns out to refuse the start. Those admission gates — over-quota, node
// capacity, low disk, free-pool/spend-cap — are checked deeper, inside that
// call (lifecycle.controller.admit), and are all transient: a disk sweep
// clears over-quota, capacity frees as other servers idle out, spend-cap and
// free-grant reset on a schedule. Leaving the marker open past a refused start
// would let a LATER, unrelated start (a player's wake) land inside the still-
// open 2-minute window and take the networked install path this branch exists
// to remove (review finding on Task 4, wake-offline-jar-boot).
//
// Best-effort by design, like requestBuildUpdateIfVendorUp: a failure to clear
// must never change what the caller returns — it only means the window stays
// open for up to its remaining lifetime, not that the refused start itself
// behaves any differently.
func (s *Service) clearBuildUpdateBestEffort(ctx context.Context, id string) {
	if _, err := s.cache.ClearBuildUpdate(ctx, id); err != nil {
		log.Printf("clearBuildUpdateBestEffort: clear build update %q: %v", id, err)
	}
}

// SetReferralConfig wires the referee-side activation bonus (Gate 1) forwarded
// into VerifyEmailByToken, and the per-referrer completed-referral cap forwarded
// into CreateUserAccount on signup. refereeBonusMicros <= 0 disables the bonus
// (VerifyEmail still succeeds; nothing is credited). Call once from main.go
// after construction.
func (s *Service) SetReferralConfig(refereeBonusMicros int64, maxPerReferrer int) {
	s.referralRefereeBonusMicros = refereeBonusMicros
	s.referralMaxPerReferrer = maxPerReferrer
}

// SetReferrals wires the referral-aggregate store read by GetReferralInfo.
// Call once from main.go after construction (mirrors SetDiscord/SetApiKeys).
func (s *Service) SetReferrals(r Referrals) { s.referrals = r }

// SetContributions wires the contribution store port and the reward table.
func (s *Service) SetContributions(c Contributions, r ContributionRates) {
	s.contributions = c
	s.contribRates = r
}

// SetAutoTopUp wires the auto-topup settings + spend-forecast store port
// (rail 1). Call once from main.go after construction (mirrors SetReferrals).
func (s *Service) SetAutoTopUp(a AutoTopUp) { s.autotopup = a }

// SetSpendCapStore wires the monthly spend-cap store port (spend-cap spec,
// Task 6). Named SetSpendCapStore (not SetSpendCap) because SetSpendCap is
// already the exported gRPC handler method — call once from main.go after
// construction (mirrors SetAutoTopUp).
func (s *Service) SetSpendCapStore(sc SpendCap) { s.spendCap = sc }

// SetFreeGrantSeconds wires the monthly free-tier awake-hour grant (seconds)
// read back verbatim by GetFreeUsage. Call once from main.go after construction
// with int64(cfg.FreeGrantHours)*3600 (mirrors SetAutoTopUp/SetReferralConfig).
func (s *Service) SetFreeGrantSeconds(seconds int64) { s.freeGrantSeconds = seconds }

// SetWaitlistStore wires the free-waitlist store port (free-tier public
// funnel spec, Task B3). Call once from main.go after construction (mirrors
// SetSpendCapStore).
func (s *Service) SetWaitlistStore(w FreeWaitlist) { s.waitlist = w }

// SetFreeReaperStore wires the free-tier reap warn-marker store port
// (free-tier public funnel spec, Task B5). Call once from main.go after
// construction (mirrors SetWaitlistStore).
func (s *Service) SetFreeReaperStore(r FreeReaperStore) { s.reaperStore = r }

// SetDiskQuota installs the per-tier disk table + global fallback used to compute
// each server's effective disk cap in toPB. Call once from main.go after
// construction (mirrors SetNodeRegistry). per-server-disk-quota.
func (s *Service) SetDiskQuota(tiers lifecycle.DiskTiers, globalMB int64) {
	s.diskTiers = tiers.Sorted()
	s.globalDiskMB = globalMB
}

// SetFleetManager injects the fleet provisioner (nil when fleet autoscaling is disabled).
func (s *Service) SetFleetManager(fp FleetProvisioner) { s.fleet = fp }

// SetPressureSignal installs the autoscaler scale-up hook (nil-safe).
func (s *Service) SetPressureSignal(fn func(region string, d fleet.Demand)) {
	s.pressureSignal = fn
}

// SetOnServerDeleted wires a hook invoked after DeleteServer removes a row, so
// collaborators (e.g. the idle monitor via mon.Forget) can drop per-server state.
func (s *Service) SetOnServerDeleted(fn func(id string)) { s.onServerDeleted = fn }

// SetOnModVerdictsInvalidated wires the hook applyServerVersion fires
// after a version/type change actually clears a server's plugin-install
// verdicts (main.go wires this to an async modcheck.SweepServer).
func (s *Service) SetOnModVerdictsInvalidated(fn func(serverID string)) {
	s.onModVerdictsInvalidated = fn
}

// SetLocalNodeID records cfg.NodeID (main.go) — the store.Node ID this
// control-plane process runs as. See the localNodeID field doc for why
// ListRegions needs it (real disk numbers require a local probe, and the
// router can't tell ListRegions which region snapshot is "this host").
func (s *Service) SetLocalNodeID(id string) { s.localNodeID = id }

// SetNodeRegistry loads the node list (typically from store.ListNodes at startup)
// and indexes EVERY active node per region, sorted by ID (multi-node spec
// §2.1). Called by main.go after wiring. It also builds the nodeByID
// reverse-index so toPB can resolve Region/NodeLabel from a server's NodeID
// without a store round-trip.
func (s *Service) SetNodeRegistry(nodes []store.Node) {
	byRegion := make(map[string][]store.Node, len(nodes))
	byID := make(map[string]store.Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
		if n.State == "active" {
			byRegion[n.Region] = append(byRegion[n.Region], n)
		}
	}
	for r := range byRegion { // deterministic placement order (spec §2.1)
		sort.Slice(byRegion[r], func(i, j int) bool { return byRegion[r][i].ID < byRegion[r][j].ID })
	}
	s.nodeMu.Lock()
	s.nodeRegistry = byRegion
	s.nodeByID = byID
	s.nodeMu.Unlock()
}

// nodesForRegion returns the region's active nodes in deterministic (ID)
// order — a copy, safe to range without holding nodeMu. Empty slice = the
// region isn't configured.
func (s *Service) nodesForRegion(region string) []store.Node {
	s.nodeMu.RLock()
	defer s.nodeMu.RUnlock()
	return append([]store.Node(nil), s.nodeRegistry[region]...)
}

// pickNodeForCreate selects the create-time node (spec §2.3). Free: first
// node with a free-pool budget AND an open per-node existence slot — the cap
// is per-node because wake slots are physically per-node (§2.2). Paid: the
// node with the least provisioned ram_mb (spread heuristic; the real
// resource guarantee stays wake-time admission per node, ADR-0042). A
// single-node region takes the fast path — zero extra queries, bit-identical
// to the pre-multi-node behaviour (spec §2.5).
func (s *Service) pickNodeForCreate(ctx context.Context, nodes []store.Node, plan string) (store.Node, error) {
	if plan != "free" {
		// Burst nodes are overflow-only: worlds are pinned to node disk and
		// burst boxes get drained/returned, so new long-lived servers land on
		// baseline while any exists. Within a burst-only pool we pack the
		// fullest node so the other burst boxes empty out for auto-drain
		// (strategy W2 / FleetIQ pattern).
		var base, burst []store.Node
		for _, n := range nodes {
			if n.Role == "burst" {
				burst = append(burst, n)
			} else {
				base = append(base, n)
			}
		}
		pool, packed := base, false
		if len(pool) == 0 {
			pool, packed = burst, true
		}
		if len(pool) == 1 {
			return pool[0], nil
		}
		best, bestRAM := store.Node{}, int64(-1)
		for _, n := range pool {
			ram, err := s.billing.SumRamMBByNode(ctx, n.ID)
			if err != nil {
				log.Printf("pickNodeForCreate: ram sum %q: %v", n.ID, err)
				return store.Node{}, status.Error(codes.Internal, "internal error")
			}
			if bestRAM == -1 || (!packed && ram < bestRAM) || (packed && ram > bestRAM) {
				best, bestRAM = n, ram
			}
		}
		return best, nil
	}
	anyFreeNode := false
	for _, n := range nodes {
		if n.FreePoolCores <= 0 {
			continue
		}
		anyFreeNode = true
		used, err := s.billing.CountFreeServersByNode(ctx, n.ID)
		if err != nil {
			log.Printf("pickNodeForCreate: count free %q: %v", n.ID, err)
			return store.Node{}, status.Error(codes.Internal, "internal error")
		}
		if used < int64(s.freeExistenceCapForNode(n.FreePoolCores, n.FreeExistenceFactor)) {
			return n, nil
		}
	}
	if !anyFreeNode {
		return store.Node{}, status.Error(codes.FailedPrecondition, errFreeRegionUnavailable)
	}
	return store.Node{}, status.Error(codes.ResourceExhausted, errFreePoolFull)
}

// slugify converts a server name to a DNS-safe lowercase slug.
// Non-alphanumeric runs are collapsed to a single hyphen; leading/trailing
// hyphens are stripped. An empty input returns "".
func slugify(name string) string {
	var b strings.Builder
	inHyphen := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			inHyphen = false
		} else {
			if !inHyphen && b.Len() > 0 {
				b.WriteByte('-')
				inHyphen = true
			}
		}
	}
	s2 := strings.TrimRight(b.String(), "-")
	return s2
}

// jvmServerTypes are the types provisioned from an itzg Minecraft image, whose
// JRE therefore follows provision's version→tag mapping. Written as an
// allow-list rather than a "not VELOCITY, not PUMPKIN" exclusion on purpose:
// this repo has already shipped one hand-rolled `type != VANILLA` gate that a
// later type slipped past (see externalbackend_rpc.go:66), and the failure
// here would be a Java version printed for a server that has no JVM. A new
// non-JVM type omitted from this list gets an empty string, which the panel
// renders as nothing.
var jvmServerTypes = map[string]bool{
	"PAPER": true, "PURPUR": true, "VANILLA": true,
	"FORGE": true, "NEOFORGE": true, "FABRIC": true,
}

// javaRuntimeFor returns the Java feature release an owner's server runs on, or
// "" when its image is not an itzg Minecraft image. Single source with the
// image tag (provision.JavaRuntimeForVersion), so the panel can never name a
// JRE that provisioning did not pick.
func javaRuntimeFor(serverType, version string) string {
	if !jvmServerTypes[strings.ToUpper(serverType)] {
		return ""
	}
	return provision.JavaRuntimeForVersion(version)
}

// toPB converts a store.Server to its protobuf representation.
// LastActiveAt is optional and may be nil.
// Region and NodeLabel are resolved from s.nodeByID (populated by SetNodeRegistry).
// When the server's NodeID is absent from the map (dev/legacy path) they fall
// back to a region derived from the NodeID by convention ("na-1" → "na") and
// an empty label — the panel treats an empty label as "unknown node".
//
// Properties is the EFFECTIVE map (effectiveProperties, networks.go), not the
// stored one: for a network member online-mode reads as the false the server
// actually runs with, while the row keeps the owner's own pre-attach choice for
// the detach to restore. This is the single seam where that projection happens,
// so the panel, the public API, the CLI and the MCP server cannot disagree.
//
// ctx is used only to resolve NetworkProxyId (below) — a store round-trip via
// svc.networks, needed exclusively when s.NetworkID is set. This is the same
// non-tick-hot lookup specForWatch/enrichBackend already make once per
// network-attached server (registry.Cache.NetworkProxyForNode's doc), so
// paying it again per API response for the (today, small) set of networked
// servers is the same trade-off this codebase already made there.
//
// The node-move projection (moving / can_move_to_node_with_room /
// move_size_mb) is deliberately NOT filled here — see enrichMoveOffer
// (ownermove.go), which GetServer calls and the list paths do not. This
// function backs ListServers and AdminListServers (the WHOLE fleet) as well
// as GetServer, and computing that projection costs a live cluster
// GetCapacity per candidate node plus a remote directory walk, per
// hibernated server, per render (final fix wave, IMPORTANT 3).
func (svc *Service) toPB(ctx context.Context, s store.Server) *pb.Server {
	out := &pb.Server{
		Id:                  s.ID,
		Hostname:            s.Hostname,
		Container:           s.Container,
		Addr:                s.Addr,
		State:               s.State,
		AccountId:           s.AccountID,
		RamMb:               int32(s.RamMB),
		Type:                s.Type,
		Version:             s.Version,
		CreatedAt:           timestamppb.New(s.CreatedAt),
		UpdatedAt:           timestamppb.New(s.UpdatedAt),
		ModpackPlatform:     s.ModpackPlatform,
		ModpackRef:          s.ModpackRef,
		ModpackVersion:      s.ModpackVersion,
		InstallError:        s.InstallError,
		StartError:          s.StartError,
		Plan:                s.Plan,
		AlertWebhookUrl:     s.AlertWebhookURL,
		QuotaExceeded:       s.QuotaExceeded,
		Motd:                s.Motd,
		PublicSlug:          s.PublicSlug,
		PublicStatusEnabled: s.PublicStatusEnabled,
		PublicShowAddress:   s.PublicShowAddress,
		Properties:          effectiveProperties(s),
		IdleTimeoutMinutes:  int32(s.IdleTimeoutMinutes),
		SftpEnabled:         s.SftpEnabled,
		WakeOnJoin:          s.WakeOnJoin,
		NetworkId:           s.NetworkID,
		PublicJoinDisabled:  s.PublicJoinDisabled,
		NetworkPort:         int32(s.NetworkPort),
		BedrockCrossplay:    s.BedrockCrossplay,
		ExternalBackendPort: int32(s.ExternalBackendPort),
		JavaRuntime:         javaRuntimeFor(s.Type, s.Version),
	}
	if s.LastActiveAt != nil {
		out.LastActiveAt = timestamppb.New(*s.LastActiveAt)
	}
	if s.BakedAt != nil {
		out.BakedAt = timestamppb.New(*s.BakedAt)
	}
	// External-backend dial address (external-backend-port work, phase 2):
	// resolved from s.nodeByID the same way Region/NodeLabel are below, under
	// the same nodeMu lock discipline. Empty when the port is off or the
	// node's public IP is unknown (honest empty state — no invented address).
	if s.ExternalBackendPort > 0 {
		svc.nodeMu.RLock()
		n, ok := svc.nodeByID[s.NodeID]
		svc.nodeMu.RUnlock()
		if ok && n.PublicIP != "" {
			out.ExternalBackendAddress = net.JoinHostPort(n.PublicIP, strconv.Itoa(s.ExternalBackendPort))
		}
	}
	// Fill extra-port mappings with derived host ports (extra-ports feature).
	if len(s.Ports) > 0 {
		gamePort, perr := provision.HostPort(s.Addr)
		for _, p := range s.Ports {
			hp := int32(0)
			if perr == nil {
				hp = int32(provision.ExtraHostPort(gamePort, p.Slot, svc.extraPortBaseOffset, svc.extraPortStride))
			}
			out.Ports = append(out.Ports, &pb.PortMapping{
				Slot:          int32(p.Slot),
				Proto:         p.Proto,
				ContainerPort: int32(p.ContainerPort),
				HostPort:      hp,
				Label:         p.Label,
			})
		}
	}
	// Resolve region + node label from the registry index (no store round-trip).
	// Take a short RLock to safely read nodeByID, then release before returning.
	svc.nodeMu.RLock()
	nodeInfo, nodeFound := svc.nodeByID[s.NodeID]
	svc.nodeMu.RUnlock()
	if nodeFound {
		out.Region = nodeInfo.Region
		out.NodeLabel = nodeInfo.Label
		if out.NodeLabel == "" {
			out.NodeLabel = regionDefaultLabel(nodeInfo.Region)
		}
	} else if s.NodeID != "" {
		// Convention fallback: "na-1" → region "na", "eu-1" → "eu".
		if i := strings.LastIndex(s.NodeID, "-"); i > 0 {
			out.Region = s.NodeID[:i]
		}
	}
	// NetworkProxyId (multi-region networks, final review Important #1): the
	// proxy that actually routes s on its own node, derived server-side so the
	// panel never reconstructs it from node_label (not a key — see the field's
	// doc comment in the .proto). Only looked up when s is actually a network
	// member; svc.networks is nil-checked because plenty of callers (bare unit
	// tests, disk_quota_test.go/service_test.go's &Service{}) construct a
	// Service without wiring the networks store at all, and a server with no
	// membership needs no lookup regardless. A lookup error fails soft to the
	// honest empty value (rule 6) rather than a guessed/stale one — the same
	// discipline specForWatch already applies to this exact call.
	if s.NetworkID != "" && svc.networks != nil {
		if proxyID, err := svc.networks.NetworkProxyForNode(ctx, s.NetworkID, s.NodeID); err != nil {
			log.Printf("toPB: NetworkProxyForNode %q/%q: %v", s.NetworkID, s.NodeID, err)
		} else {
			out.NetworkProxyId = proxyID
		}
	}
	// Disk usage/quota (per-server-disk-quota): effective cap is always known
	// (override>0 wins, else per-tier/global); usage is honest-unknown until the
	// sweep measures it (and for servers on other nodes — sweep is node-local).
	eff := s.DiskQuotaMB
	if eff <= 0 {
		eff = svc.diskTiers.DiskForRAM(s.RamMB, svc.globalDiskMB)
	}
	out.DiskQuotaEffectiveMb = eff
	out.DiskQuotaOverrideMb = s.DiskQuotaMB
	if s.DiskUsageMB != nil {
		out.DiskUsageMb = *s.DiskUsageMB
		out.DiskUsageKnown = true
	}
	// CurseForge install failures name only the numeric project id, so hand the
	// diagnoser this server's id→name map (mods are already hydrated here).
	modNames := make(map[string]string, len(s.Mods))
	for _, m := range s.Mods {
		if m.Name != "" {
			modNames[m.ProjectID] = m.Name
		}
	}
	dctx := diag.Context{ServerType: s.Type, Loader: diag.LoaderFromType(s.Type), MCVersion: s.Version, RamMb: s.RamMB, ModNames: modNames}
	if sd := diag.Diagnose(s.StartError, dctx); sd.Code != "" {
		out.StartErrorCode = sd.Code
		out.StartErrorSummary = sd.Summary()
		out.StartErrorSuggestion = sd.Suggestion
	}
	if id := diag.Diagnose(s.InstallError, dctx); id.Code != "" {
		out.InstallErrorCode = id.Code
		out.InstallErrorSummary = id.Summary()
		out.InstallErrorSuggestion = id.Suggestion
	}
	if s.RenamedAt != nil {
		if next := s.RenamedAt.Add(renameCooldown); next.After(time.Now()) {
			out.NextRenameAt = next.UTC().Format(time.RFC3339)
		}
	}
	return out
}

func (s *Service) CreateServer(ctx context.Context, r *pb.CreateServerRequest) (*pb.Server, error) {
	if ServiceClosing {
		return nil, closedForShutdown("new servers")
	}
	if err := s.requireMemberOf(ctx, r.AccountId, "member"); err != nil {
		return nil, err
	}
	// Region → node resolution (ADR-0027). Default region is "na".
	// nodeRegistry is nil when no nodes have been wired (dev/legacy path); in
	// that case we skip node assignment so existing behaviour is preserved.
	region := r.Region
	if region == "" {
		region = "na"
	}
	var assignedNode store.Node
	var nodes []store.Node
	s.nodeMu.RLock()
	registryEmpty := len(s.nodeRegistry) == 0
	s.nodeMu.RUnlock()
	if !registryEmpty {
		nodes = s.nodesForRegion(region)
		if len(nodes) == 0 {
			return nil, status.Errorf(codes.FailedPrecondition, "region %q unavailable", region)
		}
	}
	// assignedNode is picked below (pickNodeForCreate) after plan/RAM/email
	// validation, once we know free vs. paid — see the placement block after
	// the free-tier gates. hostname is built right after that, once
	// assignedNode is final.
	typ := r.Type
	if typ == "" && r.ModpackPlatform == "" {
		typ = "PAPER"
	}
	if r.ModpackPlatform == "" && !validServerTypes[typ] {
		return nil, status.Error(codes.InvalidArgument, errInvalidServerType)
	}
	// Free-tier shape gate, checked here (before the modpack catalog lookup and
	// the modded-RAM floor below) rather than after normalizePlan: a modded
	// core always needs >=4096MB (errModdedRAM) while the free plan is fixed
	// at 2048MB, so a free+modded/modpack request can never satisfy both — left
	// to run later it would surface the RAM-floor or a catalog error instead of
	// the on-topic "free plan supports Paper, Purpur or Vanilla" refusal.
	if r.Plan == "free" && (r.ModpackPlatform != "" || !freeServerTypes[typ]) {
		return nil, status.Error(codes.InvalidArgument, errFreeType)
	}
	moddedType := moddedServerType(typ)
	version := r.Version
	if r.ModpackPlatform != "" {
		if r.ModpackRef == "" || r.ModpackVersion == "" {
			return nil, status.Error(codes.InvalidArgument, "modpack ref and pinned version are required")
		}
		loader, mcVersion, err := s.catalog.ResolveModpack(ctx, r.ModpackPlatform, r.ModpackRef, r.ModpackVersion)
		switch {
		case errors.Is(err, catalog.ErrCFNotConfigured):
			return nil, status.Error(codes.FailedPrecondition, "curseforge is not available yet")
		case errors.Is(err, catalog.ErrUnsupportedLoader):
			return nil, status.Error(codes.InvalidArgument, "this pack needs a mod loader we don't support yet")
		case errors.Is(err, catalog.ErrNotFound):
			return nil, status.Error(codes.InvalidArgument, "modpack or version not found")
		case err != nil:
			log.Printf("CreateServer: resolve modpack %s/%s: %v", r.ModpackPlatform, r.ModpackRef, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		typ = loader        // the pack dictates the loader; ignore any client-sent type
		version = mcVersion // the pack dictates the MC version (drives the Java image)
		moddedType = true
	}
	if moddedType && r.RamMb < 4096 {
		return nil, status.Error(codes.InvalidArgument, errModdedRAM)
	}
	if typ == "VELOCITY" && r.RamMb < 2048 {
		return nil, status.Error(codes.InvalidArgument, errProxyRAM)
	}
	// Hidden-type gate (task-4, pumpkin-community-server): experimental cores
	// (PUMPKIN) are valid above but creatable only by an allowlisted account.
	if !s.experimentalTypeAllowed(typ, r.AccountId) {
		return nil, status.Error(codes.InvalidArgument, errInvalidServerType)
	}
	// Frozen-account pre-check (admin-ops, slice 3): a suspended account may
	// not create new servers. Friendly early exit; nil-safe (see frozenPrecheck).
	if err := s.frozenPrecheck(ctx, r.AccountId); err != nil {
		return nil, err
	}
	// RAM ceiling (ram-tiers-24-32gb): hard cap at the top defined tier, then the
	// per-account ceiling. Defense-in-depth — the API accepts any ram_mb, so this
	// gate must live here, not only in the create-form slider.
	if r.RamMb > maxServerRamMB {
		return nil, status.Errorf(codes.InvalidArgument, "ram_mb exceeds the maximum (%d)", maxServerRamMB)
	}
	ceiling, err := s.admin.AccountMaxRam(ctx, r.AccountId)
	if err != nil {
		log.Printf("CreateServer: account max ram %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if r.RamMb > ceiling {
		return nil, status.Error(codes.FailedPrecondition, "ram_mb exceeds this account's limit. Contact support to raise it")
	}
	plan, err := normalizePlan(r.Plan)
	if err != nil {
		return nil, err
	}
	// Free-tier gates (free-tier spec): fixed RAM and the account must have a
	// verified email. (Type/modpack shape is already rejected above, before
	// the modded-RAM floor.) The per-node free-pool/existence gates
	// (previously here) now live inside pickNodeForCreate below, since the cap
	// is evaluated per-node (§2.3), not per-region.
	if plan == "free" {
		if FreePlanEnded {
			return nil, errFreePlanEnded
		}
		if r.RamMb != 2048 {
			return nil, status.Error(codes.InvalidArgument, errFreeRAM)
		}
		verified, verr := s.auth.EmailVerified(ctx, r.AccountId)
		if verr != nil {
			log.Printf("CreateServer: email verified %q: %v", r.AccountId, verr)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if !verified {
			return nil, status.Error(codes.FailedPrecondition, errFreeEmailUnverified)
		}
		// One free server per account — checked BEFORE placement, so an
		// account that already owns one hears that instead of "the free pool
		// is full — join the waitlist" (a queue that can never help it).
		// Best-effort fast path only, NOT race-safe: two concurrent
		// free-creates for the same account can both pass this count before
		// either insert lands. The actual boundary is the
		// servers_one_free_per_account partial unique index (migration 0038);
		// a losing insert maps store.ErrFreeTierLimitExceeded to this same
		// error below.
		n, err := s.billing.CountServersByAccountAndPlan(ctx, r.AccountId, "free")
		if err != nil {
			log.Printf("CreateServer: count free %q: %v", r.AccountId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if n >= 1 {
			return nil, status.Error(codes.ResourceExhausted, errFreeOneServer)
		}
	}
	// Node placement (multi-node region spec §2.3). Deterministic: nodes come
	// ID-sorted from nodesForRegion.
	if !registryEmpty {
		node, perr := s.pickNodeForCreate(ctx, nodes, plan)
		if perr != nil {
			return nil, perr
		}
		assignedNode = node
	}
	// Region-less primary hostname (<id>.<domain>) + legacy per-node alias so
	// saved player addresses keep resolving. The id is the PK, so the primary is
	// globally unique (servers.hostname UNIQUE backstops it). Gated on
	// regionlessEnabled (Task 11 hardening): the primary only switches to
	// <id>.<domain> when DNS management is FULLY configured (domain + both
	// Cloudflare creds) — otherwise no A-record backs it and a non-home-node
	// server (EU/NA-2) would misroute via the apex wildcard.
	localpart := slugify(r.Name)
	if localpart == "" {
		localpart = r.Id
	}
	legacy := legacyHostname(localpart, assignedNode.PublicHost)
	var hostname string
	var aliases []string
	if s.regionlessEnabled {
		// Region-less primary <id>.<domain> is advertised only when DNS management is
		// fully configured, so we never show an address with no backing A-record that
		// would misroute for non-home-node servers. Reserved first-labels collide with
		// system subdomains / per-node wildcards — reject them.
		if IsReservedLabel(r.Id) {
			return nil, status.Error(codes.InvalidArgument, "that name is reserved. Pick another")
		}
		// regionlessEnabled implies domain != "" (guaranteed by RegionlessHostnames()),
		// so PrimaryHostname always yields <id>.<domain> here — the bare-id dev
		// special-case is unreachable by construction on this branch.
		hostname = PrimaryHostname(r.Id, s.domain)
		if legacy != "" && legacy != hostname {
			aliases = []string{legacy}
		}
	} else {
		// Feature off → reproduce the pre-feature behaviour exactly: a node with a
		// public_host pins the per-node form; otherwise the client-supplied
		// r.Hostname is honoured (dev / legacy single-box, and the path
		// CreateServerFromTemplate relies on). Every production node sets
		// public_host, so the r.Hostname fallback never applied — and still never
		// applies — in prod. No apex record, no alias.
		hostname = legacy
		if hostname == "" {
			hostname = r.Hostname
			// byHost keys are case-folded (registry.hostKey / clustersvc.hostKey),
			// so a mixed-case client-supplied hostname here would collide with its
			// own lower-cased twin on the join hostname (last-writer-wins on the
			// index). Refuse rather than silently lower-casing — a silent rewrite
			// would hand the caller back a hostname that is not the one they asked
			// for.
			if hostname != "" && hostname != strings.ToLower(hostname) {
				return nil, status.Errorf(codes.InvalidArgument, "hostname must be lower-case: %q would collide with %q on the join hostname", hostname, strings.ToLower(hostname))
			}
		}
		if hostname == "" {
			// Nothing to go on (no public_host, no client hostname): derive from the id.
			hostname = PrimaryHostname(r.Id, s.domain) // bare id when no domain configured
		}
	}
	if err := validateMotd(r.Motd); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := serverprops.Validate(r.Properties); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	// Validate the (non-modpack) version charset — it flows to the itzg VERSION
	// env, so reject anything outside a version-string charset (L-22). A
	// modpack-derived version is already clean (resolved from our catalog above).
	if !validMCVersion(version) {
		return nil, status.Error(codes.InvalidArgument, "invalid version")
	}
	// The id is persisted and later joined onto a host path in provision/backup
	// (filepath.Join(dataRoot, id)); reject traversal before it can escape.
	if err := files.ValidateServerID(r.Id); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid server id")
	}
	// byHost keys are now case-folded (registry.hostKey / clustersvc.hostKey), so
	// two ids differing only by case would collide on one join hostname —
	// putLocked/indexHostsLocked are last-writer-wins, and Remove on either
	// server would delete the other's route. Refuse rather than silently
	// lower-casing: a silent rewrite would hand the caller back a server whose
	// id is not the one they asked for.
	if r.Id != strings.ToLower(r.Id) {
		return nil, status.Errorf(codes.InvalidArgument, "server id must be lower-case: %q would collide with %q on the join hostname", r.Id, strings.ToLower(r.Id))
	}
	// The id is also the first label of <id>.<domain> and a directory on the
	// node: a DNS label, as RenameServer has required since ADR-0083. The two
	// checks above let a raw REST create through with dots in it — the shape of
	// an ops copy's directory (`firsmp.pre-move-20260724`) — which the create
	// would then have adopted as the new server's data. First-party clients
	// only ever send labels (parseLabel in the panel, SDK and MCP).
	if !ValidLabel(r.Id) {
		return nil, status.Error(codes.InvalidArgument, serverNameRule)
	}
	// After the cheap checks: it may fetch Mojang's manifest. A
	// modpack-derived version comes from our catalog.
	if r.ModpackPlatform == "" {
		if err := s.checkMCVersionExists(ctx, typ, version); err != nil {
			return nil, err
		}
	}
	// Derive the container name server-side from the validated id — never trust a
	// client-supplied r.Container, which a future non-panel caller could set to
	// collide with another server's container (L-22). The panel already sends this.
	container := "mc_" + r.Id
	// The whole insert->provision->addr flow runs under the per-server lock so a
	// reconcile tick can't see the half-created row and reprovision it first.
	var created store.Server
	lockErr := s.ctl.WithServerLock(r.Id, func() error {
		// A name a move or an unfinished rename holds is not free (ADR-0083,
		// Task 16 fix I3): a held rename's new name may already carry the held
		// world's files on its node, and a server created under it would write
		// into them. server_names has no row for it yet, so only the latch knows.
		if s.latched(r.Id) {
			return status.Error(codes.FailedPrecondition, renameMsgNameBusy)
		}
		// Abuse gates (ADR-0020): per-account server cap + node disk floor, run
		// before the insert so a rejected create leaves no orphan. The lock is
		// per-server-id, so concurrent creates for the same account can overshoot
		// the cap by the attacker's concurrency — best-effort coarse-graining, not
		// a hard boundary; the real ceilings are the balance gate (start/bake),
		// the disk floor, and the port pool. A non-positive limit disables a gate.
		//
		// A per-account override (accounts.max_servers, 0 = none) replaces the
		// config default when set — a network spanning two regions eats 4 of the
		// global 5 slots (multi-region networks spec, Task 9), and raising the
		// global default to fit it would weaken this gate for every account at
		// once instead of the one that needs it.
		limit := s.maxServersPerAccount
		if override, err := s.billing.AccountMaxServers(ctx, r.AccountId); err != nil {
			log.Printf("CreateServer: max-servers override %q: %v", r.AccountId, err)
			return status.Error(codes.Internal, "internal error")
		} else if override > 0 {
			limit = int(override)
		}
		if limit > 0 {
			n, err := s.billing.CountServersByAccount(ctx, r.AccountId)
			if err != nil {
				log.Printf("CreateServer: count %q: %v", r.AccountId, err)
				return status.Error(codes.Internal, "internal error")
			}
			if n >= int64(limit) {
				return status.Errorf(codes.ResourceExhausted, "server limit reached (%d)", limit)
			}
		}
		if s.minFreeDiskMB > 0 {
			// A probe error is non-fatal — don't block a create on a transient
			// statfs failure; only refuse when we can confirm low disk.
			if free, err := s.freeDiskFn(s.dataRoot); err == nil && free < s.minFreeDiskMB {
				return status.Error(codes.ResourceExhausted, "node is low on disk")
			}
		}
		var err error
		created, err = s.cache.CreateServer(ctx, store.Server{
			ID:              r.Id,
			Hostname:        hostname,
			HostnameAliases: aliases,
			Container:       container,
			Addr:            r.Addr,
			AccountID:       r.AccountId,
			NodeID:          assignedNode.ID,
			RamMB:           int(r.RamMb),
			Type:            typ,
			PerfPreset:      provision.PresetForNewServer(typ),
			Version:         version,
			ModpackPlatform: r.ModpackPlatform,
			ModpackRef:      r.ModpackRef,
			ModpackVersion:  r.ModpackVersion,
			Plan:            plan,
			State:           createState(r.ModpackPlatform),
			Motd:            r.Motd,
		})
		if err != nil {
			if errors.Is(err, store.ErrDuplicateID) {
				return status.Error(codes.AlreadyExists, "that name is taken")
			}
			if errors.Is(err, store.ErrFreeTierLimitExceeded) {
				// Race backstop: the best-effort count check before placement
				// lost a race against a concurrent free-plan create for the
				// same account. The partial unique index
				// (migration 0038) is the actual boundary; report the same
				// on-topic message the fast-path check would have given.
				return status.Error(codes.ResourceExhausted, errFreeOneServer)
			}
			log.Printf("CreateServer: create %q: %v", r.Id, err)
			return status.Error(codes.Internal, "internal error")
		}
		// Дефолты пресета применяются ТОЛЬКО к ключам, которых нет в запросе:
		// явный выбор клиента всегда выигрывает. Значения уже валидны по
		// построению (тест TestPresetPropsPassRegistryValidation), а
		// r.Properties провалидирован на входе (строка 1440).
		props := provision.PresetProps(created.PerfPreset)
		if props == nil {
			props = make(map[string]string, len(r.Properties))
		}
		for k, v := range r.Properties {
			props[k] = v
		}
		if len(props) > 0 {
			// Key-level, like every properties write: SetServerProperties does
			// not wait on the lock this create holds, so a save that reaches the
			// new row first keeps its key (2026-09-23 review of B08, I1). The
			// row was created with no properties, so the result is otherwise the
			// same as writing props whole; the idle timeout stays as created.
			withProps, propsErr := s.cache.PatchServerProperties(ctx, created.ID, props, nil, nil)
			if propsErr != nil {
				// Don't reassign created here — PatchServerProperties returns a zero
				// Server on error, and DeleteServer below needs the real id.
				_ = s.cache.DeleteServer(ctx, created.ID) // rollback the orphan record (mirrors the provision-failure path below)
				log.Printf("CreateServer: set properties %q: %v", created.ID, propsErr)
				return status.Error(codes.Internal, "internal error")
			}
			created = withProps
		}
		if plan == "free" {
			// Free servers get a fixed 5GB disk quota, applied through the same
			// per-server override AdminSetServerDiskQuota writes (there is no
			// disk_quota_mb column in the CreateServer insert itself).
			withQuota, qerr := s.cache.SetServerDiskQuota(ctx, created.ID, freeDiskQuotaMB)
			if qerr != nil {
				// Don't reassign created here — SetServerDiskQuota returns a zero
				// Server on error, and DeleteServer below needs the real id.
				_ = s.cache.DeleteServer(ctx, created.ID) // rollback the orphan record (mirrors the provision-failure path below)
				log.Printf("CreateServer: set free disk quota %q: %v", created.ID, qerr)
				return status.Error(codes.Internal, "internal error")
			}
			created = withQuota
		}
		servers, _ := s.cache.ListServers(ctx)
		// ProvisionFresh, never Provision: this server is brand new, so anything
		// already at its data or backup dir on the node is somebody else's — a
		// deleted server's leftovers, a failed move's half-copied target, an ops
		// copy — and is moved aside on the node rather than booted as this
		// server's world (prod audit 2026-09-23). Every other provision
		// (reconciler re-provision, a move's target) keeps its data dir and
		// stays on Provision.
		addr, err := s.router.ProvisionFresh(ctx, created, provisionUsedPorts(servers))
		if err != nil {
			_ = s.cache.DeleteServer(ctx, created.ID) // rollback the orphan record
			log.Printf("CreateServer: provision %q: %v", created.ID, err)
			// Pressure signal only on genuine capacity exhaustion — provisioning a
			// paid burst node would not help a node-down/image-pull/port error.
			// (remoteNode.ProvisionSpec remaps ResourceExhausted → ErrNodeAtCapacity.)
			if s.pressureSignal != nil && errors.Is(err, lifecycle.ErrNodeAtCapacity) {
				s.pressureSignal(s.regionForNode(created.NodeID), fleet.Demand{RAMMb: created.RamMB, Modded: moddedServerType(created.Type)})
			}
			// A node without CF_API_KEY rejects CF modpack specs. The sentinel
			// arrives raw from the in-process local node, or as FailedPrecondition
			// from a remote agent (mapped in clustersvc.NodeServer.Provision).
			// Either way it is a per-region config gap, not an internal fault —
			// tell the user honestly instead of a generic 500.
			if errors.Is(err, provision.ErrCurseForgeDisabled) || status.Code(err) == codes.FailedPrecondition {
				return status.Error(codes.FailedPrecondition, "modpack hosting is not available in this region yet — pick another region")
			}
			return status.Error(codes.Internal, "internal error")
		}
		// Provision reserved this port; once we leave this block the addr is
		// either persisted (covered by future `used` snapshots) or rolled back,
		// so the in-flight reservation is no longer needed. Release exactly once.
		if port, perr := provision.HostPort(addr); perr == nil {
			defer s.prov.ReleasePort(port)
		}
		if err := s.cache.SetAddr(ctx, created.ID, addr); err != nil {
			// Roll back the just-provisioned container + record so SetAddr failure
			// (e.g. a store outage) doesn't leak an orphan, mirroring the path above.
			// Route through the router so remote-node containers are deprovisioned on
			// their owning node rather than through the local provisioner (which would
			// be a no-op for any server not on this node).
			_ = s.router.Deprovision(ctx, created.ID) // маршрутизирует по id; предполагает соглашение mc_<id>
			_ = s.cache.DeleteServer(ctx, created.ID)
			log.Printf("CreateServer: set addr %q: %v", created.ID, err)
			return status.Error(codes.Internal, "internal error")
		}
		created.Addr = addr
		return nil
	})
	if lockErr != nil {
		return nil, lockErr
	}
	// Best-effort per-server DNS record. A failure never blocks create — the
	// legacy alias resolves via the existing per-node wildcard, and ReconcileDNS
	// backfills the missing record. No-op unless region-less addressing is fully
	// configured (regionlessEnabled implies a real dns client + domain set).
	if s.regionlessEnabled && assignedNode.PublicIP != "" {
		if err := s.dns.UpsertA(ctx, hostname, assignedNode.PublicIP); err != nil {
			log.Printf("CreateServer: DNS upsert %q -> %q failed (will reconcile): %v", hostname, assignedNode.PublicIP, err)
		}
	}
	if created.ModpackPlatform != "" {
		// Begin is safe to discard here: the server ID is brand-new, so no
		// concurrent install for it can already be running.
		_, _ = s.router.BeginInstall(ctx, created.ID)
	}
	if plan == "free" && s.waitlist != nil {
		// Claim-clear (free-tier funnel spec, Task B4): the new free-server
		// owner just claimed a slot, so drop it off the waitlist it may have
		// been sitting on — fire-and-forget, a store failure here must not
		// fail an already-committed create.
		if err := s.waitlist.MarkWaitlistClaimed(ctx, r.AccountId); err != nil {
			log.Printf("CreateServer: mark waitlist claimed %q: %v", r.AccountId, err)
		}
	}
	s.recordAudit(ctx, created.ID, "server.create", created.Type+" "+created.Version)
	return s.toPB(ctx, created), nil
}

// provisionUsedPorts parses the host port out of each server's addr ("host:port").
// Inlined here (rather than calling provision.UsedPorts) to avoid an api -> provision
// import cycle; the Provisioner is injected via the local interface.
func provisionUsedPorts(servers []store.Server) []int {
	out := []int{}
	for _, s := range servers {
		if i := strings.LastIndex(s.Addr, ":"); i >= 0 {
			if p, err := strconv.Atoi(s.Addr[i+1:]); err == nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// validateMotd: single line, ≤128 runes, no control characters. § color codes
// pass through (both the ping responder and itzg accept them).
func validateMotd(m string) error {
	if !utf8.ValidString(m) {
		return errors.New("motd must be valid UTF-8")
	}
	if utf8.RuneCountInString(m) > 128 {
		return errors.New("motd too long (max 128 characters)")
	}
	for _, r := range m {
		if unicode.IsControl(r) || r == 0x2028 || r == 0x2029 {
			return errors.New("motd must be a single line without control characters")
		}
	}
	return nil
}

// normalizePlan validates a billing plan value; empty defaults to "metered".
func normalizePlan(plan string) (string, error) {
	switch plan {
	case "":
		return "metered", nil
	case "metered", "flat", "free":
		return plan, nil
	default:
		return "", status.Error(codes.InvalidArgument, `plan must be "metered", "flat" or "free"`)
	}
}

// freeServerTypes is the set of cores the free plan allows (no mod-loader
// support: modded servers need >=4096MB RAM per errModdedRAM, which the free
// plan's fixed 2048MB can never satisfy — and CurseForge/Modrinth downloads
// aren't worth metering for a zero-revenue tier).
var freeServerTypes = map[string]bool{"PAPER": true, "PURPUR": true, "VANILLA": true}

const errFreeRAM = "free plan is fixed at 2048 MB"
const errFreeType = "free plan supports Paper, Purpur or Vanilla"
const errFreeEmailUnverified = "verify your email to create a free server"
const errFreeRegionUnavailable = "free plan is not available in this region yet"
const errFreePoolFull = "the free pool is full right now — join the waitlist"
const errFreeOneServer = "one free server per account"
const errFreeCannotSwitchTo = "cannot switch to the free plan"

// freeDiskQuotaMB is the fixed disk quota for free-plan servers (5GB); applied
// right after create via the same override path AdminSetServerDiskQuota uses.
const freeDiskQuotaMB = 5120

// validMCVersion constrains a Minecraft version string to a safe charset before
// it flows to the itzg VERSION env (L-22). Empty is allowed (itzg defaults to
// LATEST). Covers 1.20.1, 1.21, LATEST, SNAPSHOT, 1.20.1-pre1, 23w31a; rejects
// whitespace/;/&/path chars.
func validMCVersion(v string) bool {
	if v == "" {
		return true
	}
	if len(v) > 32 {
		return false
	}
	for _, c := range v {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '-':
		default:
			return false
		}
	}
	return true
}

// validPlanTarget validates the plan value a SetServerPlan/AdminSetServerPlan
// caller is switching TO. Shared by both the owner and admin-ops handlers
// (admin-ops, slice 3, Task 5) since it's stateless — it doesn't need the
// server row, only the input.
func validPlanTarget(plan string) error {
	if plan == "metered" || plan == "flat" {
		return nil
	}
	// The free plan is create-time only (fixed RAM/disk/type + the region pool
	// and one-per-account gates all apply at create); switching an existing
	// server onto it would bypass every one of those checks.
	if plan == "free" {
		return status.Error(codes.InvalidArgument, errFreeCannotSwitchTo)
	}
	return status.Error(codes.InvalidArgument, `plan must be "metered" or "flat"`)
}

// setServerPlanLocked performs the actual plan switch once the caller is
// authorized (owner via ownServer+requireMemberOf, admin via requireAdmin —
// admin-ops, slice 3, Task 5) and the per-server lock (s.ctl.WithServerLock)
// is already held by the caller. srv must be a fresh read taken under that
// same lock — that's what makes the state guard below race-free against a
// concurrent wake-on-join. Guards: refuse while running/starting/stopping
// (the meter and the flat biller key off the plan, so switching mid-run would
// double- or under-charge the day), refuse a network proxy with backends on
// its node from leaving flat (task 8: a metered proxy scales to zero when
// idle, and a sleeping proxy takes every backend on its node down with it —
// this is the SAME shared core AdminSetServerPlan calls, so this one guard
// closes both the owner and admin doors at once; a dedicated admin-path test
// still proves it, per this repo's history of a guard added to one door of a
// pair and not the other), and refuse a flat->metered switch while
// wake-dependent configuration is on — Bedrock crossplay or an external
// backend port (ADR-0055; ordinary extra ports survive the switch and simply
// close while the server sleeps). Returns
// the updated row plus wasFree/nodeID so the caller can fire the free-tier
// waitlist re-offer (validPlanTarget already rejects "free", so wasFree==true
// here always means a free -> paid transition).
func (s *Service) setServerPlanLocked(ctx context.Context, srv store.Server, plan string) (updated store.Server, wasFree bool, nodeID string, err error) {
	switch srv.State {
	case "running", "starting", "stopping":
		return store.Server{}, false, "", status.Error(codes.FailedPrecondition, "stop the server before changing its plan")
	}
	if srv.Plan == "flat" && plan == "metered" && s.networks != nil {
		hasBackends, herr := s.proxyHasBackends(ctx, srv)
		if herr != nil {
			log.Printf("setServerPlanLocked: proxyHasBackends %q: %v", srv.ID, herr)
			return store.Server{}, false, "", status.Error(codes.Internal, "internal error")
		}
		if hasBackends {
			return store.Server{}, false, "", status.Error(codes.FailedPrecondition, "a network proxy with backends on its node must stay on the flat plan: switching to metered lets it sleep and strands them")
		}
	}
	// Wake-dependent configuration must be off before a server goes metered
	// (ADR-0055). Ordinary extra ports survive the switch — they simply close
	// while the server sleeps. These two do not: a Bedrock/RakNet packet and an
	// external proxy's dial both bypass the wake path, so a sleeping server
	// would silently break them. Each has its own off-switch, so we name it
	// instead of asking the owner to strip every port.
	if srv.Plan == "flat" && plan == "metered" {
		if srv.BedrockCrossplay {
			return store.Server{}, false, "", status.Error(codes.FailedPrecondition, "turn off Bedrock crossplay before switching to metered")
		}
		if srv.ExternalBackendPort > 0 {
			return store.Server{}, false, "", status.Error(codes.FailedPrecondition, "remove the external backend port before switching to metered")
		}
	}
	wasFree = srv.Plan == "free"
	nodeID = srv.NodeID
	updated, err = s.cache.SetServerPlan(ctx, srv.ID, plan)
	if err != nil {
		log.Printf("SetServerPlan: %q: %v", srv.ID, err)
		return store.Server{}, false, "", status.Error(codes.Internal, "internal error")
	}
	return updated, wasFree, nodeID, nil
}

// SetServerPlan switches a server between metered and flat billing. Only
// allowed while the server is settled-stopped (not running/starting/stopping):
// the meter and the flat biller key off the plan, and switching mid-run would
// double- or under-charge the day. The guarded core is shared with
// AdminSetServerPlan (admin-ops, slice 3, Task 5) via setServerPlanLocked.
func (s *Service) SetServerPlan(ctx context.Context, r *pb.SetServerPlanRequest) (*pb.Server, error) {
	if err := validPlanTarget(r.Plan); err != nil {
		return nil, err
	}
	// Under the per-server lock: a wake-on-join between the state check and the
	// UPDATE would otherwise flip the server to running mid-switch and mis-bill
	// the day once the flat biller lands.
	var updated store.Server
	var wasFree bool
	var nodeID string
	err := s.ctl.WithServerLock(r.Id, func() error {
		srv, err := s.ownServer(ctx, r.Id)
		if err != nil {
			return err
		}
		if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
			return err
		}
		var lerr error
		updated, wasFree, nodeID, lerr = s.setServerPlanLocked(ctx, srv, r.Plan)
		return lerr
	})
	if err != nil {
		return nil, err
	}
	// Free-tier waitlist re-offer (free-tier funnel spec, Task B4): a free ->
	// paid plan change releases the account's one free-server slot in this
	// region, same as a free-server delete. Fire-and-forget: see
	// notifyNextWaitlisted's doc.
	if wasFree {
		s.notifyNextWaitlisted(ctx, s.regionForNode(nodeID))
	}
	return s.toPB(ctx, updated), nil
}

// SetServerAlertWebhook sets (or clears, with "") the per-server Discord
// webhook for TPS alerts. Only Discord webhook URLs are accepted — the alerter
// POSTs to this URL, so an arbitrary target would be an SSRF vector. Unlike
// SetServerPlan there is no state restriction or server lock: the column is
// not billing-critical and may change while the server runs.
func (s *Service) SetServerAlertWebhook(ctx context.Context, r *pb.SetServerAlertWebhookRequest) (*pb.Server, error) {
	if r.Url != "" &&
		!strings.HasPrefix(r.Url, "https://discord.com/api/webhooks/") &&
		!strings.HasPrefix(r.Url, "https://discordapp.com/api/webhooks/") {
		return nil, status.Error(codes.InvalidArgument, "alert webhook must be a Discord webhook URL")
	}
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}
	updated, err := s.cache.SetServerAlertWebhook(ctx, r.Id, r.Url)
	if err != nil {
		log.Printf("SetServerAlertWebhook: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return s.toPB(ctx, updated), nil
}

// SetServerMotd sets (or clears, with "") the per-server in-game description.
// Validated to be a single printable line, ≤128 runes (Minecraft color codes
// pass through). No state restriction: the MOTD applies on next start for the
// running container, and the proxy ping responder picks it up immediately.
func (s *Service) SetServerMotd(ctx context.Context, r *pb.SetServerMotdRequest) (*pb.Server, error) {
	if err := validateMotd(r.Motd); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}
	updated, err := s.cache.SetServerMotd(ctx, r.Id, r.Motd)
	if err != nil {
		log.Printf("SetServerMotd: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.recordAudit(ctx, r.Id, "settings.motd", "")
	return s.toPB(ctx, updated), nil
}

// SetServerProperties updates the editable server.properties subset and the
// per-server idle timeout. Property values apply on the next start
// (provision.EnsureCurrent sees the env drift and recreates the container); the
// idle timeout reaches a running server's idle monitor on its periodic re-seed
// (idle.Monitor.Seed). No state restriction — same model as MOTD/version.
//
// properties is a PATCH, not a replacement (since 2026-09, best-hosting review
// srv-01 / tri-01 / comm-11; public REST, SDK, CLI and MCP callers see the same
// change):
//   - a key with a value sets it (validated against the serverprops registry);
//   - a key with "" clears it: the key leaves the stored map, so the platform
//     stops setting that property on the next start (provision.BuildEnv emits
//     only keys that are set). That is not a reset to Minecraft's default:
//     itzg writes only properties whose env var is set (mc-image-helper
//     SetPropertiesCommand.processProperties, read 2026-09-22), so the last
//     value written stays in server.properties until something sets it again.
//     level-name refuses "" (serverprops noClear): switch worlds with
//     SetActiveWorld;
//   - a key the request leaves out keeps its stored value. Before, it was
//     deleted: every Settings save dropped level-name (written by
//     SetActiveWorld and world import, never a Settings field) and wrote
//     white-list back to what the panel had loaded (SetWhitelistEnforced
//     writes it into the same map).
//
// idle_timeout_minutes is patched the same way (proto3 optional, since the
// 2026-09-23 review of B08, I3): left out, the stored timeout stays; a value
// in 0..1440 is written, and 0 means the node's global default as before.
// Until then the field could not be absent, so an SDK or MCP call that left it
// out — both treat it as optional — reset the owner's timeout to the default.
// The panel always sends a number.
//
// The write is key-level: serverprops.Split turns the patch into keys to set
// and keys to clear, and the store applies only those to the row as it stands
// when its UPDATE runs (Cache.PatchServerProperties). A key the patch does not
// name is not part of the write, so a value another writer stored after this
// call read the row — the Players tab's white-list, the Worlds tab's or a world
// import's level-name — stays as they left it. Those writers patch only their
// own key the same way (SetWhitelistEnforced, SetActiveWorld,
// ActivateImportedWorld; CreateServer for the new row's first properties), so
// none of them undoes a save either. That needs no lock, whichever node runs
// the server: the row is the one copy all these writers share.
//
// No lifecycle lock is taken (2026-09-23 review of B08, I1). The call used to
// merge the map under s.ctl.WithServerLock, which is the control plane's own
// per-server lock: a start holds it through its readiness loop (up to the
// modded start timeout), the first-boot bake through EnsureRunning and a stop
// through Hibernate, so a Settings save made during any of them waited for it
// and could outlast the panel's 20 s timeout, which reports the save as failed.
//
// online-mode is not the caller's to set for a network member
// (keepStoredOnlineMode): the network owns that setting, and the panel's
// greyed-out toggle only covers one of this RPC's callers.
//
// The row is read before the patch is validated: a level-name sent back
// unchanged is exempt from validation (withoutUnchangedLevelName), so the
// answer depends on the stored value, and ownServer has to turn a caller who
// is not a member away before that answer can tell them anything about it.
func (s *Service) SetServerProperties(ctx context.Context, r *pb.SetServerPropertiesRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	patch := withoutUnchangedLevelName(srv, r.Properties)
	if err := serverprops.ValidatePatch(patch); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	var idle *int // nil: the request leaves the timeout out, keep the stored one
	if r.IdleTimeoutMinutes != nil {
		v := int(*r.IdleTimeoutMinutes)
		if v < 0 || v > 1440 {
			return nil, status.Error(codes.InvalidArgument, "idle_timeout_minutes must be between 0 and 1440")
		}
		idle = &v
	}
	set, clear := serverprops.Split(keepStoredOnlineMode(srv, patch))
	updated, err := s.patchProperties(ctx, r.Id, set, clear, idle)
	if _, isStatus := status.FromError(err); err != nil && isStatus {
		return nil, err // the world-change refusal
	}
	if err != nil {
		return nil, propertiesWriteErr("SetServerProperties", r.Id, err)
	}
	s.recordAudit(ctx, r.Id, "settings.properties", "")
	return s.toPB(ctx, updated), nil
}

// propertiesWriteErr answers a failed Cache.PatchServerProperties for
// SetServerProperties, SetWhitelistEnforced and SetActiveWorld. pgx.ErrNoRows
// is the store's UPDATE finding no row: the server was deleted, or renamed
// away, after ownServer found it. These writers do not hold the lifecycle lock
// DeleteServer and RenameServer take, so that can happen, and the answer is
// the NotFound ownServer gives a moment later rather than "internal error"
// (2026-09-23 review of B08's fix, M7). Anything else is logged and internal.
func propertiesWriteErr(op, id string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return status.Errorf(codes.NotFound, "server %q not found", id)
	}
	log.Printf("%s: persist %q: %v", op, id, err)
	return status.Error(codes.Internal, "internal error")
}

// withoutUnchangedLevelName returns props without level-name when the caller
// sends back exactly the level-name srv already stores, and props itself
// otherwise. A read-modify-write caller (over the SDK, MCP or raw REST — the
// ops runbooks send the complete map — and the panel's Settings form until
// 2026-09) sends every stored key back next to the one it changes — and a
// level-name stored before serverprops.Validate refused path-like names
// (worlds/survival: a nested world folder, which Minecraft accepts) then failed
// validation on every save, whatever the save was about (RV-ISO-1). Sending the
// stored value back is not setting it, any more than leaving level-name out of
// the patch is: either way the stored value stays and is not validated again.
// Writing any OTHER level-name — a first one, or a different one — is
// validated in full (serverprops.ValidatePatch), so a path-like value still
// cannot be written; ResetServerWorld and provision's hardcore patch refuse
// the stored one where they would use it as a path.
func withoutUnchangedLevelName(srv store.Server, props map[string]string) map[string]string {
	stored, had := srv.Properties["level-name"]
	if sent, ok := props["level-name"]; !ok || !had || sent != stored {
		return props
	}
	out := make(map[string]string, len(props))
	for k, v := range props {
		if k != "level-name" {
			out[k] = v
		}
	}
	return out
}

// versionChangeRefusal is a version change's preconditions once the caller is
// authorized (owner via ownServer, admin via requireAdmin — admin-ops, slice
// 3, Task 5): runVersionChange asks it before the answer, again under the lock
// before the snapshot, and once more right before the write. Refused: a server
// that is running/starting/stopping (booting the old version while the row
// already says the new one), a modpack-managed one (its manifest pins
// loader+version; a manual change would desync the install), a type a
// network's proxy or backend cannot take, the RAM floors CreateServer enforces
// for modded cores and VELOCITY proxies, and a hidden type the account may
// not use.
func (s *Service) versionChangeRefusal(ctx context.Context, srv store.Server, typ, version string) error {
	switch srv.State {
	case "running", "starting", "stopping":
		return status.Error(codes.FailedPrecondition, versionStoppedFirstText)
	}
	if srv.ModpackPlatform != "" {
		return status.Error(codes.FailedPrecondition, "server is managed by a modpack")
	}
	// A VELOCITY proxy must not be able to change away from VELOCITY out from
	// under a network that depends on it — symmetric to DeleteServer's guard
	// via a different door (task-7 review). proxyBlocksRemoval covers BOTH
	// ways this can go wrong (task 8, review fix round 1, Critical): backends
	// on srv's own node would be orphaned exactly as if the proxy had been
	// deleted outright, AND — independently — if srv is the network's
	// permanent anchor (server_networks.proxy_server_id, never updated after
	// CreateNetwork), the network row would keep pointing at a server that's
	// no longer a proxy even though nothing cascades it away this time (no
	// delete, just a type change) — the exact case the pre-task-8 guard
	// existed for. See proxyBlocksRemoval's doc for why proxyHasBackends
	// alone does not subsume the anchor case.
	if srv.Type == "VELOCITY" && typ != "VELOCITY" && s.networks != nil {
		blocked, reason, herr := s.proxyBlocksRemoval(ctx, srv)
		if herr != nil {
			log.Printf("versionChangeRefusal: proxyBlocksRemoval %q: %v", srv.ID, herr)
			return status.Error(codes.Internal, "internal error")
		}
		if blocked {
			return status.Error(codes.FailedPrecondition, reason)
		}
	}
	// N4 (go-fix round 3, "found but NOT fixed": final-go-fix3-report.md):
	// AttachServer's own N3 guard (networks.go, provision.NetworkBackendEligible)
	// closed the front door — a server can no longer JOIN a network with a type
	// the backend render refuses. This RPC is the second door into the exact
	// same end state: an already-attached backend (srv.NetworkID != "") retyping
	// IN PLACE to something ineligible, bypassing N3 entirely because it never
	// re-attaches. Without this the row would end up with NetworkID != "" and a
	// type provision.NetworkBackendEligible rejects — the render then refuses
	// the server's NEXT wake (PreStart), which under scale-to-zero can be hours
	// or days later, discovered by a player who can't join rather than the
	// owner who made the choice. Same predicate as AttachServer, so attach-time
	// and retype-time can never classify a type differently.
	//
	// Scoped to srv.Type != "VELOCITY": a network's own proxy also carries a
	// non-empty NetworkID (AddProxyToNetwork sets it), and
	// provision.NetworkBackendEligible("VELOCITY") is false — an unscoped guard
	// would refuse a proxy re-declaring its own VELOCITY type (an ordinary
	// version bump) or changing away from it, which the guard above (and
	// proxyBlocksRemoval) already governs completely on its own terms. This
	// guard only ever concerns a BACKEND's type, never a proxy's.
	if srv.Type != "VELOCITY" && srv.NetworkID != "" && !provision.NetworkBackendEligible(typ) {
		return status.Errorf(codes.FailedPrecondition,
			"server type %q does not support modern forwarding for a network backend; detach this server from its network first if you want to switch to it (only PAPER and PURPUR can stay attached)", typ)
	}
	if moddedServerType(typ) && srv.RamMB < 4096 {
		return status.Error(codes.InvalidArgument, errModdedRAM)
	}
	if typ == "VELOCITY" && srv.RamMB < 2048 {
		return status.Error(codes.InvalidArgument, errProxyRAM)
	}
	// Hidden-type gate (task-4, pumpkin-community-server): without this, an
	// existing server could acquire PUMPKIN via a version-change instead of
	// CreateServer, bypassing the allowlist entirely.
	if !s.experimentalTypeAllowed(typ, srv.AccountID) {
		return status.Error(codes.InvalidArgument, errInvalidServerType)
	}
	return nil
}

// applyServerVersion writes the new type and version — the change itself,
// after the snapshot — and clears the mod verdicts the old ones earned.
func (s *Service) applyServerVersion(ctx context.Context, srv store.Server, typ, version string) (store.Server, error) {
	updated, err := s.cache.SetServerTypeVersion(ctx, srv.ID, typ, version)
	if err != nil {
		log.Printf("applyServerVersion: %q: %v", srv.ID, err)
		return store.Server{}, status.Error(codes.Internal, "internal error")
	}
	// Every verdict on this server was earned against the OLD type+version, so
	// a real change to either makes it a statement about a loader/version the
	// server no longer runs (PAPER->FABRIC changes the loader just as much as
	// a version bump changes the build). Cleared, not re-checked: re-checking
	// here would put one upstream call per plugin inside this RPC and let a
	// slow catalog fail a version change the customer is entitled to make.
	// The revalidator picks these rows up first — ListServerModsForCheck
	// orders NULLS FIRST. Best-effort: never fail the RPC over this. Guarded
	// on an actual change so a no-op re-save of the same type+version doesn't
	// throw away verdicts the revalidator would then have to re-earn for
	// nothing. Lives here (not in the two callers) so both UpdateServerVersion
	// and AdminSetServerVersion get it from the one place they both funnel
	// through — the exact way it went missing from the admin path the first
	// time this was written.
	// s.mods is nil in tests that construct a Service for unrelated RPCs (e.g.
	// network guards) and never touch mods.
	if s.mods != nil && (srv.Type != typ || srv.Version != version) {
		if n, ierr := s.mods.InvalidateServerModVerdicts(ctx, srv.ID); ierr != nil {
			log.Printf("applyServerVersion: invalidate verdicts %q: %v", srv.ID, ierr)
		} else if n > 0 {
			log.Printf("applyServerVersion: %q: %d mod verdicts invalidated by type/version change", srv.ID, n)
			// Re-earn them now instead of leaving them stale for up to an hour
			// (see onModVerdictsInvalidated's doc). Only when n > 0: nothing
			// was cleared, so there is nothing for SweepServer to re-check.
			if s.onModVerdictsInvalidated != nil {
				s.onModVerdictsInvalidated(srv.ID)
			}
		}
	}
	return updated, nil
}

// versionChange is one version change, as its caller may make it: the owner
// through UpdateServerVersion, a platform admin through AdminSetServerVersion.
type versionChange struct {
	id, typ, version string
	// accountID is the account its activity-log lines are written for: empty
	// means the caller's; an admin's names the server's. suffix ends every
	// line's detail — " (admin)" for an admin's change.
	accountID, detail, suffix string
	// read is the server's row, as the caller may read it.
	read func(ctx context.Context) (store.Server, error)
}

// runVersionChange runs a version change like a restore (R-N4 B8, ADR-0102
// §5; bak-11): its preconditions and the snapshot's space are checked before
// the answer; then, detached from the request and under the lifecycle lock,
// they are checked again, the server's files are snapshotted ("Before version
// change", 72 hours) and the type and version are written. A large server's
// snapshot takes minutes — the answer is then DeadlineExceeded ("still
// running"), and the outcome is in the activity log (settings.version, or
// its _refused / _failed / _without_snapshot). release is the server's guard,
// let go when the change ends.
func (s *Service) runVersionChange(ctx context.Context, release func(), vc versionChange) (store.Server, error) {
	srv, err := vc.read(ctx)
	if err == nil {
		err = s.versionChangeRefusal(ctx, srv, vc.typ, vc.version)
	}
	// Under the guard, so no backup changes the numbers before the snapshot.
	if err == nil && s.takesSnapshots() {
		err = s.checkSnapshotBudget(ctx, srv, "changing the version")
	}
	if err != nil {
		release()
		return store.Server{}, err
	}
	var updated store.Server
	check := func(ctx context.Context) (store.Server, error) {
		cur, err := vc.read(ctx)
		if err != nil {
			return store.Server{}, err
		}
		return cur, s.versionChangeRefusal(ctx, cur, vc.typ, vc.version)
	}
	err = s.runAfterSnapshot(ctx, release, snapshotOp{
		serverID:       vc.id,
		accountID:      vc.accountID,
		reason:         backup.ReasonVersionChange,
		audit:          "settings.version",
		auditDetail:    func() string { return vc.detail },
		auditSuffix:    vc.suffix,
		snapshotFailed: versionSnapshotFailedText,
		stillRunning:   versionStillRunningText,
		check: func(ctx context.Context) error {
			_, err := check(ctx)
			return err
		},
		change: func(ctx context.Context) error {
			// Read again after the snapshot: the lock kept the server
			// stopped, but a network attach or a Settings save does not wait
			// for it.
			cur, err := check(ctx)
			if err != nil {
				return err
			}
			u, err := s.applyServerVersion(ctx, cur, vc.typ, vc.version)
			if err != nil {
				return err
			}
			updated = u
			return nil
		},
	})
	if err != nil {
		// updated may still be written by a change past the handoff.
		return store.Server{}, err
	}
	return updated, nil
}

// UpdateServerVersion changes a stopped server's core type and Minecraft
// version. This is purely a DB update: provision.EnsureCurrent (PreStart hook)
// sees the TYPE/VERSION drift on the next start and recreates the container;
// /data is a bind mount and survives (ADR-0013) — nothing else to do here.
// Modpack-managed servers are refused: the modpack manifest pins their
// loader+version, and a manual change would desync the install. The guarded
// core is shared with AdminSetServerVersion (admin-ops, slice 3, Task 5) via
// runVersionChange.
func (s *Service) UpdateServerVersion(ctx context.Context, r *pb.UpdateServerVersionRequest) (*pb.Server, error) {
	if !validServerTypes[r.Type] {
		return nil, status.Error(codes.InvalidArgument, errInvalidServerType)
	}
	if r.Version == "" {
		return nil, status.Error(codes.InvalidArgument, "version is required")
	}
	if err := s.checkVersionRequest(ctx, r.Type, r.Version); err != nil {
		return nil, err
	}
	// The guard first: the change takes a pre-change snapshot, and a restore,
	// reset or second snapshot must not run beside it (R-N4 B2). Any member
	// ownServer admits may change the version — its in-lock gate is ownServer.
	release, err := s.claimDestructiveOp(ctx, r.Id, destructiveOp{stoppedFirst: versionStoppedFirstText})
	if err != nil {
		return nil, err
	}
	// The snapshot and the write run under the per-server lock (mirrors
	// SetServerPlan): a wake-on-join between the state check and the UPDATE
	// would otherwise boot the old version while the row already says the new
	// one.
	updated, err := s.runVersionChange(ctx, release, versionChange{
		id: r.Id, typ: r.Type, version: r.Version,
		detail: r.Type + " " + r.Version,
		read:   func(ctx context.Context) (store.Server, error) { return s.ownServer(ctx, r.Id) },
	})
	if err != nil {
		return nil, err
	}
	return s.toPB(ctx, updated), nil
}

// resetStoppedFirstText is the refusal a customer sees when a world reset is
// attempted on a server that is not fully stopped — the single source for
// ResetServerWorld's own state check and for the owning node's refusal.
const resetStoppedFirstText = "stop the server before resetting its world"

// versionStoppedFirstText is the refusal for a version change on a server that
// is not fully stopped — the early check before the guard and the one under
// the lock say the same.
const versionStoppedFirstText = "stop the server before changing its version"

// versionSnapshotFailedText is the answer — and the activity-log line — when
// the safety snapshot before a version change fails: nothing is changed.
const versionSnapshotFailedText = "could not take the safety snapshot of the current files before changing the version. Nothing was changed; try again"

// versionStillRunningText is the answer when a version change outlives the
// handoff wait: its snapshot of a large server can take minutes (bak-11).
const versionStillRunningText = "version change still running; the server will be usable once it finishes"

// resetSnapshotFailedText is the answer — and the activity-log line — when the
// safety snapshot before a world reset fails: nothing is deleted.
const resetSnapshotFailedText = "could not take the safety snapshot of the current files before resetting the world. Nothing was deleted; try again"

// resetWorldSwitchedText is the refusal of a reset whose world stopped being
// the active one while its snapshot was taken: it would reset the other.
const resetWorldSwitchedText = "the active world changed while the files were being saved. Nothing was reset; reset again if you still want to"

// resetStillRunningText is the answer when a world reset outlives the handoff
// wait: its snapshot of a large world can take minutes.
const resetStillRunningText = "world reset still running; the server will be usable once it finishes"

// resetLevelNameErr refuses a reset whose level-name is not a single folder
// name. A row stored before serverprops.Validate refused path-like level-names
// can still carry one. provision.ResetWorld refuses it too (on whichever node
// owns the data dir), but that refusal would reach the owner only as "internal
// error" — say what is wrong and where to fix it instead, before the router is
// ever called. The Worlds tab lists worlds at the top level of the server's
// files and under saves/ (listWorlds), so a world kept in any other subfolder —
// the worlds/survival shape — has to be moved up before Set active can pick it.
func resetLevelNameErr(srv store.Server) error {
	if lvl := srv.Properties["level-name"]; serverprops.PathLikeLevelName(lvl) {
		return status.Errorf(codes.FailedPrecondition, "level-name %q is not a single folder name, so the world to reset cannot be located safely. Pick the world with Set active on the Worlds tab first. A world that is not listed there has to be moved to the top level of the server's files before it can be picked", lvl)
	}
	return nil
}

// ResetServerWorld deletes a stopped server's world directories so the next
// start regenerates them from the current world-type settings. Destructive but
// necessary: Minecraft only honors a level-type/generator-settings change on a
// fresh world. Refused while the server is live (mirrors UpdateServerVersion).
//
// Since R-N4 B7 it runs like a restore (runAfterSnapshot): the server's files
// are snapshotted first — "Before world reset", 72 hours — so the reset can be
// undone, and a large world answers "still running" rather than holding the
// request for the whole snapshot.
func (s *Service) ResetServerWorld(ctx context.Context, r *pb.ResetServerWorldRequest) (*pb.Server, error) {
	releaseGuard, err := s.claimDestructiveOp(ctx, r.Id, destructiveOp{minRole: "owner", stoppedFirst: resetStoppedFirstText})
	if err != nil {
		return nil, err
	}
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		releaseGuard()
		return nil, err
	}
	// The world the reset is for: the one active now. The node resets
	// whatever world is active when it deletes, and the snapshot before can
	// take minutes: no switching to another world until the reset ends (B7a
	// delta review, I1). A switch that landed since srv was read is caught by
	// change's own re-read.
	world := activeWorld(srv)
	unmark := s.markWorldChange(r.Id, worldChange{reset: true, world: world})
	release := func() { unmark(); releaseGuard() }
	// Early answers, before the answer "started": a level-name the reset
	// cannot act on, and a snapshot that would not fit. Under the guard, so no
	// backup changes the numbers before the snapshot.
	err = resetLevelNameErr(srv)
	if err == nil && s.takesSnapshots() {
		err = s.checkSnapshotBudget(ctx, srv, "resetting the world")
	}
	if err != nil {
		release()
		return nil, err
	}
	var updated store.Server
	err = s.runAfterSnapshot(ctx, release, snapshotOp{
		serverID:       r.Id,
		reason:         backup.ReasonWorldReset,
		audit:          "world.reset",
		auditDetail:    func() string { return world },
		snapshotFailed: resetSnapshotFailedText,
		stillRunning:   resetStillRunningText,
		check: func(ctx context.Context) error {
			srv, err := s.ownServer(ctx, r.Id)
			if err != nil {
				return err
			}
			if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
				return err
			}
			if liveState(srv.State) {
				return status.Error(codes.FailedPrecondition, resetStoppedFirstText)
			}
			if err := resetLevelNameErr(srv); err != nil {
				return err
			}
			updated = srv
			return nil
		},
		change: func(ctx context.Context) error {
			// Read again, right before deleting: the node resets whatever
			// level-name names now, and a switch that began before the mark
			// can land during the snapshot.
			fresh, err := s.ownServer(ctx, r.Id)
			if err != nil {
				return err
			}
			if activeWorld(fresh) != world {
				return status.Error(codes.FailedPrecondition, resetWorldSwitchedText)
			}
			if err := s.router.ResetWorld(ctx, r.Id); err != nil {
				log.Printf("ResetServerWorld: %q: %v", r.Id, err)
				// The owning agent refused: the container runs (bak-01).
				if status.Code(err) == codes.FailedPrecondition {
					return status.Error(codes.FailedPrecondition, resetStoppedFirstText)
				}
				return status.Error(codes.Internal, "internal error")
			}
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	return s.toPB(ctx, updated), nil
}

// sftpCredFor mints a new password, persists its hash (enabled), and returns
// the one-time plaintext + connection info. Both EnableSftp and RotateSftpPassword
// delegate here.
func (s *Service) sftpCredFor(ctx context.Context, id string) (*pb.SftpCredential, error) {
	srv, err := s.ownServer(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
		return nil, err
	}
	plain, err := sftp.GeneratePassword()
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	hash, err := sftp.HashPassword(plain)
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	if _, err := s.cache.SetServerSftp(ctx, id, true, hash); err != nil {
		log.Printf("EnableSftp %q: %v", id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.SftpCredential{
		Password: plain,
		Host:     srv.Hostname,
		Port:     int32(s.sftpPort),
		Username: srv.ID,
	}, nil
}

func (s *Service) EnableSftp(ctx context.Context, r *pb.SftpRequest) (*pb.SftpCredential, error) {
	cred, err := s.sftpCredFor(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	s.recordAudit(ctx, r.Id, "sftp.enable", "")
	return cred, nil
}

func (s *Service) RotateSftpPassword(ctx context.Context, r *pb.SftpRequest) (*pb.SftpCredential, error) {
	cred, err := s.sftpCredFor(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	s.recordAudit(ctx, r.Id, "sftp.rotate", "")
	return cred, nil
}

func (s *Service) DisableSftp(ctx context.Context, r *pb.SftpRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
		return nil, err
	}
	updated, err := s.cache.SetServerSftp(ctx, r.Id, false, "")
	if err != nil {
		log.Printf("DisableSftp %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.recordAudit(ctx, r.Id, "sftp.disable", "")
	return s.toPB(ctx, updated), nil
}

// createState: modpack servers are born installing (pre-install pass);
// everything else defaults to hibernated in the store layer.
func createState(modpackPlatform string) string {
	if modpackPlatform != "" {
		return "installing"
	}
	return ""
}

// enrichStartup fills boot-progress fields on out when srv is still starting and
// the cache has progress for it. No-op otherwise (and when no cache is wired).
func (s *Service) enrichStartup(out *pb.Server, srv store.Server) {
	if s.startupCache == nil || srv.State != "starting" {
		return
	}
	if p, ok := s.startupCache.Get(srv.ID); ok {
		out.StartupPhase = p.Phase
		out.StartupPercent = p.Percent
	}
}

func (s *Service) GetServer(ctx context.Context, r *pb.GetServerRequest) (*pb.Server, error) {
	v, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	out := s.toPB(ctx, v)
	s.enrichStartup(out, v)
	// The node-move projection is filled HERE and nowhere else: this is the
	// only response the panel reads it from (the server detail page), and it
	// is the expensive one to compute — see enrichMoveOffer and toPB's own
	// doc comment (final fix wave, IMPORTANT 3).
	s.enrichMoveOffer(ctx, out, v)
	s.enrichPreviousNames(ctx, out, v)
	return out, nil
}

func (s *Service) ListServers(ctx context.Context, r *pb.ListServersRequest) (*pb.ListServersResponse, error) {
	role, err := s.requireMemberOfRole(ctx, r.AccountId, "limited")
	if err != nil {
		return nil, err
	}
	rows, err := s.cache.ListServersByAccount(ctx, r.AccountId)
	if err != nil {
		log.Printf("ListServers: account %q: %v", r.AccountId, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	// A limited member's list is their scope, not the account's inventory. An
	// empty scope yields an empty list — a valid state, not an error.
	if role == "limited" {
		ids, err := s.members.ListServerIDsForMember(ctx, r.AccountId, callerUser(ctx))
		if err != nil {
			log.Printf("ListServers: scope %q: %v", r.AccountId, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		allowed := make(map[string]bool, len(ids))
		for _, id := range ids {
			allowed[id] = true
		}
		kept := rows[:0]
		for _, v := range rows {
			if allowed[v.ID] {
				kept = append(kept, v)
			}
		}
		rows = kept
	}
	out := &pb.ListServersResponse{}
	for _, v := range rows {
		pbSrv := s.toPB(ctx, v)
		s.enrichStartup(pbSrv, v)
		out.Servers = append(out.Servers, pbSrv)
	}
	return out, nil
}

// heldNameRecords lists the DNS records of the names srv still holds after
// renames (store.HeldHostnames) plus each held label's legacy per-node
// aliases — exactly what the hold sweep would delete when those holds expire
// (releasedDNSNames), deduplicated.
func heldNameRecords(srv store.Server) []string {
	var out []string
	seen := map[string]bool{}
	for _, held := range store.HeldHostnames(srv) {
		label, _, _ := strings.Cut(held, ".")
		_, drop := store.SplitAliasesByLabel(srv.HostnameAliases, label)
		for _, name := range releasedDNSNames(drop, label, "") {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func (s *Service) DeleteServer(ctx context.Context, r *pb.DeleteServerRequest) (*pb.DeleteServerResponse, error) {
	// deletedPlan/deletedNodeID are captured inside the lock (from the owned
	// record) so the free-tier waitlist hook below — which must run only
	// AFTER the delete has actually committed — knows whether this was a
	// free-plan server and which node/region it occupied.
	var deletedPlan, deletedNodeID, deletedHostname string
	// deletedHeld: the DNS names of the holds the delete cascades away
	// (ADR-0083, final review M2) — see heldNameRecords.
	var deletedHeld []string
	// Under the per-server lock: a reconcile tick between Deprovision and the
	// row delete would otherwise recreate the container as a permanent orphan.
	err := s.ctl.WithServerLock(r.Id, func() error {
		srv, err := s.ownServer(ctx, r.Id)
		if err != nil {
			return err
		}
		if err := s.requireMemberOf(ctx, srv.AccountID, "owner"); err != nil {
			return err
		}
		// A node move in flight refuses the delete HERE — before any
		// destructive step (re-review, BLOCKING 1). The router's own
		// refuseIfMoving gate on Deprovision (further down) cannot carry this
		// alone: DeleteServer's FIRST destructive act is dropping the
		// customer's managed database, and DropDatabase has no such gate —
		// it routes by id to the source node and succeeds. Before this check
		// a Delete pressed during a move destroyed the database on the node,
		// left both rows in place, and answered with the sentence below,
		// which reads as "nothing happened"; a customer who then changed
		// their mind was silently left without their database.
		//
		// Checked here rather than by hoisting Deprovision above the drop, so
		// every OTHER Deprovision failure keeps the best-effort handling it
		// has always had (an unreachable node must not strand an undeletable
		// row). The Deprovision gate below stays as the backstop for a move
		// that begins after this check.
		//
		// s.moves is the SAME *servermove.Inflight main.go hands to
		// router.SetMovingCheck (svc.SetMoveWatcher), so both gates read one
		// truth; nil-safe — nil means nothing is ever moving.
		// lifecycle.ErrServerMovingText is the single source for the sentence.
		if s.moves != nil && s.moves.Moving(r.Id) {
			return status.Error(codes.FailedPrecondition, lifecycle.ErrServerMovingText)
		}
		// A VELOCITY proxy must not be deletable out from under a network that
		// depends on it (task-5 review mandate c; nil-safe like the other
		// optional subsystems this method already gates on). proxyBlocksRemoval
		// covers BOTH ways this can go wrong (task 8, review fix round 1,
		// Critical): backends on srv's own node would be permanently orphaned,
		// AND — independently — if srv is the network's permanent anchor
		// (server_networks.proxy_server_id, `ON DELETE CASCADE`, never updated
		// after CreateNetwork), deleting srv cascades the ENTIRE network row
		// away even when srv's own node has zero backends right now (the
		// common multi-region shape — the anchor's node is often empty while
		// every real backend lives behind a different, later-attached proxy in
		// another region). proxyHasBackends alone (task 8's original guard)
		// missed that second case — reproduced on a live schema during review
		// — see proxyBlocksRemoval's doc for the full mechanism.
		if srv.Type == "VELOCITY" && s.networks != nil {
			blocked, reason, herr := s.proxyBlocksRemoval(ctx, srv)
			if herr != nil {
				log.Printf("DeleteServer: proxyBlocksRemoval %q: %v", r.Id, herr)
				return status.Error(codes.Internal, "internal error")
			}
			if blocked {
				return status.Error(codes.FailedPrecondition, reason)
			}
		}
		deletedPlan, deletedNodeID, deletedHostname = srv.Plan, srv.NodeID, srv.Hostname
		deletedHeld = heldNameRecords(srv)
		// Best-effort: drop the managed database before deprovisioning the container.
		// The metadata row is removed via CASCADE when the server row is deleted, so
		// we only need to clean up the actual database on the node.
		if s.databaseStore != nil {
			if rec, err := s.databaseStore.GetServerDatabase(ctx, r.Id); err == nil {
				if derr := s.router.DropDatabase(ctx, r.Id, rec.DBName, rec.DBUser); derr != nil {
					log.Printf("DeleteServer: drop db %q: %v", r.Id, derr)
				}
			}
		}
		// Best-effort by design (маршрутизирует по id, предполагает соглашение
		// mc_<id>): an unreachable node must not leave the customer with a row
		// they cannot delete, and the orphaned container is swept by
		// reconcile. ErrServerMoving is the one exception — it is a REFUSAL,
		// not a hiccup: the move is still copying from the source this call
		// would destroy, and deleting the row anyway would tell the customer
		// the delete succeeded while a pipeline keeps running against a server
		// nobody will ever route to (final fix wave, IMPORTANT 5).
		// lifecycle.ErrServerMovingText is the single source for the sentence
		// (StartServer's cascade maps the same sentinel to the same constant).
		if derr := s.router.Deprovision(ctx, r.Id); derr != nil {
			if errors.Is(derr, lifecycle.ErrServerMoving) {
				return status.Error(codes.FailedPrecondition, lifecycle.ErrServerMovingText)
			}
			log.Printf("DeleteServer: deprovision %q: %v", r.Id, derr)
		}
		if err := s.cache.DeleteServer(ctx, r.Id); err != nil {
			log.Printf("DeleteServer: %q: %v", r.Id, err)
			return status.Error(codes.Internal, "internal error")
		}
		// Written under the lock, before a create of the same name can take
		// it: a line written after would be newer than the next server's
		// creation and land in its log. Detached — the server is gone either
		// way.
		s.recordAuditDetached(ctx, r.Id, "server.delete", "")
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Best-effort: drop the per-server DNS record. Orphans (delete failed) are
	// swept by ReconcileDNS. No-op unless region-less addressing is fully configured.
	if s.regionlessEnabled && deletedHostname != "" {
		if err := s.dns.DeleteA(ctx, deletedHostname); err != nil {
			log.Printf("DeleteServer: DNS delete %q failed (will reconcile): %v", deletedHostname, err)
		}
	}
	// The held names too (ADR-0083, spec §7.3, final review M2): their hold
	// rows went with the server (ON DELETE CASCADE), so the hold sweep will
	// never visit them, and ReconcileDNS never deletes an alias pin. Nothing
	// else would ever remove these records — a failure is logged for the
	// operator, not retried.
	if s.regionlessEnabled && s.dns != nil {
		for _, name := range deletedHeld {
			if err := s.dns.DeleteA(ctx, name); err != nil {
				log.Printf("DeleteServer: DNS delete of held name %q failed — orphaned pinned record, delete it by hand: %v", name, err)
			}
		}
	}
	// Drop per-server collaborator state (idle monitor entry) only after the row
	// is gone, so the map can't leak across create/delete churn. Nil-safe.
	if s.onServerDeleted != nil {
		s.onServerDeleted(r.Id)
	}
	// Free-tier waitlist re-offer (free-tier funnel spec, Task B4): only a
	// FREE-plan server's deprovision actually frees up a free_pool_cores slot
	// — a paid-server delete must never notify (paid plans don't draw from
	// the free pool at all). Fire-and-forget: see notifyNextWaitlisted's doc.
	if deletedPlan == "free" {
		s.notifyNextWaitlisted(ctx, s.regionForNode(deletedNodeID))
	}
	return &pb.DeleteServerResponse{}, nil
}

func (s *Service) StartServer(ctx context.Context, r *pb.StartServerRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	// Someone with access asked for this server to run: the paid idle
	// reaper's clock restarts here, whether the start below comes up or is
	// refused (paidIdleSince). Best-effort — a failed stamp only logs.
	if s.reaperStore != nil && srv.State != "running" {
		if serr := s.reaperStore.SetServerStartRequested(ctx, srv.ID); serr != nil {
			log.Printf("StartServer: stamp start_requested_at %q: %v", srv.ID, serr)
		}
	}
	// Frozen-account pre-check (admin-ops, slice 3): checked FIRST, before the
	// balance/email gates below — a freeze always wins. Friendly early exit;
	// nil-safe (see frozenPrecheck). admit()/AuthorizeWake remain the
	// authoritative gate on every wake path (mapped from the errors.Is
	// cascade below too).
	if err := s.frozenPrecheck(ctx, srv.AccountID); err != nil {
		return nil, err
	}
	// Balance gate (ADR-0020): creating a server is free, but starting it bills,
	// so refuse the start while the wallet is empty.
	pos, err := s.accountFunded(ctx, srv.AccountID)
	if err != nil {
		log.Printf("StartServer: balance %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if !pos {
		return nil, status.Error(codes.FailedPrecondition, "top up your wallet to start this server")
	}
	// Email-verification gate (ADR-0020 layer 2): only when required. Symmetric to
	// the balance gate above and to the bake-worker EmailVerifiedOK check.
	if s.emailVerifyRequired {
		ok, err := s.auth.EmailVerified(ctx, srv.AccountID)
		if err != nil {
			log.Printf("StartServer: email-verified %q: %v", r.Id, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if !ok {
			return nil, status.Error(codes.FailedPrecondition, "verify your email to start this server")
		}
	}
	// Every gate above (frozen, balance, email) has passed — this start WILL be
	// issued. Only now may the jar-update window open (Task 4); opening it any
	// earlier could leak a window into a start that never happens.
	buildWindowOpened := s.requestBuildUpdateIfVendorUp(ctx, srv)
	if err := s.router.StartAsync(ctx, r.Id); err != nil {
		// admit() checks its own gates (over-quota, node capacity, low disk,
		// free-pool/spend-cap, ...) for the first time in this request, deeper
		// than every check above — so a marker THIS call just opened must be
		// cleared on EVERY error return from here, not just the ones the
		// errors.Is cascade below names (review finding on Task 4: those gates
		// are transient, and a stale open marker would let a later unrelated
		// start consume it). Placed before the cascade so it covers the
		// fallthrough Internal case too.
		if buildWindowOpened {
			s.clearBuildUpdateBestEffort(ctx, r.Id)
		}
		// admit gates the freeze too (covers a freeze that races the explicit
		// pre-check above, and all non-RPC wake paths) — checked first, mirroring
		// admit()'s gate ordering.
		if errors.Is(err, lifecycle.ErrAccountFrozen) {
			return nil, status.Error(codes.FailedPrecondition, "account is suspended. Contact support")
		}
		// Node-transfer gate (task 5): the server's data is mid-copy to another
		// node; starting it here would make the destination's copy stale.
		// lifecycle.ErrServerMovingText is the single source for this text
		// (review finding 7) — reused by RestartServer's cascade below and
		// admin_ops.go's adminPowerLifecycleErr; don't restate the literal.
		if errors.Is(err, lifecycle.ErrServerMoving) {
			return nil, status.Error(codes.FailedPrecondition, lifecycle.ErrServerMovingText)
		}
		if errors.Is(err, lifecycle.ErrNodeAtCapacity) {
			if s.pressureSignal != nil {
				s.pressureSignal(s.regionForNode(srv.NodeID), fleet.Demand{RAMMb: srv.RamMB, Modded: moddedServerType(srv.Type)})
			}
			// Task 13 (2026-07-28 incident): a server that has never been
			// started has no world worth protecting behind an honest refusal —
			// its data dir is empty or near-empty, so the move costs about a
			// second and can happen SYNCHRONOUSLY, right here, instead of
			// making the client wait behind a preventive rebalance. Any
			// failure inside the helper (ineligible, no target, move failed,
			// retry failed) falls back to THIS SAME capacity refusal below,
			// never a less honest "internal error" (task-13-brief
			// resolution #3) — the helper reports success/failure only, it
			// never returns an error of its own.
			if s.tryReactiveMigrateOnCapacityRefusal(ctx, srv) {
				if buildWindowOpened {
					// The clear a few lines above fired for the FIRST StartAsync
					// call, which never actually started anything — the retried
					// call inside the helper above is the one that landed for
					// real, so reopen the window for it here rather than
					// silently skipping this start's jar-update opportunity
					// (review minor 3).
					buildWindowOpened = s.requestBuildUpdateIfVendorUp(ctx, srv)
				}
				s.recordAudit(ctx, r.Id, "power.start", "")
				return s.GetServer(ctx, &pb.GetServerRequest{Id: r.Id})
			}
			return nil, status.Error(codes.ResourceExhausted, "node at capacity")
		}
		if errors.Is(err, lifecycle.ErrNodeLowOnDisk) {
			return nil, status.Error(codes.ResourceExhausted, "node is low on disk")
		}
		if errors.Is(err, lifecycle.ErrOverQuota) {
			return nil, status.Error(codes.FailedPrecondition, "server is over its disk quota. Delete files; it's rechecked every few minutes")
		}
		// admit gates balance + email-verify too (covers a balance/verify change
		// that races the explicit checks above, and all non-RPC wake paths).
		if errors.Is(err, lifecycle.ErrInsufficientBalance) {
			return nil, status.Error(codes.FailedPrecondition, "top up your wallet to start this server")
		}
		if errors.Is(err, lifecycle.ErrEmailNotVerified) {
			return nil, status.Error(codes.FailedPrecondition, "verify your email to start this server")
		}
		if errors.Is(err, lifecycle.ErrFreeGrantExhausted) {
			return nil, status.Error(codes.FailedPrecondition, "this month's free hours are used up")
		}
		if errors.Is(err, lifecycle.ErrFreePoolBusy) {
			return nil, status.Error(codes.ResourceExhausted, "free pool is busy. Try again soon")
		}
		if errors.Is(err, lifecycle.ErrSpendCapReached) {
			return nil, status.Error(codes.FailedPrecondition, "monthly spend cap reached")
		}
		log.Printf("StartServer: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.recordAudit(ctx, r.Id, "power.start", "")
	return s.GetServer(ctx, &pb.GetServerRequest{Id: r.Id})
}

// reactiveMigrationSizeThresholdMB is "no world data" for
// tryReactiveMigrateOnCapacityRefusal's synchronous rescue (task-13-brief
// resolution #1): a live-measured data dir under this is cheap enough to
// copy IN-LINE with the client's blocked start — a bare/pre-baked server
// (jar + skeleton files), never anything that looks like an actual world.
// ~64 MB leaves comfortable margin either way.
const reactiveMigrationSizeThresholdMB = 64

// tryReactiveMigrateOnCapacityRefusal is task 13's synchronous rescue for
// the 2026-07-28 incident: a server that was created and never started can
// have its node fill up with OTHER servers waking before its own first
// Start ever runs — and an honest capacity refusal is a worse answer than a
// one-second move, because there is nothing on disk yet to make that move
// risky or slow. This is the ONLY capacity refusal this treatment applies
// to; every other admission error (moving, frozen, over-quota, ...)
// surfaces unchanged, and a server that has EVER started is excluded
// categorically, whatever its measured size is right now — this also means
// a pre-baked server is never a candidate here: BakeNext boots a candidate
// through the ordinary EnsureRunning path (lifecycle/bake.go), and a
// transition to "running" is exactly what stamps LastActiveAt, so "baked at
// least once" and "LastActiveAt != nil" are the same fact by construction.
//
// Eligibility, all checked fresh on every call:
//   - srv.LastActiveAt == nil: this server has never completed a start.
//   - moveBlockerRefusal returns nil: none of the hard exclusions a move
//     physically breaks applies (Velocity network membership, external
//     backend port, per-server database, mid-install) — the SAME list and the
//     SAME derivation the rebalance loop and MigrateServer use, see
//     MoveBlockers. Fails closed if the database check cannot complete.
//   - a LIVE DirSizeMB measurement — never the periodic sweep's
//     srv.DiskUsageMB, which is stale by construction and was the exact
//     field the 2026-07-26 cluster-aware-disk-usage-fix incident showed
//     lying — reports a real (exists=true) size under
//     reactiveMigrationSizeThresholdMB. exists=false is NOT treated as "zero
//     bytes, go ahead": CreateServer's provisioning step always creates the
//     data dir synchronously (a handful of tiny seed/config files, before
//     any bake or start — internal/provision.Provision's os.MkdirAll), so a
//     real, live "no data dir at all" answer for a server that exists in the
//     cache would mean something is actually wrong (a routing gap, a node
//     that's down, ...), not a confirmed-empty world. Guessing zero there
//     would also be pointless even if harmless: Move begins by snapshotting
//     that same path (CreateTransferSnapshot), which cannot succeed against
//     a directory that genuinely isn't there — spending this path's one
//     retry on a move that cannot complete only delays the same honest
//     refusal. So exists=false is simply not eligible, logged as such.
//
// Target selection deliberately skips rebalance.PickTarget's headroom/
// hysteresis modeling: that machinery optimizes the fleet's layout, and this
// path isn't doing that — it is rescuing ONE blocked start — so any active
// same-region node that passes migrateCapacityGate (the SAME admission math
// MigrateServer itself uses) qualifies; see pickReactiveMigrationTarget.
//
// Every failure — not eligible, no mover configured, the size measurement
// erroring or reporting no live data dir, no qualifying target, the move
// itself failing, or the retried start failing again — is reported as
// false: the caller falls back to the SAME capacity refusal the request
// already had.
func (s *Service) tryReactiveMigrateOnCapacityRefusal(ctx context.Context, srv store.Server) bool {
	if srv.LastActiveAt != nil {
		return false
	}
	if s.mover == nil {
		return false
	}
	// Hard exclusions FIRST, before the live size measurement walks the world
	// tree: all four are reachable on a never-started server (AttachServer,
	// SetExternalBackend and CreateServerDatabase have no started-server
	// precondition), and AttachServer itself enforces that a network member
	// runs on its proxy's node — so without this the customer's own Start
	// click would silently break an invariant the API refuses to let that
	// same customer break (whole-branch review, CRITICAL 1). Same list, same
	// derivation as MigrateServer and the rebalance loop: see MoveBlockers.
	if err := s.moveBlockerRefusal(ctx, srv); err != nil {
		log.Printf("StartServer: reactive migrate %q: %v", srv.ID, err)
		return false
	}
	mb, exists, err := s.router.DirSizeMB(ctx, srv.ID)
	if err != nil {
		log.Printf("StartServer: reactive migrate %q: measure size: %v", srv.ID, err)
		return false
	}
	if !exists {
		log.Printf("StartServer: reactive migrate %q: no live data dir measured — not eligible for the synchronous rescue", srv.ID)
		return false
	}
	if mb >= reactiveMigrationSizeThresholdMB {
		// Real world data: tugging it along synchronously while the client
		// waits would trade one honest failure for a slower, worse one —
		// the honest refusal stands (task-13-brief §7).
		return false
	}
	target := s.pickReactiveMigrationTarget(srv)
	if target == "" {
		return false
	}
	fromNode := srv.NodeID
	if err := s.mover.Move(ctx, srv.ID, fromNode, target); err != nil {
		log.Printf("StartServer: reactive migrate %q %s -> %s: %v", srv.ID, fromNode, target, err)
		// Returning false is right — the client gets the honest capacity
		// refusal it already had — but it is NOT the whole story once the flip
		// landed (whole-branch review, Important 3). Past that point the server
		// lives on the target with a container provisioned there, the source is
		// uncleaned, and its public DNS record may still resolve to the node it
		// left; if that node has no public_ip nothing self-heals, because
		// ReconcileDNS skips exactly that case. Unlike MigrateServer there is no
		// operator watching this path, so the only way anyone learns is this
		// row plus a loud log line. An outcome that cannot be confirmed — read
		// back, with the routing and node_id agreeing — is neither case and
		// says so (moveFlipLanded, orphan-guard review M-7 and I-1).
		// The rows are detached from the request, which may be why the move
		// failed.
		switch s.moveFlipLanded(ctx, srv.ID, fromNode, target) {
		case flipLanded:
			log.Printf("StartServer: reactive migrate %q: flip LANDED but the move did not finish — the server is on %s, the source on %s was not cleaned, and its public address may be stale: %v", srv.ID, target, fromNode, err)
			s.recordAuditDetached(ctx, srv.ID, auditActionReactiveMigrateIncomplete,
				fmt.Sprintf("%s -> %s: %v", fromNode, target, err))
		case flipUnknown:
			log.Printf("StartServer: reactive migrate %q: its node could not be confirmed after the failed move (unreadable, or routing and node_id disagree) — whether the flip to %s landed is UNKNOWN; check node_id and where its data is before touching %s or %s: %v", srv.ID, target, fromNode, target, err)
			s.recordAuditDetached(ctx, srv.ID, auditActionMoveUnknown,
				fmt.Sprintf("%s -> %s: %v", fromNode, target, err))
		}
		return false
	}
	// Detached, like the failure rows above: the move runs to the end even when
	// the request gave up during it (servermove.Move), so it can succeed into
	// a dead context (orphan-guard review 4, M-1).
	s.recordAuditDetached(ctx, srv.ID, auditActionReactiveMigrate,
		fmt.Sprintf("%s -> %s (capacity refusal, never started, %d MB measured)", fromNode, target, mb))
	if err := s.router.StartAsync(ctx, srv.ID); err != nil {
		log.Printf("StartServer: reactive migrate %q: retry start after move: %v", srv.ID, err)
		return false
	}
	return true
}

// pickMigrationTarget walks the active nodes of srv's own region in sorted-ID
// order and returns the first that migrateCapacityGate admits srv onto, or ""
// when none does. Sorted order buys a deterministic pick among ties only: this
// rescues one server, it does not optimise placement.
//
// allow is an optional extra predicate applied before the capacity gate; nil
// means "any active node of the region qualifies". No caller passes nil any
// more: both the owner path (ownerMoveTarget, internal/api/ownermove.go) and
// the reactive one (pickReactiveMigrationTarget below, which stopped passing
// nil in the final fix wave, IMPORTANT 2) hand in moveTargetEligible, which
// declines a node that cannot carry the server's legacy hostname aliases.
// The nil branch is kept because the parameter is optional by contract, not
// because any caller relies on it.
//
// This is pickMigrationTargetIn with the region pinned to srv's own — see
// that function for the shared candidate loop.
func (s *Service) pickMigrationTarget(srv store.Server, allow func(store.Node) bool) string {
	return s.pickMigrationTargetIn(srv, s.regionForNode(srv.NodeID), allow)
}

// pickMigrationTargetIn is pickMigrationTarget with the region named by the
// caller (ADR-0079: the owner picks a REGION, the platform picks the machine).
// One derivation, not a copy: the same-region callers reach it through
// pickMigrationTarget above, so the candidate ordering, the allow predicate and
// the capacity gate stay written once.
func (s *Service) pickMigrationTargetIn(srv store.Server, region string, allow func(store.Node) bool) string {
	s.nodeMu.RLock()
	candidates := make([]store.Node, 0, len(s.nodeByID))
	for id, n := range s.nodeByID {
		if id == srv.NodeID || n.State != "active" || n.Region != region {
			continue
		}
		candidates = append(candidates, n)
	}
	s.nodeMu.RUnlock()
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	for _, n := range candidates {
		if allow != nil && !allow(n) {
			continue
		}
		if err := s.migrateCapacityGate(srv, n.ID); err == nil {
			return n.ID
		}
	}
	return ""
}

// pickReactiveMigrationTarget finds an active node in srv's own region,
// other than its current node, with room for srv to wake there — reusing
// migrateCapacityGate (MigrateServer's own admission check, task-7 review
// finding 4) rather than a second implementation of the same math. Nodes
// are walked in sorted-ID order purely for a deterministic pick among ties:
// this rescues one server, it does not optimize placement, so the FIRST
// qualifying node wins. Returns "" when none qualifies.
//
// moveTargetEligible (ownermove.go) is passed, not nil (final fix wave,
// IMPORTANT 2). It excludes a node with no public_ip when srv carries legacy
// hostname aliases — newMoveDNSRepointer FAILS the move for that combination,
// and that step runs AFTER the node flip, so picking such a node turns a
// rescue into an *_incomplete: uncleaned source, an audit row telling the
// owner their address may be stale, and Start still refusing. This is not
// hypothetical here: CreateServer writes an alias for every server, and na-1
// is a real active production node with no public_ip — a brand-new server on
// another node hitting its first capacity refusal is precisely this path.
func (s *Service) pickReactiveMigrationTarget(srv store.Server) string {
	return s.pickMigrationTarget(srv, s.moveTargetEligible(srv))
}

func (s *Service) StopServer(ctx context.Context, r *pb.StopServerRequest) (*pb.Server, error) {
	if _, err := s.ownServer(ctx, r.Id); err != nil {
		return nil, err
	}
	if err := s.router.HibernateAsync(ctx, r.Id); err != nil {
		log.Printf("StopServer: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.recordAudit(ctx, r.Id, "power.stop", "")
	return s.GetServer(ctx, &pb.GetServerRequest{Id: r.Id})
}

// RestartServer submits through router.RestartAsync, which on the local node
// accepts the job and runs Hibernate then StartAsync in the background — the
// call returns as soon as the submit is accepted, not once the container has
// actually stopped (the panel used to freeze on the blocking variant for the
// full container-stop grace). Capacity/balance/etc. errors returned here are
// submit-time gate failures only; a start gate that fires after the
// background hibernate completes is not observable from this return value —
// it lands on the server as start_error (RecordStartError, Task 2) and the
// panel reads it from GetServer/polling, same as a background wake failure.
func (s *Service) RestartServer(ctx context.Context, r *pb.RestartServerRequest) (*pb.Server, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	if srv.State != "running" {
		return nil, status.Error(codes.FailedPrecondition, "restart needs a running server")
	}
	// Frozen-account pre-check (admin-ops, slice 3): checked before the router
	// call, mirroring StartServer. Friendly early exit; nil-safe (see
	// frozenPrecheck).
	if err := s.frozenPrecheck(ctx, srv.AccountID); err != nil {
		return nil, err
	}
	// Mirrors StartServer: only after every gate above (state check, frozen)
	// has passed, and immediately before the call that actually restarts it.
	buildWindowOpened := s.requestBuildUpdateIfVendorUp(ctx, srv)
	if err := s.router.RestartAsync(ctx, r.Id); err != nil {
		// Mirrors StartServer's router-error handling: router.RestartAsync only
		// validates unknown-id/not-running synchronously and returns that error
		// here — the errors.Is cascade below maps exactly those submit-time
		// errors. The transient admit gates (capacity/frozen/balance/etc.) run
		// in the background goroutine and, if they refuse, surface on the
		// server as start_error (RecordStartError) rather than through this
		// return value — consistent with this function's top comment. A
		// marker THIS call just opened must still be cleared on every error
		// return here, before the cascade below (review finding on Task 4).
		if buildWindowOpened {
			s.clearBuildUpdateBestEffort(ctx, r.Id)
		}
		// admit gates the freeze too (covers a freeze that races the explicit
		// pre-check above) — checked first, mirroring admit()'s gate ordering.
		if errors.Is(err, lifecycle.ErrAccountFrozen) {
			return nil, status.Error(codes.FailedPrecondition, "account is suspended. Contact support")
		}
		// Node-transfer gate (task 5): mirrors StartServer's case above — same
		// single-source text (lifecycle.ErrServerMovingText).
		if errors.Is(err, lifecycle.ErrServerMoving) {
			return nil, status.Error(codes.FailedPrecondition, lifecycle.ErrServerMovingText)
		}
		if errors.Is(err, lifecycle.ErrNodeAtCapacity) {
			return nil, status.Error(codes.ResourceExhausted, "node at capacity")
		}
		if errors.Is(err, lifecycle.ErrInsufficientBalance) {
			return nil, status.Error(codes.FailedPrecondition, "top up your wallet to start this server")
		}
		if errors.Is(err, lifecycle.ErrEmailNotVerified) {
			return nil, status.Error(codes.FailedPrecondition, "verify your email to start this server")
		}
		if errors.Is(err, lifecycle.ErrFreeGrantExhausted) {
			return nil, status.Error(codes.FailedPrecondition, "this month's free hours are used up")
		}
		if errors.Is(err, lifecycle.ErrFreePoolBusy) {
			return nil, status.Error(codes.ResourceExhausted, "free pool is busy. Try again soon")
		}
		if errors.Is(err, lifecycle.ErrSpendCapReached) {
			return nil, status.Error(codes.FailedPrecondition, "monthly spend cap reached")
		}
		log.Printf("RestartServer: %q: %v", r.Id, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	s.recordAudit(ctx, r.Id, "power.restart", "")
	return s.GetServer(ctx, &pb.GetServerRequest{Id: r.Id})
}
