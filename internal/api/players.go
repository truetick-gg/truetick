package api

import (
	"context"
	"errors"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/players"
	"mchost/internal/store"
)

// Player-list file names inside the server data directory.
const (
	whitelistFile = "whitelist.json"
	opsFile       = "ops.json"
	bansFile      = "banned-players.json"
	ipBansFile    = "banned-ips.json"
)

// readJSONFile reads a player-list JSON file from the server data directory via
// the cluster router. A missing file (os.ErrNotExist or gRPC NotFound) is
// treated as an empty list and returns (nil, nil). Other errors are propagated.
func (s *Service) readJSONFile(ctx context.Context, serverID, name string) ([]byte, error) {
	b, _, err := s.router.ReadFile(ctx, serverID, name)
	if err == nil {
		return b, nil
	}
	if errors.Is(err, os.ErrNotExist) || status.Code(err) == codes.NotFound {
		return nil, nil
	}
	return nil, err
}

// GetServerPlayers reads the four player-list JSON files plus the live RCON
// player list (only when the server is running) and returns them as PlayerLists.
func (s *Service) GetServerPlayers(ctx context.Context, r *pb.GetServerPlayersRequest) (*pb.PlayerLists, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}
	return s.loadPlayerLists(ctx, srv)
}

// loadPlayerLists is the shared read helper used by GetServerPlayers and all
// mutation handlers (Tasks 5–7). It reads whitelist/ops/bans/ip-bans from disk
// and, if the server is running, fetches the live player list via RCON.
func (s *Service) loadPlayerLists(ctx context.Context, srv store.Server) (*pb.PlayerLists, error) {
	// --- read whitelist ---
	wlRaw, err := s.readJSONFile(ctx, srv.ID, whitelistFile)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read whitelist: %v", err)
	}
	wlEntries, err := players.ParseWhitelist(wlRaw)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "parse whitelist: %v", err)
	}

	// --- read ops ---
	opsRaw, err := s.readJSONFile(ctx, srv.ID, opsFile)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read ops: %v", err)
	}
	opsEntries, err := players.ParseOps(opsRaw)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "parse ops: %v", err)
	}

	// --- read bans ---
	bansRaw, err := s.readJSONFile(ctx, srv.ID, bansFile)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read bans: %v", err)
	}
	banEntries, err := players.ParseBans(bansRaw)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "parse bans: %v", err)
	}

	// --- read ip-bans ---
	ipBansRaw, err := s.readJSONFile(ctx, srv.ID, ipBansFile)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read ip-bans: %v", err)
	}
	ipBanEntries, err := players.ParseIpBans(ipBansRaw)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "parse ip-bans: %v", err)
	}

	running := srv.State == "running"

	// --- online players (RCON, only when running) ---
	// One `list` response carries two separate facts: the names the server chose to
	// send, and the count it claims. They can disagree — a server may truncate its own
	// name list (ADR-0048) — so the count is read from the response rather than
	// derived from len(online), and stays unknown when there is no response at all.
	var online []string
	var onlineCount int
	var onlineCountKnown bool
	if running {
		// A Bukkit-family core (PAPER, PURPUR) is asked `minecraft:list` first:
		// the game's own answer, past any plugin that restyles /list or leaves
		// a vanished player out (maple's list plugin gave this tab no names
		// and no count; measured on prod 2026-09-25) — the same order the
		// metrics collector uses (serverstats.execVanilla). The plain form is
		// the fallback there and the only form elsewhere: Vanilla, Fabric,
		// Forge and NeoForge have no namespaced command names.
		cmds := []string{"list"}
		if srv.Type == "PAPER" || srv.Type == "PURPUR" {
			cmds = []string{"minecraft:list", "list"}
		}
		var out string
		var rconErr error
		for _, cmd := range cmds {
			out, rconErr = s.router.RunCommand(ctx, srv.ID, cmd)
			if rconErr != nil {
				break
			}
			if _, ok := players.ParseOnlineCount(out); ok {
				break
			}
		}
		if rconErr != nil {
			// Non-fatal: log and leave online empty rather than failing the call.
			log.Printf("GetServerPlayers: RCON list failed for %q: %v", srv.ID, rconErr)
		} else {
			online = players.ParseOnline(out)
			onlineCount, onlineCountKnown = players.ParseOnlineCount(out)
		}
	}

	return &pb.PlayerLists{
		Whitelist:         mapWhitelist(wlEntries),
		Ops:               mapOps(opsEntries),
		Banned:            mapBans(banEntries),
		BannedIps:         mapIpBans(ipBanEntries),
		Online:            online,
		WhitelistEnforced: srv.Properties["white-list"] == "true",
		Running:           running,
		OnlineCount:       int32(onlineCount),
		OnlineCountKnown:  onlineCountKnown,
	}, nil
}

