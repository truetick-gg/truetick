package store

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mchost/internal/store/sqlc"
)

// ErrDuplicateID is returned by CreateServer when the id (derived from the
// hostname label) already exists — the API maps it to AlreadyExists so the
// panel can say "name is taken" only when the name is actually taken.
var ErrDuplicateID = errors.New("server id already exists")

// ErrFreeTierLimitExceeded is returned by CreateServer when the insert would
// violate the servers_one_free_per_account partial unique index (migration
// 0038). The API layer already runs a fast-path COUNT check under the
// per-server lock before inserting, but that lock is keyed by the new
// server's id — two concurrent free-plan creates for the same account (two
// different ids) both pass the count check before either insert lands. This
// index is the actual race-safe boundary; the API's count check is best-effort
// UX (a fast, friendly rejection in the common case, not the enforcement).
var ErrFreeTierLimitExceeded = errors.New("one free server per account")

// Server is the domain model for a hosted server record.
type Server struct {
	ID                     string
	Hostname               string
	HostnameAliases        []string // extra hostnames that also resolve to this server (legacy region form; future custom domains)
	Container              string
	Addr                   string
	State                  string
	CreatedAt              time.Time
	UpdatedAt              time.Time
	LastActiveAt           *time.Time
	BakedAt                *time.Time
	BuildUpdateRequestedAt *time.Time // owner asked for a jar update; time-boxed, see provision.buildUpdateWindow
	ReapWarnedAt           *time.Time // free-tier reap warn-once marker (Task B5); nil = not yet warned
	StartRequestedAt       *time.Time // last owner Start of a stopped server, came up or not (0089); nil = never
	LastStoppedAt          *time.Time // last transition out of running (0089); nil = never left running since 0089
	AccountID              string
	NodeID                 string // data-plane node assignment (ADR-0027)
	RamMB                  int
	Type                   string
	Version                string
	ModpackPlatform        string     // ''|MODRINTH|CURSEFORGE
	ModpackRef             string     // project slug
	ModpackVersion         string     // pinned pack version/file id (mandatory for modpack servers)
	InstallError           string     // last install failure tail; '' when none
	StartError             string     // last start-failure tail; '' when none
	Plan                   string     // 'metered' | 'flat'
	PerfPreset             string     // perf-preset version stamped at create ('' = legacy/none); see perf-preset-v1 spec
	AlertWebhookURL        string     // Discord webhook for TPS alerts; '' = alerts off
	QuotaExceeded          bool       // disk quota tripped; gates start/bake until freed (ADR-0020)
	Motd                   string     // in-game description (MOTD); '' = default
	SftpEnabled            bool       // per-server SFTP access enabled (ADR-0031)
	SftpPasswordHash       string     // argon2id-encoded SFTP password hash ('' = none)
	DiskQuotaMB            int64      // admin disk-quota override in MB; 0 = use per-tier/global default
	DiskUsageMB            *int64     // last measured /data size in MB; nil = never measured
	NodeMovedAt            *time.Time // last node-rebalance move; nil = never moved (migration 0060)
	RegionChangedAt        *time.Time // last region change; nil = region never changed (migration 0077, ADR-0079)
	RenamedAt              *time.Time // last rename; nil = never renamed (migration 0079, ADR-0083)

	PublicSlug          string // "" = unset
	PublicStatusEnabled bool
	PublicShowAddress   bool
	WakeOnJoin          bool // player join wakes server; false = manual start only
	BedrockCrossplay    bool // Geyser+Floodgate bundle; drives PLUGINS in provision.BuildEnv

	NetworkID           string // server_networks.id this server belongs to; "" = not networked (ADR-0050)
	PublicJoinDisabled  bool   // private backend: both resolvers answer not-found on the public hostname (1b); reachable via network_port only
	NetworkPort         int    // node-local Velocity edge port this backend is reachable on; 0 = not allocated (migration 0054)
	ExternalBackendPort int    // public port an external proxy dials to reach this backend (0 = off)
	// ProxyServerID is NetworkID's proxy server id ON THIS SERVER'S OWN NODE
	// (server-networks phase 1c; multi-region networks Task 5). NOT a
	// servers-table column — toServer never populates it. It exists purely
	// so the value can ride cluster.SpecFromStore/StoreFromSpec
	// (ServerSpec.NetworkProxyId) exactly like NetworkID/NetworkPort do:
	// clustersvc/controlserver.go stamps it in, once, via
	// Store.NetworkProxyForNode(networkID, nodeID) — NOT the older
	// single-anchor Store.ProxyServerIDForNetwork(networkID), which cannot
	// tell one region's proxy from another's — when pushing a
	// network-member backend's spec to its (possibly DB-less) agent. "" when
	// NetworkID == "" or the lookup hasn't happened/failed/found no proxy on
	// this node yet.
	ProxyServerID string
	// NetworkMembers is a VELOCITY proxy's own-node network composition —
	// every backend on the network living on the SAME node as this proxy, as
	// (name, port) pairs the agent renders into velocity.toml's [servers]
	// block (network-config-ownership Task 3). NOT a servers-table column
	// (same treatment as ProxyServerID above): toServer never populates it.
	// clustersvc/controlserver.go's specForWatch computes it once, at spec-push
	// time, via Store.BackendsOnNode(NetworkID, NodeID), for VELOCITY servers
	// only — a backend never carries its network's composition (it doesn't
	// need it, and shipping it would be an unnecessary rehydration surface).
	NetworkMembers []NetworkMember
	// CustomDomains holds the customer's own verified domains for this server
	// (spec 2026-09-08-custom-domains-design.md). Deliberately NOT merged into
	// HostnameAliases here: that field is written back to the DB by
	// ReconcileDNS, so a merge at this layer would persist customer domains
	// into the hostname_aliases column. The merge happens only on the two read
	// projections (registry.fromStore, cluster.SpecFromStore).
	CustomDomains []string
	// NetworkAuthMode is the network's Velocity forwarding-auth mode
	// ("premium"|"offline"|""). "" means "not networked" — and, until
	// network-config-ownership Task 6 adds the backing server_networks.auth_mode
	// column, it ALSO means "not sourced yet": nothing populates this field
	// today. It exists so ServerSpec's wire shape and the SpecFromStore/
	// StoreFromSpec round-trip are ready before Task 6 wires a real value.
	NetworkAuthMode string
	// NetworkMembersComplete distinguishes "no members" from "couldn't build
	// the member list" (network-config-ownership Task 3 review round 1) — the
	// same shape of gap tick_count_live/players_live close for StatsSample.
	// false means NetworkMembers MUST NOT be trusted: a BackendsOnNode store
	// error, or a GetServer miss on any one of the ids it returned, sets this
	// false — a PARTIAL member list is more dangerous than an empty one,
	// since it looks legitimate. The velocity.toml renderer (a later task)
	// must leave its managed [servers] block untouched when this is false,
	// never render whatever partial/empty list NetworkMembers happens to
	// hold. Computed alongside NetworkMembers in specForWatch, not stored.
	NetworkMembersComplete bool

	Properties         map[string]string // editable server.properties subset; nil/empty = defaults
	IdleTimeoutMinutes int               // per-server idle timeout; 0 = global default

	Ports []ServerPort // extra host ports (extra-ports feature); host port derived
	Mods  []ServerMod  // managed mods/plugins; carried to a DB-less agent via ServerSpec
}

