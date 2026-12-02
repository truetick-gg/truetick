package cluster

import (
	"log"
	"strings"
	"sync/atomic"
	"time"

	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/store"
)

// skipFatalMods gates whether a spec drops install-fatal mod entries. Package
// state rather than a parameter because SpecFromStore is called from a dozen
// places on the control node and none of them has a reason to disagree; the
// control node sets it once at startup from cfg.ModSkipEnabled.
var skipFatalMods atomic.Bool

// SetSkipFatalMods is called once by the control node at startup.
func SetSkipFatalMods(on bool) { skipFatalMods.Store(on) }

// SkipFatalModsEnabled reports the current switch state. Exported so that
// cmd/controlplane's mod-verdict alert copy can read the SAME flag this file
// filters by, rather than keeping an independent copy that could drift out of
// sync with what actually happens to the container env.
func SkipFatalModsEnabled() bool { return skipFatalMods.Load() }

// logDroppedMods is the only instrument for a switched-on drop (review round
// 1, I1): the mod-verdict alert fires when a verdict is EARNED, which can be
// weeks before a boot, can be suppressed as a fatal->fatal repeat, or can be
// abandoned entirely by modcheck's blast-radius gate — none of that tells
// anyone what a given boot actually left out. One line, only when something
// was actually dropped (the overwhelming common case is nothing): server id,
// count, and project ids. No account/customer PII.
func logDroppedMods(serverID string, dropped []store.ServerMod) {
	if len(dropped) == 0 {
		return
	}
	ids := make([]string, len(dropped))
	for i, m := range dropped {
		ids[i] = m.ProjectID
	}
	log.Printf("mod-skip %s: dropped %d install-fatal entry(s) from the pushed spec: %s", serverID, len(dropped), strings.Join(ids, ","))
}

// SpecFromStore converts a store.Server to *clusterv1.ServerSpec.
// Desired-spec fields plus Addr are mapped. Addr is a runtime field (not stored
// in the central DB's desired state), but it must be carried in the spec so that
// a DB-less agent can survive a restart: on reconnect the agent rehydrates its
// in-memory store from WatchServers PUT events, and without Addr the per-server
// readiness probe targets an empty string — causing wake-readiness timeouts (F1).
// State and CreatedAt remain runtime-only and are not included.
func SpecFromStore(s store.Server) *clusterv1.ServerSpec {
	ports := make([]*clusterv1.PortSpec, len(s.Ports))
	for i, p := range s.Ports {
		ports[i] = &clusterv1.PortSpec{Slot: int32(p.Slot), Proto: p.Proto, ContainerPort: int32(p.ContainerPort), Label: p.Label}
	}
	// The agent never learns the verdict — ModSpec carries no such field, on
	// purpose. An agent on an older image would ignore a new field and feed
	// the bad entry to itzg anyway, and agent CD has silently skipped
	// releases before (eu-3 by two). So control decides, and agents of any
	// vintage obey.
	specMods := s.Mods
	if skipFatalMods.Load() {
		var dropped []store.ServerMod
		specMods, dropped = store.InstallableMods(s.Mods)
		logDroppedMods(s.ID, dropped)
	}
	mods := make([]*clusterv1.ModSpec, len(specMods))
	for i, m := range specMods {
		mods[i] = &clusterv1.ModSpec{Source: m.Source, ProjectId: m.ProjectID, Name: m.Name, VersionSpec: m.VersionSpec}
	}
	members := make([]*clusterv1.NetworkMember, len(s.NetworkMembers))
	for i, m := range s.NetworkMembers {
		members[i] = &clusterv1.NetworkMember{Name: m.Name, Port: int32(m.Port)}
	}
	return &clusterv1.ServerSpec{
		Id:                         s.ID,
		Hostname:                   s.Hostname,
		HostnameAliases:            store.AliasesWithDomains(s),
		Container:                  s.Container,
		AccountId:                  s.AccountID,
		RamMb:                      int32(s.RamMB),
		Type:                       s.Type,
		Version:                    s.Version,
		ModpackPlatform:            s.ModpackPlatform,
		ModpackRef:                 s.ModpackRef,
		ModpackVersion:             s.ModpackVersion,
		Plan:                       s.Plan,
		Motd:                       s.Motd,
		Properties:                 s.Properties,
		IdleTimeoutMinutes:         int32(s.IdleTimeoutMinutes),
		Addr:                       s.Addr,
		NodeId:                     s.NodeID,
		Ports:                      ports,
		Mods:                       mods,
		SftpEnabled:                s.SftpEnabled,
		SftpPasswordHash:           s.SftpPasswordHash,
		PerfPreset:                 s.PerfPreset,
		WakeOnJoinDisabled:         !s.WakeOnJoin,
		BakedAtUnix:                unixOrZero(s.BakedAt),
		BuildUpdateRequestedAtUnix: unixOrZero(s.BuildUpdateRequestedAt),
		NetworkId:                  s.NetworkID,
		PublicJoinDisabled:         s.PublicJoinDisabled,
		NetworkPort:                int32(s.NetworkPort),
		NetworkProxyId:             s.ProxyServerID,
		BedrockCrossplay:           s.BedrockCrossplay,
		ExternalBackendPort:        int32(s.ExternalBackendPort),
		NetworkMembers:             members,
		NetworkAuthMode:            s.NetworkAuthMode,
		NetworkMembersComplete:     s.NetworkMembersComplete,
	}
}