// --- pb mapper helpers ---

func mapWhitelist(in []players.WhitelistEntry) []*pb.WhitelistEntry {
	out := make([]*pb.WhitelistEntry, len(in))
	for i, e := range in {
		out[i] = &pb.WhitelistEntry{Uuid: e.UUID, Name: e.Name}
	}
	return out
}

func mapOps(in []players.OpEntry) []*pb.OpEntry {
	out := make([]*pb.OpEntry, len(in))
	for i, e := range in {
		out[i] = &pb.OpEntry{
			Uuid:                e.UUID,
			Name:                e.Name,
			Level:               int32(e.Level),
			BypassesPlayerLimit: e.BypassesPlayerLimit,
		}
	}
	return out
}

func mapBans(in []players.BanEntry) []*pb.BanEntry {
	out := make([]*pb.BanEntry, len(in))
	for i, e := range in {
		out[i] = &pb.BanEntry{
			Uuid:    e.UUID,
			Name:    e.Name,
			Created: e.Created,
			Source:  e.Source,
			Expires: e.Expires,
			Reason:  e.Reason,
		}
	}
	return out
}

func mapIpBans(in []players.IpBanEntry) []*pb.IpBanEntry {
	out := make([]*pb.IpBanEntry, len(in))
	for i, e := range in {
		out[i] = &pb.IpBanEntry{
			Ip:      e.IP,
			Created: e.Created,
			Source:  e.Source,
			Expires: e.Expires,
			Reason:  e.Reason,
		}
	}
	return out
}

// onlineMode reports whether a server that belongs to NO network authenticates
// its players against Mojang. Returns false only when the "online-mode"
// property is explicitly set to "false".
//
// Never call this for a network member — use resolveOnlineMode. For a member
// this property is not the owner's answer to "how does this server
// authenticate": the network owns the setting (design §5), the pre-start render
// writes false into server.properties in BOTH auth modes because the proxy is
// what authenticates, and the row keeps the owner's pre-attach choice untouched
// (effectiveProperties). Neither of those two values decides which UUID reaches
// the backend.
func onlineMode(srv store.Server) bool {
	return srv.Properties["online-mode"] != "false"
}