// Node is a data-plane node (region presence). One row per box (ADR-0027).
type Node struct {
	ID, Region, Label, Kind, Endpoint, PublicHost, PublicIP, State string
	Provider, InstanceID, Role                                     string
	CostPerHourMicros                                              int64
	ProvisionedAt, CordonedAt, CreatedAt                           time.Time
	// FreePoolCores is the operator-set core budget this node reserves for
	// free-tier servers (free-tier spec, migration 0038). Zero means the free
	// plan isn't enabled in this node's region. Set out-of-band via SQL when
	// an operator turns on the free tier for a node (v1; auto-sync from the
	// dataPlane.freePoolCores config is a follow-up) — deliberately NOT a
	// column in UpsertNode's column list, so a node re-registering at deploy
	// time (Task 8) never clobbers the operator's value back to 0.
	FreePoolCores float64
	// FreeExistenceFactor is the operator-set existence multiplier (free-tier
	// scale-up spec §3.1): the region may carry wake-slots × factor live free
	// servers. 1 (the default) = existence == wake concurrency. Values < 1 are
	// treated as 1 by the API layer (defensive floor, never a wider cap).
	FreeExistenceFactor int
}

// ServerMod is one managed mod/plugin entry (MODRINTH_PROJECTS / CURSEFORGE_FILES).
type ServerMod struct {
	ServerID    string
	Source      string // "modrinth" | "curseforge" | "upload"
	ProjectID   string
	Name        string
	VersionSpec string // '' = newest compatible (resolved by itzg)
	// VersionLabel is how a person recognises the pinned build — the build's
	// version number (Modrinth) or file name (CurseForge), recorded from the
	// catalog when the pin was set. '' = none recorded; show VersionSpec.
	VersionLabel string
	// InstallState is the last compatibility verdict for THIS row: "" (never
	// checked), "ok", or a refusal code from internal/catalog. "" reads as
	// installable — see migration 0069 for why fail-open.
	InstallState string
	// CheckedAt is when this row was LAST CHECKED, not when InstallState last
	// CHANGED (review round 3 made the old "when InstallState was written"
	// phrasing false everywhere else: SetServerModInstallState stamps
	// checked_at on every check, whether or not the verdict actually moved,
	// so the revalidator's checked_at ASC NULLS FIRST queue rotates through
	// every row instead of getting stuck re-picking one that never changes).
	// nil means never checked.
	CheckedAt *time.Time
}

// NetworkMember is one Velocity proxy's view of a single backend on its own
// node's network composition (network-config-ownership Task 3): the key the
// agent renders under velocity.toml's [servers] table (the backend's
// hostname's first label) and the node-local edge port
// (Server.NetworkPort on that backend's own row) the proxy dials to reach
// it. Computed at spec-push time, not stored — see Server.NetworkMembers.
type NetworkMember struct {
	Name string
	Port int
}

// ServerPort is one extra host port a server exposes (extra-ports feature).
// The host port itself is derived (provision.ExtraHostPort), not stored.
type ServerPort struct {
	ServerID      string
	Slot          int
	Proto         string // "tcp" | "udp"
	ContainerPort int
	Label         string
}

// Store wraps a pgxpool and exposes typed CRUD methods over the sqlc-generated queries.
type Store struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

// New opens a connection pool to dsn and returns a ready Store.
func New(ctx context.Context, dsn string) (*Store, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, q: sqlc.New(pool)}, nil
}

// Ping verifies the pool can reach Postgres and hand back a usable connection.
// Used by /healthz so a deploy that came up against a dead or unmigrated DB
// fails the job instead of reporting success.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Close releases the connection pool.
func (s *Store) Close() { s.pool.Close() }

// toServer converts a sqlc.Server row to the domain Server model.
func toServer(r sqlc.Server) Server {
	out := Server{
		ID:                 r.ID,
		Hostname:           r.Hostname,
		HostnameAliases:    r.HostnameAliases,
		Container:          r.Container,
		Addr:               r.Addr,
		State:              r.State,
		CreatedAt:          r.CreatedAt.Time,
		UpdatedAt:          r.UpdatedAt.Time,
		AccountID:          r.AccountID,
		NodeID:             r.NodeID,
		RamMB:              int(r.RamMb),
		Type:               r.Type,
		Version:            r.Version,
		ModpackPlatform:    r.ModpackPlatform,
		ModpackRef:         r.ModpackRef,
		ModpackVersion:     r.ModpackVersion,
		InstallError:       r.InstallError,
		StartError:         r.StartError,
		Plan:               r.Plan,
		PerfPreset:         r.PerfPreset,
		AlertWebhookURL:    r.AlertWebhookUrl,
		QuotaExceeded:      r.QuotaExceeded,
		Motd:               r.Motd,
		SftpEnabled:        r.SftpEnabled,
		SftpPasswordHash:   r.SftpPasswordHash,
		IdleTimeoutMinutes: int(r.IdleTimeoutMinutes),
		DiskQuotaMB:        r.DiskQuotaMb,
	}
	out.PublicStatusEnabled = r.PublicStatusEnabled
	out.PublicShowAddress = r.PublicShowAddress
	out.WakeOnJoin = r.WakeOnJoin
	out.NetworkID = r.NetworkID
	out.PublicJoinDisabled = r.PublicJoinDisabled
	out.NetworkPort = int(r.NetworkPort)
	out.ExternalBackendPort = int(r.ExternalBackendPort)
	out.BedrockCrossplay = r.BedrockCrossplay
	if r.PublicSlug.Valid {
		out.PublicSlug = r.PublicSlug.String
	}
	if len(r.Properties) > 0 {
		_ = json.Unmarshal(r.Properties, &out.Properties) // tolerate empty/legacy; empty map on {}
	}
	if r.LastActiveAt.Valid {
		t := r.LastActiveAt.Time
		out.LastActiveAt = &t
	}
	if r.BakedAt.Valid {
		t := r.BakedAt.Time
		out.BakedAt = &t
	}
	if r.BuildUpdateRequestedAt.Valid {
		t := r.BuildUpdateRequestedAt.Time
		out.BuildUpdateRequestedAt = &t
	}
	if r.ReapWarnedAt.Valid {
		t := r.ReapWarnedAt.Time
		out.ReapWarnedAt = &t
	}
	if r.StartRequestedAt.Valid {
		t := r.StartRequestedAt.Time
		out.StartRequestedAt = &t
	}
	if r.LastStoppedAt.Valid {
		t := r.LastStoppedAt.Time
		out.LastStoppedAt = &t
	}
	if r.DiskUsageMb.Valid {
		v := r.DiskUsageMb.Int64
		out.DiskUsageMB = &v
	}
	if r.NodeMovedAt.Valid {
		t := r.NodeMovedAt.Time
		out.NodeMovedAt = &t
	}
	if r.RegionChangedAt.Valid {
		t := r.RegionChangedAt.Time
		out.RegionChangedAt = &t
	}
	if r.RenamedAt.Valid {
		t := r.RenamedAt.Time
		out.RenamedAt = &t
	}
	return out
}

