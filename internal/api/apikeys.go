package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// maxApiKeysPerAccount is the hard limit on active (non-revoked) API keys per
// account. Revoking a key frees its slot. The cap is checked before the insert
// so a rejected create leaves no orphan row.
const maxApiKeysPerAccount = 25

func (s *Service) CreateApiKey(ctx context.Context, r *pb.CreateApiKeyRequest) (*pb.CreateApiKeyResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if r.Name == "" || len(r.Scopes) == 0 {
		return nil, status.Error(codes.InvalidArgument, "name and at least one scope are required")
	}
	for _, sc := range r.Scopes {
		if !validScope(sc) {
			return nil, status.Error(codes.InvalidArgument, "unknown scope: "+sc)
		}
	}
	// Per-account active-key cap: count non-revoked keys before minting a new
	// one. Revoked keys do not count — revoking frees a slot immediately.
	existing, err := s.apiKeys.ListApiKeys(ctx, r.AccountId)
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	active := 0
	for _, k := range existing {
		if !k.Revoked {
			active++
		}
	}
	if active >= maxApiKeysPerAccount {
		return nil, status.Errorf(codes.ResourceExhausted, "api key limit reached (max %d per account); revoke an unused key first", maxApiKeysPerAccount)
	}
	id, secret, prefix, err := s.apiKeys.CreateApiKey(ctx, r.AccountId, r.Name, r.Scopes)
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.CreateApiKeyResponse{
		Secret: secret,
		Key:    &pb.ApiKey{Id: id, Name: r.Name, Prefix: prefix, Scopes: r.Scopes},
	}, nil
}

func (s *Service) ListApiKeys(ctx context.Context, r *pb.ListApiKeysRequest) (*pb.ListApiKeysResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	keys, err := s.apiKeys.ListApiKeys(ctx, r.AccountId)
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListApiKeysResponse{}
	for _, k := range keys {
		pk := &pb.ApiKey{Id: k.ID, Name: k.Name, Prefix: k.Prefix, Scopes: k.Scopes, Revoked: k.Revoked}
		if !k.CreatedAt.IsZero() {
			pk.CreatedAtUnix = k.CreatedAt.Unix()
		}
		if k.LastUsedAt != nil {
			pk.LastUsedAtUnix = k.LastUsedAt.Unix()
		}
		out.Keys = append(out.Keys, pk)
	}
	return out, nil
}

func (s *Service) RevokeApiKey(ctx context.Context, r *pb.RevokeApiKeyRequest) (*pb.RevokeApiKeyResponse, error) {
	if err := s.requireMemberOf(ctx, r.AccountId, "owner"); err != nil {
		return nil, err
	}
	if err := s.apiKeys.RevokeApiKey(ctx, r.AccountId, r.Id); err != nil {
		if errors.Is(err, store.ErrApiKeyNotFound) {
			return nil, status.Error(codes.NotFound, "key not found")
		}
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.RevokeApiKeyResponse{}, nil
}

func validScope(s string) bool {
	for _, x := range AllScopes {
		if x == s {
			return true
		}
	}
	return false
}