// resolveOnlineMode answers the only question the UUID resolver actually needs:
// will the identity that arrives at this server be a Mojang one, or one derived
// from the name?
//
// For a network member the answer is the NETWORK's auth mode, not anything on
// the server row (fix wave 2, I3). Velocity authenticates the player and
// forwards the identity it obtained, so `premium` means a Mojang UUID reaches
// the backend and `offline` means a name-derived one — regardless of what the
// member's own server.properties says, which for a member is false in both
// modes anyway. Reading the property here wrote whitelist/ops/banned-players
// entries under a UUID the player never presents: "you are not whitelisted" for
// a correct username, with clean logs on both sides.
//
// A mode we cannot establish is a refusal, not a fallback. Falling back to the
// property is precisely the wrong answer this fixes, and it fails silently — the
// owner gets a file that looks right and a player who cannot join. The column is
// NOT NULL DEFAULT 'premium' with a CHECK (migration 0067), so an unreadable
// mode means something upstream is broken, never that the owner chose it.
//
// Scoped by network membership alone, deliberately NOT by
// provision.NetworkBackendEligible: an ineligible type cannot be attached in
// the first place (AttachServer refuses it), and if one ever is, its identities
// still come through the proxy.
func (s *Service) resolveOnlineMode(ctx context.Context, srv store.Server) (bool, error) {
	if srv.NetworkID == "" {
		return onlineMode(srv), nil
	}
	if s.networks == nil {
		log.Printf("resolveOnlineMode: %q is in network %q but no networks store is wired", srv.ID, srv.NetworkID)
		return false, status.Error(codes.Internal, "internal error")
	}
	net, err := s.ownNetwork(ctx, srv.AccountID, srv.NetworkID)
	if err != nil {
		return false, err
	}
	switch net.AuthMode {
	case "premium":
		return true, nil
	case "offline":
		return false, nil
	}
	log.Printf("resolveOnlineMode: network %q carries auth_mode %q, which is neither premium nor offline", net.ID, net.AuthMode)
	return false, status.Error(codes.FailedPrecondition,
		"this server's network has no usable authentication mode, so the player UUID to write cannot be established")
}

// upsertWhitelist adds or replaces a whitelist entry matched case-insensitively by Name.
func upsertWhitelist(list []players.WhitelistEntry, entry players.WhitelistEntry) []players.WhitelistEntry {
	for i, e := range list {
		if strings.EqualFold(e.Name, entry.Name) {
			list[i] = entry
			return list
		}
	}
	return append(list, entry)
}

// removeWhitelistByName removes all entries whose Name matches case-insensitively.
func removeWhitelistByName(list []players.WhitelistEntry, name string) []players.WhitelistEntry {
	out := list[:0]
	for _, e := range list {
		if !strings.EqualFold(e.Name, name) {
			out = append(out, e)
		}
	}
	return out
}

// SetWhitelistEntry adds or removes a player from whitelist.json.
// Running servers use RCON (live, no file write); sleeping servers read/mutate/write the JSON.
func (s *Service) SetWhitelistEntry(ctx context.Context, r *pb.SetWhitelistEntryRequest) (*pb.PlayerLists, error) {
	if err := players.ValidateName(r.Name); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid name: %v", err)
	}
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}

	if srv.State == "running" {
		cmd := "whitelist add " + r.Name
		if !r.Allowed {
			cmd = "whitelist remove " + r.Name
		}
		if _, err := s.router.RunCommand(ctx, r.Id, cmd); err != nil {
			return nil, err
		}
		action := "players.whitelist_add"
		if !r.Allowed {
			action = "players.whitelist_remove"
		}
		s.recordAudit(ctx, r.Id, action, r.Name)
		return s.loadPlayerLists(ctx, srv)
	}

	// Sleeping: read file, mutate, write back.
	raw, err := s.readJSONFile(ctx, r.Id, whitelistFile)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read whitelist: %v", err)
	}
	list, err := players.ParseWhitelist(raw)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "parse whitelist: %v", err)
	}

	if r.Allowed {
		online, modeErr := s.resolveOnlineMode(ctx, srv)
		if modeErr != nil {
			return nil, modeErr
		}
		uuid, canonical, resolveErr := s.resolver.Resolve(ctx, r.Name, online)
		if resolveErr != nil {
			if errors.Is(resolveErr, players.ErrUnknownAccount) {
				return nil, status.Errorf(codes.InvalidArgument, "unknown Minecraft account")
			}
			log.Printf("SetWhitelistEntry: resolve %q: %v", r.Name, resolveErr)
			return nil, status.Errorf(codes.Internal, "failed to resolve player UUID")
		}
		list = upsertWhitelist(list, players.WhitelistEntry{UUID: uuid, Name: canonical})
	} else {
		list = removeWhitelistByName(list, r.Name)
	}

	data, err := players.Marshal(list)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "marshal whitelist: %v", err)
	}
	if err := s.router.WriteFile(ctx, r.Id, whitelistFile, data); err != nil {
		return nil, status.Errorf(codes.Internal, "write whitelist: %v", err)
	}
	action := "players.whitelist_add"
	if !r.Allowed {
		action = "players.whitelist_remove"
	}
	s.recordAudit(ctx, r.Id, action, r.Name)
	return s.loadPlayerLists(ctx, srv)
}