// CreateServer inserts a new server record AND its primary name (ADR-0083) in
// one transaction. A name held by another server (a live rename hold) fails
// on server_names' primary key and rolls the servers row back with it, so the
// namespace has no window where a server exists without owning its name.
func (s *Store) CreateServer(ctx context.Context, srv Server) (Server, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Server{}, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)
	r, err := q.CreateServer(ctx, sqlc.CreateServerParams{
		ID:              srv.ID,
		Hostname:        srv.Hostname,
		Container:       srv.Container,
		Addr:            srv.Addr,
		State:           stateOrDefault(srv.State),
		AccountID:       orDefault(srv.AccountID, "default"),
		RamMb:           int32(ramOrDefault(srv.RamMB)),
		Type:            orDefault(srv.Type, "PAPER"),
		Version:         orDefault(srv.Version, "1.20.6"),
		ModpackPlatform: srv.ModpackPlatform,
		ModpackRef:      srv.ModpackRef,
		ModpackVersion:  srv.ModpackVersion,
		Plan:            orDefault(srv.Plan, "metered"),
		Motd:            srv.Motd,
		NodeID:          orDefault(srv.NodeID, "na-1"),
		PerfPreset:      srv.PerfPreset,
		HostnameAliases: aliasesOrEmpty(srv.HostnameAliases),
	})
	if err != nil {
		if isUniqueViolationOn(err, "servers_one_free_per_account") {
			return Server{}, ErrFreeTierLimitExceeded
		}
		if isUniqueViolation(err) {
			return Server{}, ErrDuplicateID
		}
		return Server{}, err
	}
	if err := q.InsertPrimaryName(ctx, srv.ID); err != nil {
		if isUniqueViolation(err) {
			return Server{}, ErrDuplicateID // the name is held by a renamed server
		}
		return Server{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// GetServer returns the server with the given id.
func (s *Store) GetServer(ctx context.Context, id string) (Server, error) {
	r, err := s.q.GetServer(ctx, id)
	if err != nil {
		return Server{}, err
	}
	srv := toServer(r)
	ports, err := s.ListServerPorts(ctx, id)
	if err != nil {
		return Server{}, err
	}
	srv.Ports = ports
	mods, err := s.ListServerMods(ctx, id)
	if err != nil {
		return Server{}, err
	}
	srv.Mods = mods
	domains, err := s.ListServerDomains(ctx, id)
	if err != nil {
		return Server{}, err
	}
	srv.CustomDomains = verifiedDomains(domains)
	return srv, nil
}

// GetServerByHostname returns the server whose hostname matches.
func (s *Store) GetServerByHostname(ctx context.Context, host string) (Server, error) {
	r, err := s.q.GetServerByHostname(ctx, host)
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// ListServers returns all servers ordered by creation time.
func (s *Store) ListServers(ctx context.Context) ([]Server, error) {
	rows, err := s.q.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Server, len(rows))
	for i, r := range rows {
		out[i] = toServer(r)
	}
	all, err := s.ListAllServerPorts(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string][]ServerPort{}
	for _, p := range all {
		byID[p.ServerID] = append(byID[p.ServerID], p)
	}
	for i := range out {
		out[i].Ports = byID[out[i].ID]
	}
	allMods, err := s.ListAllServerMods(ctx)
	if err != nil {
		return nil, err
	}
	modsByID := map[string][]ServerMod{}
	for _, m := range allMods {
		modsByID[m.ServerID] = append(modsByID[m.ServerID], m)
	}
	for i := range out {
		out[i].Mods = modsByID[out[i].ID]
	}
	allDomains, err := s.ListAllServerDomains(ctx)
	if err != nil {
		return nil, err
	}
	domainsByID := map[string][]string{}
	for _, d := range allDomains {
		if d.State == DomainVerified {
			domainsByID[d.ServerID] = append(domainsByID[d.ServerID], d.Domain)
		}
	}
	for i := range out {
		out[i].CustomDomains = domainsByID[out[i].ID]
	}
	return out, nil
}

// CountServersByAccount returns how many servers the account owns. Used by the
// per-account server-cap admission check (ADR-0020).
func (s *Store) CountServersByAccount(ctx context.Context, accountID string) (int64, error) {
	return s.q.CountServersByAccount(ctx, accountID)
}

// AccountMaxServers returns the account's per-account server-cap override
// (ADR-0020). 0 means no override — the caller falls back to the configured
// global default (dataPlane.maxServersPerAccount).
func (s *Store) AccountMaxServers(ctx context.Context, accountID string) (int32, error) {
	return s.q.AccountMaxServers(ctx, accountID)
}

// SetAccountMaxServers sets the account's per-account server-cap override
// (ADR-0020; final review #3, 2026-08-16 — this column had a reader but no
// writer anywhere in the codebase). 0 clears the override, falling back to
// the config default. Admin-only at the API layer. Mirrors SetAccountMaxRam.
func (s *Store) SetAccountMaxServers(ctx context.Context, accountID string, n int32) error {
	return s.q.SetAccountMaxServers(ctx, sqlc.SetAccountMaxServersParams{ID: accountID, MaxServers: n})
}

// DeleteServer deletes the server with the given id and returns the number of
// rows deleted.
//
// Runs inside a transaction (task 7, migration 0068): deleting a server that
// is currently a network member changes its network's rendered composition
// exactly like DetachServer would — a backend's [servers] entry disappears
// off the proxy that used to carry it, or an empty proxy disappears off a
// node — but no RPC/store path detaches it first (DeleteServer has never
// called SetServerNetwork/DetachAllFromNetwork; there is no FK/cascade from
// servers.network_id to server_networks either). Without this, deleting an
// attached backend would leave a LIVE proxy's already-rendered velocity.toml
// still listing it, with the panel reporting "in sync" since nothing ever
// moved config_changed_at — precisely the silent lie this arc removes. Reads
// the row's NetworkID BEFORE the delete (nothing left to read after) and
// bumps that network's config_changed_at, in the same transaction, only when
// the deleted row was actually a member.
func (s *Store) DeleteServer(ctx context.Context, id string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	before, err := q.GetServer(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil // nothing to delete, nothing to touch — mirrors the old :execrows "0 rows" contract
		}
		return 0, err
	}

	n, err := q.DeleteServer(ctx, id)
	if err != nil {
		return 0, err
	}

	if before.NetworkID != "" {
		if err := q.TouchNetworkConfigChanged(ctx, before.NetworkID); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return n, nil
}

// ListNodes returns all nodes ordered by id.
func (s *Store) ListNodes(ctx context.Context) ([]Node, error) {
	rows, err := s.q.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Node, 0, len(rows))
	for _, r := range rows {
		out = append(out, Node{
			ID: r.ID, Region: r.Region, Label: r.Label, Kind: r.Kind,
			Endpoint: r.Endpoint, PublicHost: r.PublicHost, PublicIP: r.PublicIp,
			State: r.State, Provider: r.Provider, InstanceID: r.InstanceID, Role: r.Role,
			CostPerHourMicros: r.CostPerHourMicros,
			ProvisionedAt:     r.ProvisionedAt.Time, CordonedAt: r.CordonedAt.Time,
			CreatedAt:           r.CreatedAt.Time,
			FreePoolCores:       r.FreePoolCores,
			FreeExistenceFactor: int(r.FreeExistenceFactor),
		})
	}
	return out, nil
}

// GetNode returns the node with the given id.
func (s *Store) GetNode(ctx context.Context, id string) (Node, error) {
	r, err := s.q.GetNode(ctx, id)
	if err != nil {
		return Node{}, err
	}
	return Node{
		ID: r.ID, Region: r.Region, Label: r.Label, Kind: r.Kind,
		Endpoint: r.Endpoint, PublicHost: r.PublicHost, PublicIP: r.PublicIp,
		State: r.State, Provider: r.Provider, InstanceID: r.InstanceID, Role: r.Role,
		CostPerHourMicros: r.CostPerHourMicros,
		ProvisionedAt:     r.ProvisionedAt.Time, CordonedAt: r.CordonedAt.Time,
		CreatedAt:           r.CreatedAt.Time,
		FreePoolCores:       r.FreePoolCores,
		FreeExistenceFactor: int(r.FreeExistenceFactor),
	}, nil
}

// UpsertNode inserts or updates a node row. Used at deploy time to register
// public_host/public_ip from config (Task 8).
func (s *Store) UpsertNode(ctx context.Context, n Node) error {
	return s.q.UpsertNode(ctx, sqlc.UpsertNodeParams{
		ID: n.ID, Region: n.Region, Label: n.Label, Kind: n.Kind,
		Endpoint: n.Endpoint, PublicHost: n.PublicHost, PublicIp: n.PublicIP,
		State: n.State, Provider: n.Provider, InstanceID: n.InstanceID, Role: n.Role,
		CostPerHourMicros: n.CostPerHourMicros,
		ProvisionedAt:     pgtype.Timestamptz{Time: n.ProvisionedAt, Valid: !n.ProvisionedAt.IsZero()},
		CordonedAt:        pgtype.Timestamptz{Time: n.CordonedAt, Valid: !n.CordonedAt.IsZero()},
	})
}

// FleetEvent is an audit/cost record for an auto-provisioned node's lifecycle.
type FleetEvent struct {
	ID                            int64
	NodeID, Provider, Region      string
	Role, Action, Note            string
	CostPerHourMicros, CostMicros int64
	StartedAt, EndedAt, CreatedAt time.Time
}

// InsertFleetEvent records a fleet lifecycle event and returns its id.
func (s *Store) InsertFleetEvent(ctx context.Context, ev FleetEvent) (int64, error) {
	return s.q.InsertFleetEvent(ctx, sqlc.InsertFleetEventParams{
		NodeID: ev.NodeID, Provider: ev.Provider, Region: ev.Region, Role: ev.Role,
		Action: ev.Action, CostPerHourMicros: ev.CostPerHourMicros,
		StartedAt: pgtype.Timestamptz{Time: ev.StartedAt, Valid: !ev.StartedAt.IsZero()},
		Note:      ev.Note,
	})
}

// EndFleetEvent closes an open event with its end time and computed cost.
func (s *Store) EndFleetEvent(ctx context.Context, id int64, endedAt time.Time, costMicros int64) error {
	return s.q.EndFleetEvent(ctx, sqlc.EndFleetEventParams{
		ID:         id,
		EndedAt:    pgtype.Timestamptz{Time: endedAt, Valid: !endedAt.IsZero()},
		CostMicros: costMicros,
	})
}

// ListFleetEvents returns the most recent fleet events (newest first).
func (s *Store) ListFleetEvents(ctx context.Context, limit int32) ([]FleetEvent, error) {
	rows, err := s.q.ListFleetEvents(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]FleetEvent, 0, len(rows))
	for _, r := range rows {
		out = append(out, FleetEvent{
			ID: r.ID, NodeID: r.NodeID, Provider: r.Provider, Region: r.Region, Role: r.Role,
			Action: r.Action, CostPerHourMicros: r.CostPerHourMicros, CostMicros: r.CostMicros,
			StartedAt: r.StartedAt.Time, EndedAt: r.EndedAt.Time, CreatedAt: r.CreatedAt.Time,
			Note: r.Note,
		})
	}
	return out, nil
}

