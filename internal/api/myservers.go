package api

import (
	"context"
	"log"
	"sort"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// javaJoinPort is the port players type; the panel's copy chip appends the
// same literal (web/components/server/ServerBar.tsx).
const javaJoinPort = "25565"

// ListMyServers lists what the acting USER can see (ADR-0084), computed per
// call from live membership — removing a member takes effect on the next call,
// the token caches nothing. It never reads x-account-id: visibility comes from
// AccountsForUser alone, so a forged account header cannot widen it.
func (s *Service) ListMyServers(ctx context.Context, _ *pb.ListMyServersRequest) (*pb.ListMyServersResponse, error) {
	userID := callerUser(ctx)
	if userID == "" {
		return nil, status.Error(codes.PermissionDenied, "missing acting user")
	}
	accts, err := s.members.AccountsForUser(ctx, userID)
	if err != nil {
		log.Printf("ListMyServers: user %q: %v", userID, err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListMyServersResponse{}
	for _, a := range accts {
		if roleRank(a.Role) == 0 {
			continue // unknown role: deny, as everywhere else
		}
		rows, err := s.cache.ListServersByAccount(ctx, a.AccountID)
		if err != nil {
			log.Printf("ListMyServers: account %q: %v", a.AccountID, err)
			return nil, status.Error(codes.Internal, "internal error")
		}
		if a.Role == "limited" {
			scope, err := s.members.ListServerIDsForMember(ctx, a.AccountID, userID)
			if err != nil {
				log.Printf("ListMyServers: scope %q: %v", a.AccountID, err)
				return nil, status.Error(codes.Internal, "internal error")
			}
			rows = keepIDs(rows, scope)
		}
		for _, v := range rows {
			ms := s.toMyServer(v, a)
			if a.Role == "owner" {
				out.My = append(out.My, ms)
			} else {
				out.Shared = append(out.Shared, ms)
			}
		}
	}
	sort.Slice(out.My, func(i, j int) bool { return out.My[i].Id < out.My[j].Id })
	sort.Slice(out.Shared, func(i, j int) bool { return out.Shared[i].Id < out.Shared[j].Id })
	return out, nil
}

// toMyServer builds the app-safe view. It deliberately carries nothing about
// the owning account: accounts.name is the owner's signup email, and a
// third-party app must not collect the emails of everyone who invited the
// player (ADR-0084).
func (s *Service) toMyServer(v store.Server, a store.AccountMembership) *pb.MyServer {
	ms := &pb.MyServer{
		Id:      v.ID,
		State:   v.State,
		Type:    v.Type,
		Version: v.Version,
		Region:  s.regionForNode(v.NodeID),
		Role:    a.Role,
	}
	// A private network backend answers hostname resolve like a missing server
	// (registry.Cache.Resolve), so its hostname is not a join address: leave it
	// empty — players join through the network's proxy.
	if !v.PublicJoinDisabled {
		ms.Address = v.Hostname + ":" + javaJoinPort
	}
	if ms.State == "" {
		ms.State = "hibernated" // same default as store.stateOrDefault
	}
	if s.metrics != nil {
		if smp, ok := s.metrics.Latest(v.ID); ok && smp.TickLive {
			n := int32(smp.Players)
			ms.PlayersOnline = &n
		}
	}
	return ms
}

func keepIDs(rows []store.Server, ids []string) []store.Server {
	ok := make(map[string]bool, len(ids))
	for _, id := range ids {
		ok[id] = true
	}
	kept := rows[:0]
	for _, v := range rows {
		if ok[v.ID] {
			kept = append(kept, v)
		}
	}
	return kept
}