// opLevel reads the "op-permission-level" server property and returns it clamped to [1,4].
// Returns 4 when the property is absent or cannot be parsed.
func opLevel(srv store.Server) int {
	if raw, ok := srv.Properties["op-permission-level"]; ok {
		if v, err := strconv.Atoi(raw); err == nil {
			if v < 1 {
				return 1
			}
			if v > 4 {
				return 4
			}
			return v
		}
	}
	return 4
}

// upsertOp adds or replaces an op entry matched case-insensitively by Name.
func upsertOp(list []players.OpEntry, entry players.OpEntry) []players.OpEntry {
	for i, e := range list {
		if strings.EqualFold(e.Name, entry.Name) {
			list[i] = entry
			return list
		}
	}
	return append(list, entry)
}

// removeOpByName removes all op entries whose Name matches case-insensitively.
func removeOpByName(list []players.OpEntry, name string) []players.OpEntry {
	out := list[:0]
	for _, e := range list {
		if !strings.EqualFold(e.Name, name) {
			out = append(out, e)
		}
	}
	return out
}

// SetOpEntry adds or removes a player from ops.json.
// Running servers use RCON (live, no file write); sleeping servers read/mutate/write the JSON.
func (s *Service) SetOpEntry(ctx context.Context, r *pb.SetOpEntryRequest) (*pb.PlayerLists, error) {
	if err := players.ValidateName(r.Name); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid name: %v", err)
	}
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}

	if srv.State == "running" {
		cmd := "op " + r.Name
		if !r.Op {
			cmd = "deop " + r.Name
		}
		if _, err := s.router.RunCommand(ctx, r.Id, cmd); err != nil {
			return nil, err
		}
		opAction := "players.op"
		if !r.Op {
			opAction = "players.deop"
		}
		s.recordAudit(ctx, r.Id, opAction, r.Name)
		return s.loadPlayerLists(ctx, srv)
	}

	// Sleeping: read file, mutate, write back.
	raw, err := s.readJSONFile(ctx, r.Id, opsFile)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read ops: %v", err)
	}
	list, err := players.ParseOps(raw)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "parse ops: %v", err)
	}

	if r.Op {
		online, modeErr := s.resolveOnlineMode(ctx, srv)
		if modeErr != nil {
			return nil, modeErr
		}
		uuid, canonical, resolveErr := s.resolver.Resolve(ctx, r.Name, online)
		if resolveErr != nil {
			if errors.Is(resolveErr, players.ErrUnknownAccount) {
				return nil, status.Errorf(codes.InvalidArgument, "unknown Minecraft account")
			}
			log.Printf("SetOpEntry: resolve %q: %v", r.Name, resolveErr)
			return nil, status.Errorf(codes.Internal, "failed to resolve player UUID")
		}
		list = upsertOp(list, players.OpEntry{
			UUID:                uuid,
			Name:                canonical,
			Level:               opLevel(srv),
			BypassesPlayerLimit: false,
		})
	} else {
		list = removeOpByName(list, r.Name)
	}

	data, err := players.Marshal(list)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "marshal ops: %v", err)
	}
	if err := s.router.WriteFile(ctx, r.Id, opsFile, data); err != nil {
		return nil, status.Errorf(codes.Internal, "write ops: %v", err)
	}
	opAction := "players.op"
	if !r.Op {
		opAction = "players.deop"
	}
	s.recordAudit(ctx, r.Id, opAction, r.Name)
	return s.loadPlayerLists(ctx, srv)
}