// SetNodeState flips a node row's state column (e.g. "active" ↔ "down").
// Used by the node-down ticker to block creates in a region when the agent
// heartbeat has timed out, and to restore it when the agent recovers.
func (s *Store) SetNodeState(ctx context.Context, id, state string) error {
	return s.q.SetNodeState(ctx, sqlc.SetNodeStateParams{ID: id, State: state})
}

// SetServerState transitions the server to state and, when state is "running",
// sets last_active_at to now(). Returns the updated server.
func (s *Store) SetServerState(ctx context.Context, id, state string) (Server, error) {
	r, err := s.q.SetServerState(ctx, sqlc.SetServerStateParams{ID: id, State: state})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerReapWarned stamps reap_warned_at = now() on the server and
// returns the updated row (free-tier public funnel spec, Task B5's warn-once
// marker; see migration 0041). Idempotent: calling it again just refreshes
// the timestamp, but api.Service.ReapUnusedFreeServers only ever calls it
// once per idle stretch (guarded by ReapWarnedAt == nil at read time).
func (s *Store) SetServerReapWarned(ctx context.Context, id string) (Server, error) {
	r, err := s.q.SetServerReapWarned(ctx, id)
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerStartRequested stamps start_requested_at = now() on a server that
// isn't running: an owner pressed Start (the paid idle reaper's clock).
func (s *Store) SetServerStartRequested(ctx context.Context, id string) error {
	return s.q.SetServerStartRequested(ctx, id)
}

// SetServerPlan updates the server's billing plan ('metered' | 'flat') and
// returns the updated server. Value validation lives at the API layer.
func (s *Store) SetServerPlan(ctx context.Context, id, plan string) (Server, error) {
	r, err := s.q.SetServerPlan(ctx, sqlc.SetServerPlanParams{ID: id, Plan: plan})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerRam updates the server's provisioned RAM (MB) and returns the
// updated server. Value validation (tier bounds etc.) lives at the API layer;
// the container picks the new value up via provision.EnsureCurrent on next
// start/restart.
func (s *Store) SetServerRam(ctx context.Context, id string, ramMb int) (Server, error) {
	r, err := s.q.SetServerRam(ctx, sqlc.SetServerRamParams{ID: id, RamMb: int32(ramMb)})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerTypeVersion updates the server's core type and Minecraft version
// and returns the updated server. Value validation lives at the API layer;
// the container picks the change up via provision.EnsureCurrent on next start.
func (s *Store) SetServerTypeVersion(ctx context.Context, id, typ, version string) (Server, error) {
	r, err := s.q.SetServerTypeVersion(ctx, sqlc.SetServerTypeVersionParams{ID: id, Type: typ, Version: version})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerAlertWebhook updates the server's Discord alert webhook URL
// ("" clears it / turns alerts off) and returns the updated server.
// URL validation lives at the API layer.
func (s *Store) SetServerAlertWebhook(ctx context.Context, id, url string) (Server, error) {
	r, err := s.q.SetServerAlertWebhook(ctx, sqlc.SetServerAlertWebhookParams{ID: id, Url: url})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerMotd updates the server's in-game description (MOTD) and returns
// the updated server. Applied to the sleeping ping responder immediately (via
// the registry cache) and to the container on next start (EnsureCurrent).
func (s *Store) SetServerMotd(ctx context.Context, id, motd string) (Server, error) {
	r, err := s.q.SetServerMotd(ctx, sqlc.SetServerMotdParams{ID: id, Motd: motd})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerSftp sets the SFTP enabled flag + argon2id password hash for a server.
func (s *Store) SetServerSftp(ctx context.Context, id string, enabled bool, passwordHash string) (Server, error) {
	r, err := s.q.SetServerSftp(ctx, sqlc.SetServerSftpParams{ID: id, Enabled: enabled, PasswordHash: passwordHash})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetPublicStatus writes the public-status opt-in flags and slug. slug=="" stores
// SQL NULL (via NULLIF), keeping the UNIQUE constraint happy for unset servers.
func (s *Store) SetPublicStatus(ctx context.Context, id string, enabled, showAddress bool, slug string) (Server, error) {
	r, err := s.q.SetPublicStatus(ctx, sqlc.SetPublicStatusParams{
		ID: id, Enabled: enabled, ShowAddress: showAddress, Slug: slug,
	})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetWakeOnJoin sets whether a player join may wake this server from sleep.
// false = manual start only (panel/API); gates ONLY the edge join path.
func (s *Store) SetWakeOnJoin(ctx context.Context, id string, enabled bool) (Server, error) {
	r, err := s.q.SetWakeOnJoin(ctx, sqlc.SetWakeOnJoinParams{ID: id, Enabled: enabled})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetBedrockCrossplay flips the Geyser+Floodgate bundle for a server. This flag
// is the only source of truth: provision.BuildEnv derives the PLUGINS env from
// it, so "the panel says enabled" and "the jars are installed" cannot diverge.
func (s *Store) SetBedrockCrossplay(ctx context.Context, id string, enabled bool) (Server, error) {
	r, err := s.q.SetBedrockCrossplay(ctx, sqlc.SetBedrockCrossplayParams{ID: id, Enabled: enabled})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// RequestBuildUpdate marks that the owner asked for a server-jar update now.
// The marker is time-boxed (provision.buildUpdateWindow), not cleared: it must
// expire on its own so a failed install boot cannot leave later player wakes
// stuck on the networked path.
func (s *Store) RequestBuildUpdate(ctx context.Context, id string) (Server, error) {
	r, err := s.q.RequestBuildUpdate(ctx, id)
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// ClearBuildUpdate undoes a marker RequestBuildUpdate opened, for when the
// caller learns — after opening it — that no boot is actually going to
// happen (e.g. the router call right after it was refused by a transient
// admission gate: over-quota, node capacity, spend-cap). Leaving the marker
// set in that case would let a LATER, unrelated start consume the still-open
// window (review finding on Task 4, wake-offline-jar-boot).
func (s *Store) ClearBuildUpdate(ctx context.Context, id string) (Server, error) {
	r, err := s.q.ClearBuildUpdate(ctx, id)
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// GetServerByPublicSlug returns the server owning the given public slug. Returns
// pgx.ErrNoRows when no server has that slug.
func (s *Store) GetServerByPublicSlug(ctx context.Context, slug string) (Server, error) {
	r, err := s.q.GetServerByPublicSlug(ctx, pgtype.Text{String: slug, Valid: slug != ""})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerProperties writes the editable server.properties map and the
// per-server idle timeout. The properties are validated by the caller
// (internal/api via serverprops.Validate) before reaching here.
func (s *Store) SetServerProperties(ctx context.Context, id string, props map[string]string, idleTimeoutMinutes int) (Server, error) {
	if props == nil {
		props = map[string]string{}
	}
	raw, err := json.Marshal(props)
	if err != nil {
		return Server{}, err
	}
	r, err := s.q.SetServerProperties(ctx, sqlc.SetServerPropertiesParams{
		ID:                 id,
		Properties:         raw,
		IdleTimeoutMinutes: int32(idleTimeoutMinutes),
	})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// PatchServerProperties changes only the property keys it names, in one
// UPDATE: every key in set is written with its value, every key in clear is
// removed, and every other key keeps the value the row holds when the UPDATE
// runs. idleTimeoutMinutes nil keeps the stored timeout; a value (0 = the
// node's global default) is written. The values are validated by the caller
// (internal/api via serverprops).
//
// This, not SetServerProperties, is how the API writes properties (2026-09-23
// review of B08, I1). A whole-map write carries every key the caller read
// earlier, so a key another writer changed in between went back to the old
// value. SetWhitelistEnforced and SetActiveWorld wrote that way with no lock at
// all; SetServerProperties narrowed the window only by holding the lifecycle
// lock, which a boot holds for up to minutes. Here the other keys are never in
// the statement, and Postgres applies concurrent UPDATEs of the row one after
// the other, each to the version the previous one left.
func (s *Store) PatchServerProperties(ctx context.Context, id string, set map[string]string, clear []string, idleTimeoutMinutes *int) (Server, error) {
	// nil would reach Postgres as NULL, and NULL - or || NULL nulls the
	// whole column; "nothing to set/clear" is the empty object/array.
	if set == nil {
		set = map[string]string{}
	}
	if clear == nil {
		clear = []string{}
	}
	raw, err := json.Marshal(set)
	if err != nil {
		return Server{}, err
	}
	var idle pgtype.Int4
	if idleTimeoutMinutes != nil {
		idle = pgtype.Int4{Int32: int32(*idleTimeoutMinutes), Valid: true}
	}
	r, err := s.q.PatchServerProperties(ctx, sqlc.PatchServerPropertiesParams{
		ID:                 id,
		ClearKeys:          clear,
		SetProps:           raw,
		IdleTimeoutMinutes: idle,
	})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetQuotaExceeded sets the server's disk-quota flag. Set by the quota sweep
// when the server's data dir exceeds the cap (true) or shrinks back under it
// (false). The flag gates start/bake; see ADR-0020.
func (s *Store) SetQuotaExceeded(ctx context.Context, id string, exceeded bool) error {
	return s.q.SetQuotaExceeded(ctx, sqlc.SetQuotaExceededParams{ID: id, QuotaExceeded: exceeded})
}

// SetServerDiskQuota writes the per-server disk-quota override (MB; 0 = use the
// per-tier/global default) and returns the updated server. Admin-only at the API
// layer; the cache mirrors it so the next quota sweep resolves the new cap.
func (s *Store) SetServerDiskQuota(ctx context.Context, id string, mb int64) (Server, error) {
	r, err := s.q.SetServerDiskQuota(ctx, sqlc.SetServerDiskQuotaParams{ID: id, DiskQuotaMb: mb})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerDiskUsage records the last du measurement (MB) for the panel's disk
// display. Written by the quota sweep; does not bump updated_at.
func (s *Store) SetServerDiskUsage(ctx context.Context, id string, mb int64) error {
	return s.q.SetServerDiskUsage(ctx, sqlc.SetServerDiskUsageParams{ID: id, DiskUsageMb: pgtype.Int8{Int64: mb, Valid: true}})
}

// SetServerAddr updates the server's addr and returns the updated server.
func (s *Store) SetServerAddr(ctx context.Context, id, addr string) (Server, error) {
	r, err := s.q.SetServerAddr(ctx, sqlc.SetServerAddrParams{ID: id, Addr: addr})
	if err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

// SetServerNode reassigns a server to a different node (drain / rehome).
func (s *Store) SetServerNode(ctx context.Context, serverID, nodeID string) error {
	return s.q.SetServerNode(ctx, sqlc.SetServerNodeParams{ID: serverID, NodeID: nodeID})
}

// ListServersByNode returns all servers currently assigned to a node.
func (s *Store) ListServersByNode(ctx context.Context, nodeID string) ([]Server, error) {
	rows, err := s.q.ListServersByNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	out := make([]Server, 0, len(rows))
	for _, r := range rows {
		out = append(out, toServer(r))
	}
	return out, nil
}

// UpdateServerHostname rewrites a server's primary hostname and alias list.
// Used by the region-less-hostname backfill/reconciler (ReconcileDNS).
//
// A network member's Velocity [servers] key is its hostname's FIRST LABEL
// (clustersvc/controlserver.go's networkMemberName), not its immutable
// server id — so ReconcileDNS rewriting a legacy hostname to the region-less
// primary form on an attached backend silently changes what its network's
// proxy would render next, even though network_id itself never moves. Runs
// in a transaction (task 7, migration 0068) so a networked row's
// config_changed_at bumps atomically with the rename: NetworkID doesn't
// change here, so the row UpdateServerHostname's own RETURNING already gives
// back is enough — no extra read needed.
func (s *Store) UpdateServerHostname(ctx context.Context, id, hostname string, aliases []string) (Server, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Server{}, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)

	r, err := q.UpdateServerHostname(ctx, sqlc.UpdateServerHostnameParams{ID: id, Hostname: hostname, HostnameAliases: aliasesOrEmpty(aliases)})
	if err != nil {
		return Server{}, err
	}
	if r.NetworkID != "" {
		if err := q.TouchNetworkConfigChanged(ctx, r.NetworkID); err != nil {
			return Server{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Server{}, err
	}
	return toServer(r), nil
}

func stateOrDefault(s string) string {
	if s == "" {
		return "hibernated"
	}
	return s
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func ramOrDefault(mb int) int {
	if mb <= 0 {
		return 4096
	}
	return mb
}

// aliasesOrEmpty guards against a nil slice reaching the TEXT[] NOT NULL
// hostname_aliases column; pgx would otherwise send SQL NULL for a nil Go
// slice, violating the NOT NULL constraint.
func aliasesOrEmpty(aliases []string) []string {
	if aliases == nil {
		return []string{}
	}
	return aliases
}

// nullTimePtr converts a nullable timestamp column to *time.Time.
func nullTimePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

// ListServerMods returns the managed mods/plugins for a server.
func (s *Store) ListServerMods(ctx context.Context, serverID string) ([]ServerMod, error) {
	rows, err := s.q.ListServerMods(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]ServerMod, len(rows))
	for i, r := range rows {
		out[i] = ServerMod{
			ServerID: r.ServerID, Source: r.Source, ProjectID: r.ProjectID,
			Name: r.Name, VersionSpec: r.VersionSpec, VersionLabel: r.VersionLabel,
			InstallState: r.InstallState, CheckedAt: nullTimePtr(r.CheckedAt),
		}
	}
	return out, nil
}

// ListAllServerMods returns every managed mod across all servers (batch hydration).
func (s *Store) ListAllServerMods(ctx context.Context) ([]ServerMod, error) {
	rows, err := s.q.ListAllServerMods(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ServerMod, len(rows))
	for i, r := range rows {
		out[i] = ServerMod{
			ServerID: r.ServerID, Source: r.Source, ProjectID: r.ProjectID,
			Name: r.Name, VersionSpec: r.VersionSpec, VersionLabel: r.VersionLabel,
			InstallState: r.InstallState, CheckedAt: nullTimePtr(r.CheckedAt),
		}
	}
	return out, nil
}

// UpsertServerMod adds or updates one managed mod entry.
func (s *Store) UpsertServerMod(ctx context.Context, m ServerMod) error {
	return s.q.UpsertServerMod(ctx, sqlc.UpsertServerModParams{
		ServerID: m.ServerID, Source: m.Source, ProjectID: m.ProjectID,
		Name: m.Name, VersionSpec: m.VersionSpec, VersionLabel: m.VersionLabel,
	})
}

// SetServerModInstallState records the latest compatibility verdict for one
// mod row and ALWAYS stamps checked_at server-side (review round 3): the
// column means "when we last checked", not "when the verdict last changed"
// — a row re-confirmed hourly for a month that never actually flips must
// not tell a customer it was checked a month ago.
//
// Returns the row's PRE-IMAGE install_state (prevState) and found=true,
// read and written atomically via a FOR UPDATE CTE in query.sql, so the
// caller (internal/modcheck) computes "changed" from the database's own
// true prior value rather than a snapshot that may be stale under a
// concurrent writer — the row lock also serializes two overlapping writers
// targeting the same row, so only the one that actually flips the value
// sees a true "changed" (review round 1, I1). found=false (prevState=="",
// err==nil) when the mod row no longer exists (deleted concurrently); the
// caller treats that as "gone, skip", not an error.
func (s *Store) SetServerModInstallState(ctx context.Context, serverID, source, projectID, state string) (prevState string, found bool, err error) {
	prev, err := s.q.SetServerModInstallState(ctx, sqlc.SetServerModInstallStateParams{
		ServerID: serverID, Source: source, ProjectID: projectID, InstallState: state,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	return prev, true, nil
}

// SetServerModInstallStateForSpec is SetServerModInstallState conditioned on
// the row still carrying versionSpec — the pin the verdict was earned for.
// found=false when the row is gone OR was re-pinned since: either way the
// verdict describes a row that no longer exists, and the caller skips it.
func (s *Store) SetServerModInstallStateForSpec(ctx context.Context, serverID, source, projectID, versionSpec, state string) (prevState string, found bool, err error) {
	prev, err := s.q.SetServerModInstallStateForSpec(ctx, sqlc.SetServerModInstallStateForSpecParams{
		ServerID: serverID, Source: source, ProjectID: projectID, InstallState: state, VersionSpec: versionSpec,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	return prev, true, nil
}

// InvalidateServerModVerdicts clears every verdict on a server. The verdict is
// version-specific, so changing the server's Minecraft version makes all of
// them stale at once; the revalidator re-earns them.
func (s *Store) InvalidateServerModVerdicts(ctx context.Context, serverID string) (int64, error) {
	return s.q.InvalidateServerModVerdicts(ctx, serverID)
}

// ListServerModsForCheck returns up to limit catalog rows, least recently
// checked first (never-checked first of all).
func (s *Store) ListServerModsForCheck(ctx context.Context, limit int32) ([]ServerMod, error) {
	rows, err := s.q.ListServerModsForCheck(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]ServerMod, len(rows))
	for i, r := range rows {
		out[i] = ServerMod{
			ServerID: r.ServerID, Source: r.Source, ProjectID: r.ProjectID,
			Name: r.Name, VersionSpec: r.VersionSpec, VersionLabel: r.VersionLabel,
			InstallState: r.InstallState, CheckedAt: nullTimePtr(r.CheckedAt),
		}
	}
	return out, nil
}

// DeleteServerMod removes one managed mod entry; returns rows deleted.
func (s *Store) DeleteServerMod(ctx context.Context, serverID, source, projectID string) (int64, error) {
	return s.q.DeleteServerMod(ctx, sqlc.DeleteServerModParams{ServerID: serverID, Source: source, ProjectID: projectID})
}

// PopularModProjects returns catalog project ids installed on at least
// minServers distinct servers. An empty result is the normal state on a small
// fleet, not an error.
func (s *Store) PopularModProjects(ctx context.Context, minServers int64) ([]string, error) {
	return s.q.PopularModProjects(ctx, minServers)
}

// ListServerPorts returns the extra ports for one server, ordered by slot.
func (s *Store) ListServerPorts(ctx context.Context, serverID string) ([]ServerPort, error) {
	rows, err := s.q.ListServerPorts(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]ServerPort, len(rows))
	for i, r := range rows {
		out[i] = ServerPort{ServerID: r.ServerID, Slot: int(r.Slot), Proto: r.Proto, ContainerPort: int(r.ContainerPort), Label: r.Label}
	}
	return out, nil
}

// ListAllServerPorts returns every extra port across all servers (for batch
// hydration of list endpoints).
func (s *Store) ListAllServerPorts(ctx context.Context) ([]ServerPort, error) {
	rows, err := s.q.ListAllServerPorts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ServerPort, len(rows))
	for i, r := range rows {
		out[i] = ServerPort{ServerID: r.ServerID, Slot: int(r.Slot), Proto: r.Proto, ContainerPort: int(r.ContainerPort), Label: r.Label}
	}
	return out, nil
}

// AddServerPort inserts one extra port. Caller assigns the slot.
func (s *Store) AddServerPort(ctx context.Context, p ServerPort) error {
	return s.q.AddServerPort(ctx, sqlc.AddServerPortParams{
		ServerID: p.ServerID, Slot: int32(p.Slot), Proto: p.Proto,
		ContainerPort: int32(p.ContainerPort), Label: p.Label,
	})
}

// DeleteServerPort removes the port at slot; returns rows deleted.
func (s *Store) DeleteServerPort(ctx context.Context, serverID string, slot int) (int64, error) {
	return s.q.DeleteServerPort(ctx, sqlc.DeleteServerPortParams{ServerID: serverID, Slot: int32(slot)})
}

// CountServerPorts returns how many extra ports a server has.
func (s *Store) CountServerPorts(ctx context.Context, serverID string) (int64, error) {
	return s.q.CountServerPorts(ctx, serverID)
}

// SetServerInstallError records (or clears, with "") the last install failure.
// A non-empty message also lands in the forensic event log (best-effort).
func (s *Store) SetServerInstallError(ctx context.Context, id, msg string) error {
	if err := s.q.SetServerInstallError(ctx, sqlc.SetServerInstallErrorParams{ID: id, InstallError: msg}); err != nil {
		return err
	}
	s.recordErrorEvent(ctx, id, "error.install", msg)
	return nil
}

// SetServerStartError records (or clears, with "") the last start-failure tail.
// A non-empty message also lands in the forensic event log (best-effort).
func (s *Store) SetServerStartError(ctx context.Context, id, msg string) error {
	if err := s.q.SetServerStartError(ctx, sqlc.SetServerStartErrorParams{ID: id, StartError: msg}); err != nil {
		return err
	}
	s.recordErrorEvent(ctx, id, "error.start", msg)
	return nil
}

// MarkServerNodeMoved stamps node_moved_at = now() on a server the
// rebalancer just relocated to a new node. The rebalancer's cooldown check
// reads this back so a server that just moved isn't picked as a candidate
// again right away (node-rebalance design).
func (s *Store) MarkServerNodeMoved(ctx context.Context, serverID string) error {
	return s.q.MarkServerNodeMoved(ctx, serverID)
}

// MarkServerRegionChanged stamps region_changed_at (ADR-0079). Separate from
// MarkServerNodeMoved on purpose — see migration 0077.
func (s *Store) MarkServerRegionChanged(ctx context.Context, serverID string) error {
	return s.q.MarkServerRegionChanged(ctx, serverID)
}

// recordErrorEvent is the best-effort forensic hook shared by the two error
// setters. Empty msg = clearing → no event.
func (s *Store) recordErrorEvent(ctx context.Context, serverID, kind, msg string) {
	if msg == "" {
		return
	}
	if len(msg) > 512 {
		msg = msg[:512]
	}
	account := ""
	if srv, err := s.GetServer(ctx, serverID); err == nil {
		account = srv.AccountID
	}
	if err := s.RecordServerEvent(ctx, ServerEvent{ServerID: serverID, AccountID: account, Kind: kind, Detail: msg}); err != nil {
		log.Printf("forensic event %s/%s: %v", serverID, kind, err)
	}
}

// ServerDatabase is the domain model for a managed external database attached to a server.
type ServerDatabase struct {
	ServerID   string
	DBName     string
	DBUser     string
	DBPassword string
	Host       string
	Port       int
	CreatedAt  time.Time
}

// toServerDatabase converts a sqlc.ServerDatabase row to the domain ServerDatabase model.
func toServerDatabase(r sqlc.ServerDatabase) ServerDatabase {
	return ServerDatabase{
		ServerID:   r.ServerID,
		DBName:     r.DbName,
		DBUser:     r.DbUser,
		DBPassword: r.DbPassword,
		Host:       r.Host,
		Port:       int(r.Port),
		CreatedAt:  r.CreatedAt.Time,
	}
}

// CreateServerDatabase inserts a new database record for the server and returns it.
func (s *Store) CreateServerDatabase(ctx context.Context, db ServerDatabase) (ServerDatabase, error) {
	r, err := s.q.CreateServerDatabase(ctx, sqlc.CreateServerDatabaseParams{
		ServerID:   db.ServerID,
		DbName:     db.DBName,
		DbUser:     db.DBUser,
		DbPassword: db.DBPassword,
		Host:       db.Host,
		Port:       int32(db.Port),
	})
	if err != nil {
		return ServerDatabase{}, err
	}
	return toServerDatabase(r), nil
}

// GetServerDatabase returns the database record for the given server.
// Returns pgx.ErrNoRows when no database is attached to the server.
func (s *Store) GetServerDatabase(ctx context.Context, serverID string) (ServerDatabase, error) {
	r, err := s.q.GetServerDatabase(ctx, serverID)
	if err != nil {
		return ServerDatabase{}, err
	}
	return toServerDatabase(r), nil
}

// DeleteServerDatabase removes the database record for the given server.
func (s *Store) DeleteServerDatabase(ctx context.Context, serverID string) error {
	return s.q.DeleteServerDatabase(ctx, serverID)
}

// SetServerDatabasePassword updates the stored password for the server's database
// and returns the updated record.
func (s *Store) SetServerDatabasePassword(ctx context.Context, serverID, password string) (ServerDatabase, error) {
	r, err := s.q.SetServerDatabasePassword(ctx, sqlc.SetServerDatabasePasswordParams{
		ServerID:   serverID,
		DbPassword: password,
	})
	if err != nil {
		return ServerDatabase{}, err
	}
	return toServerDatabase(r), nil
}

// Schedule is the domain model for a scheduled server action.
type Schedule struct {
	ID         string
	ServerID   string
	Kind       string
	CronExpr   string
	Command    string
	Enabled    bool
	NextRunAt  time.Time
	LastRunAt  *time.Time
	LastStatus string
	LastError  string
	CreatedAt  time.Time
}

// toSchedule converts a sqlc.ServerSchedule row to the domain Schedule model.
func toSchedule(r sqlc.ServerSchedule) Schedule {
	out := Schedule{
		ID:         r.ID,
		ServerID:   r.ServerID,
		Kind:       r.Kind,
		CronExpr:   r.CronExpr,
		Command:    r.Command,
		Enabled:    r.Enabled,
		NextRunAt:  r.NextRunAt.Time,
		LastStatus: r.LastStatus,
		LastError:  r.LastError,
		CreatedAt:  r.CreatedAt.Time,
	}
	if r.LastRunAt.Valid {
		t := r.LastRunAt.Time
		out.LastRunAt = &t
	}
	return out
}

// CreateSchedule inserts a new schedule record and returns it.
func (s *Store) CreateSchedule(ctx context.Context, sch Schedule) (Schedule, error) {
	r, err := s.q.CreateSchedule(ctx, sqlc.CreateScheduleParams{
		ID:        sch.ID,
		ServerID:  sch.ServerID,
		Kind:      sch.Kind,
		CronExpr:  sch.CronExpr,
		Command:   sch.Command,
		Enabled:   sch.Enabled,
		NextRunAt: pgtype.Timestamptz{Time: sch.NextRunAt, Valid: true},
	})
	if err != nil {
		return Schedule{}, err
	}
	return toSchedule(r), nil
}

// ListSchedulesByServer returns all schedules for a server, ordered by creation time.
func (s *Store) ListSchedulesByServer(ctx context.Context, serverID string) ([]Schedule, error) {
	rows, err := s.q.ListSchedulesByServer(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]Schedule, len(rows))
	for i, r := range rows {
		out[i] = toSchedule(r)
	}
	return out, nil
}

// GetSchedule returns the schedule with the given id.
func (s *Store) GetSchedule(ctx context.Context, id string) (Schedule, error) {
	r, err := s.q.GetSchedule(ctx, id)
	if err != nil {
		return Schedule{}, err
	}
	return toSchedule(r), nil
}

// DeleteSchedule deletes the schedule with the given id.
func (s *Store) DeleteSchedule(ctx context.Context, id string) error {
	return s.q.DeleteSchedule(ctx, id)
}

// SetScheduleEnabled updates the enabled flag and next_run_at of a schedule.
func (s *Store) SetScheduleEnabled(ctx context.Context, id string, enabled bool, nextRunAt time.Time) (Schedule, error) {
	r, err := s.q.SetScheduleEnabled(ctx, sqlc.SetScheduleEnabledParams{
		ID:        id,
		Enabled:   enabled,
		NextRunAt: pgtype.Timestamptz{Time: nextRunAt, Valid: true},
	})
	if err != nil {
		return Schedule{}, err
	}
	return toSchedule(r), nil
}

// ListDueSchedules returns all enabled schedules whose next_run_at <= now.
func (s *Store) ListDueSchedules(ctx context.Context, now time.Time) ([]Schedule, error) {
	rows, err := s.q.ListDueSchedules(ctx, pgtype.Timestamptz{Time: now, Valid: true})
	if err != nil {
		return nil, err
	}
	out := make([]Schedule, len(rows))
	for i, r := range rows {
		out[i] = toSchedule(r)
	}
	return out, nil
}

// RecordScheduleRun sets last_run_at, last_status, last_error, and next_run_at after a run.
func (s *Store) RecordScheduleRun(ctx context.Context, id string, lastRunAt time.Time, status, errMsg string, nextRunAt time.Time) error {
	return s.q.RecordScheduleRun(ctx, sqlc.RecordScheduleRunParams{
		ID:         id,
		LastRunAt:  pgtype.Timestamptz{Time: lastRunAt, Valid: true},
		LastStatus: status,
		LastError:  errMsg,
		NextRunAt:  pgtype.Timestamptz{Time: nextRunAt, Valid: true},
	})
}

// IssueJoinToken records a single-use node-bootstrap token (stored hashed).
func (s *Store) IssueJoinToken(ctx context.Context, tokenHash, nodeID string, expiresAt time.Time) error {
	return s.q.IssueJoinToken(ctx, sqlc.IssueJoinTokenParams{
		TokenHash: tokenHash,
		NodeID:    nodeID,
		ExpiresAt: pgtype.Timestamptz{Time: expiresAt, Valid: true},
	})
}

// ConsumeJoinToken atomically marks the token used and returns its node id.
// ok=false (nil error) means no live, unused token matched (unknown/used/expired).
func (s *Store) ConsumeJoinToken(ctx context.Context, tokenHash string) (string, bool, error) {
	nodeID, err := s.q.ConsumeJoinToken(ctx, tokenHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return nodeID, true, nil
}