// unixOrZero flattens *time.Time to Unix seconds (0 = unset) for the wire.
// Carried in the spec because the agent is DB-less: without it every spec PUT
// reset the agent's Baked flag to false and the bake loop re-baked every
// hibernated server (2026-07-12 EU bake-churn incident).
func unixOrZero(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.Unix()
}

// StoreFromSpec converts a *clusterv1.ServerSpec back to a store.Server.
// This is the inverse of SpecFromStore. Addr is restored from the spec so that
// a DB-less agent that rehydrates from WatchServers PUT events has a valid addr
// for readiness probing, serverstats, proxy backend routing, and port-allocation
// (UsedPorts). State and CreatedAt are not part of the spec and remain at their
// zero values; the caller sets them separately (e.g. applyWatchEvent applies the
// ev.State field after calling StoreFromSpec).
func StoreFromSpec(spec *clusterv1.ServerSpec) store.Server {
	if spec == nil {
		return store.Server{}
	}
	ports := make([]store.ServerPort, len(spec.Ports))
	for i, p := range spec.Ports {
		ports[i] = store.ServerPort{ServerID: spec.Id, Slot: int(p.Slot), Proto: p.Proto, ContainerPort: int(p.ContainerPort), Label: p.Label}
	}
	mods := make([]store.ServerMod, len(spec.Mods))
	for i, m := range spec.Mods {
		mods[i] = store.ServerMod{ServerID: spec.Id, Source: m.Source, ProjectID: m.ProjectId, Name: m.Name, VersionSpec: m.VersionSpec}
	}
	members := make([]store.NetworkMember, len(spec.NetworkMembers))
	for i, m := range spec.NetworkMembers {
		members[i] = store.NetworkMember{Name: m.Name, Port: int(m.Port)}
	}
	return store.Server{
		ID:                     spec.Id,
		Hostname:               spec.Hostname,
		HostnameAliases:        spec.HostnameAliases,
		Container:              spec.Container,
		AccountID:              spec.AccountId,
		RamMB:                  int(spec.RamMb),
		Type:                   spec.Type,
		Version:                spec.Version,
		ModpackPlatform:        spec.ModpackPlatform,
		ModpackRef:             spec.ModpackRef,
		ModpackVersion:         spec.ModpackVersion,
		Plan:                   spec.Plan,
		Motd:                   spec.Motd,
		Properties:             spec.Properties,
		IdleTimeoutMinutes:     int(spec.IdleTimeoutMinutes),
		Addr:                   spec.Addr,
		NodeID:                 spec.NodeId,
		Ports:                  ports,
		Mods:                   mods,
		SftpEnabled:            spec.SftpEnabled,
		SftpPasswordHash:       spec.SftpPasswordHash,
		PerfPreset:             spec.PerfPreset,
		WakeOnJoin:             !spec.WakeOnJoinDisabled,
		BakedAt:                timeOrNil(spec.BakedAtUnix),
		BuildUpdateRequestedAt: timeOrNil(spec.BuildUpdateRequestedAtUnix),
		NetworkID:              spec.NetworkId,
		PublicJoinDisabled:     spec.PublicJoinDisabled,
		NetworkPort:            int(spec.NetworkPort),
		ProxyServerID:          spec.NetworkProxyId,
		BedrockCrossplay:       spec.BedrockCrossplay,
		ExternalBackendPort:    int(spec.ExternalBackendPort),
		NetworkMembers:         members,
		NetworkAuthMode:        spec.NetworkAuthMode,
		NetworkMembersComplete: spec.NetworkMembersComplete,
	}
}

// timeOrNil is the wire inverse of unixOrZero (0 → nil: unset, or a spec from
// an older control that predates the field — today's behavior).
func timeOrNil(unix int64) *time.Time {
	if unix == 0 {
		return nil
	}
	t := time.Unix(unix, 0).UTC()
	return &t
}