// upsertBan adds or replaces a ban entry matched case-insensitively by Name.
func upsertBan(list []players.BanEntry, entry players.BanEntry) []players.BanEntry {
	for i, e := range list {
		if strings.EqualFold(e.Name, entry.Name) {
			list[i] = entry
			return list
		}
	}
	return append(list, entry)
}

// removeBanByName removes all ban entries whose Name matches case-insensitively.
func removeBanByName(list []players.BanEntry, name string) []players.BanEntry {
	out := list[:0]
	for _, e := range list {
		if !strings.EqualFold(e.Name, name) {
			out = append(out, e)
		}
	}
	return out
}

// upsertIpBan adds or replaces an IP ban entry matched by exact canonical IP.
func upsertIpBan(list []players.IpBanEntry, entry players.IpBanEntry) []players.IpBanEntry {
	for i, e := range list {
		if e.IP == entry.IP {
			list[i] = entry
			return list
		}
	}
	return append(list, entry)
}

// removeIpBanByIP removes all IP ban entries whose IP matches exactly.
func removeIpBanByIP(list []players.IpBanEntry, ip string) []players.IpBanEntry {
	out := list[:0]
	for _, e := range list {
		if e.IP != ip {
			out = append(out, e)
		}
	}
	return out
}

// SetBanEntry adds or removes a player from banned-players.json.
// Running servers use RCON (live, no file write); sleeping servers read/mutate/write the JSON.
func (s *Service) SetBanEntry(ctx context.Context, r *pb.SetBanEntryRequest) (*pb.PlayerLists, error) {
	if err := players.ValidateName(r.Name); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid name: %v", err)
	}
	if err := players.ValidateReason(r.Reason); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid reason: %v", err)
	}
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}

	if srv.State == "running" {
		cmd := "pardon " + r.Name
		if r.Banned {
			cmd = "ban " + r.Name
			if r.Reason != "" {
				cmd += " " + r.Reason
			}
		}
		if _, err := s.router.RunCommand(ctx, r.Id, cmd); err != nil {
			return nil, err
		}
		banAction := "players.ban"
		if !r.Banned {
			banAction = "players.unban"
		}
		s.recordAudit(ctx, r.Id, banAction, r.Name)
		return s.loadPlayerLists(ctx, srv)
	}

	// Sleeping: read file, mutate, write back.
	raw, err := s.readJSONFile(ctx, r.Id, bansFile)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read bans: %v", err)
	}
	list, err := players.ParseBans(raw)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "parse bans: %v", err)
	}

	if r.Banned {
		online, modeErr := s.resolveOnlineMode(ctx, srv)
		if modeErr != nil {
			return nil, modeErr
		}
		uuid, canonical, resolveErr := s.resolver.Resolve(ctx, r.Name, online)
		if resolveErr != nil {
			if errors.Is(resolveErr, players.ErrUnknownAccount) {
				return nil, status.Errorf(codes.InvalidArgument, "unknown Minecraft account")
			}
			log.Printf("SetBanEntry: resolve %q: %v", r.Name, resolveErr)
			return nil, status.Errorf(codes.Internal, "failed to resolve player UUID")
		}
		list = upsertBan(list, players.BanEntry{
			UUID:    uuid,
			Name:    canonical,
			Created: players.FormatTime(time.Now()),
			Source:  players.Source,
			Expires: players.ExpiresForever,
			Reason:  r.Reason,
		})
	} else {
		list = removeBanByName(list, r.Name)
	}

	data, err := players.Marshal(list)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "marshal bans: %v", err)
	}
	if err := s.router.WriteFile(ctx, r.Id, bansFile, data); err != nil {
		return nil, status.Errorf(codes.Internal, "write bans: %v", err)
	}
	banAction := "players.ban"
	if !r.Banned {
		banAction = "players.unban"
	}
	s.recordAudit(ctx, r.Id, banAction, r.Name)
	return s.loadPlayerLists(ctx, srv)
}

// SetIpBanEntry adds or removes an IP from banned-ips.json.
// Running servers use RCON (live, no file write); sleeping servers read/mutate/write the JSON.
func (s *Service) SetIpBanEntry(ctx context.Context, r *pb.SetIpBanEntryRequest) (*pb.PlayerLists, error) {
	canonicalIP, err := players.ValidateIP(r.Ip)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid IP: %v", err)
	}
	if err := players.ValidateReason(r.Reason); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid reason: %v", err)
	}
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}

	if srv.State == "running" {
		cmd := "pardon-ip " + canonicalIP
		if r.Banned {
			cmd = "ban-ip " + canonicalIP
			if r.Reason != "" {
				cmd += " " + r.Reason
			}
		}
		if _, err := s.router.RunCommand(ctx, r.Id, cmd); err != nil {
			return nil, err
		}
		return s.loadPlayerLists(ctx, srv)
	}

	// Sleeping: read file, mutate, write back.
	raw, err := s.readJSONFile(ctx, r.Id, ipBansFile)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read ip-bans: %v", err)
	}
	list, err := players.ParseIpBans(raw)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "parse ip-bans: %v", err)
	}

	if r.Banned {
		list = upsertIpBan(list, players.IpBanEntry{
			IP:      canonicalIP,
			Created: players.FormatTime(time.Now()),
			Source:  players.Source,
			Expires: players.ExpiresForever,
			Reason:  r.Reason,
		})
	} else {
		list = removeIpBanByIP(list, canonicalIP)
	}

	data, err := players.Marshal(list)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "marshal ip-bans: %v", err)
	}
	if err := s.router.WriteFile(ctx, r.Id, ipBansFile, data); err != nil {
		return nil, status.Errorf(codes.Internal, "write ip-bans: %v", err)
	}
	return s.loadPlayerLists(ctx, srv)
}

// KickPlayer sends a RCON kick command. The server must be running; kick has no
// meaning on a sleeping server (there are no online players to kick).
func (s *Service) KickPlayer(ctx context.Context, r *pb.KickPlayerRequest) (*pb.PlayerLists, error) {
	if err := players.ValidateName(r.Name); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid name: %v", err)
	}
	if err := players.ValidateReason(r.Reason); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid reason: %v", err)
	}
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}

	if srv.State != "running" {
		return nil, status.Error(codes.FailedPrecondition, "start the server first")
	}

	cmd := "kick " + r.Name
	if r.Reason != "" {
		cmd += " " + r.Reason
	}
	if _, err := s.router.RunCommand(ctx, r.Id, cmd); err != nil {
		return nil, err
	}
	s.recordAudit(ctx, r.Id, "players.kick", r.Name)
	return s.loadPlayerLists(ctx, srv)
}

// SetWhitelistEnforced toggles whitelist enforcement (white-list property + RCON when running).
//
// Only the white-list key is written (Cache.PatchServerProperties): the rest of
// the map and the idle timeout stay as the row holds them, so a Settings save
// made after srv was read is not put back to its old values (2026-09-23 review
// of B08, I1).
func (s *Service) SetWhitelistEnforced(ctx context.Context, r *pb.SetWhitelistEnforcedRequest) (*pb.PlayerLists, error) {
	srv, err := s.ownServer(ctx, r.Id)
	if err != nil {
		return nil, err
	}

	value := "false"
	if r.Enforced {
		value = "true"
	}
	updated, err := s.cache.PatchServerProperties(ctx, r.Id, map[string]string{"white-list": value}, nil, nil)
	if err != nil {
		return nil, propertiesWriteErr("SetWhitelistEnforced", r.Id, err)
	}
	// The row as stored after the write, so loadPlayerLists sees the new value.
	srv.Properties = updated.Properties

	if srv.State == "running" {
		cmd := "whitelist on"
		if !r.Enforced {
			cmd = "whitelist off"
		}
		if _, err := s.router.RunCommand(ctx, r.Id, cmd); err != nil {
			return nil, err
		}
	}
	return s.loadPlayerLists(ctx, srv)
}
