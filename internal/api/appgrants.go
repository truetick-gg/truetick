package api

import (
	"context"
	"errors"
	"log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func (s *Service) GetDeviceGrant(ctx context.Context, r *pb.GetDeviceGrantRequest) (*pb.GetDeviceGrantResponse, error) {
	if _, err := s.requireSessionUser(ctx); err != nil {
		return nil, err
	}
	g, ok, err := s.deviceCodes.GetPendingDeviceGrant(ctx, r.UserCode)
	if err != nil {
		log.Printf("GetDeviceGrant: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if !ok {
		return nil, status.Error(codes.NotFound, "code not found or expired")
	}
	return &pb.GetDeviceGrantResponse{ClientId: g.ClientID, ClientName: g.ClientName, HomepageUrl: g.HomepageURL, Scopes: g.Scopes}, nil
}

// ApproveAppDeviceCode binds a pending APP grant to the session user. Any
// signed-in user may approve (the token can only ever list what that user can
// already see — ListMyServers); CLI grants are refused by the store fence.
func (s *Service) ApproveAppDeviceCode(ctx context.Context, r *pb.ApproveAppDeviceCodeRequest) (*pb.ApproveAppDeviceCodeResponse, error) {
	userID, err := s.requireSessionUser(ctx)
	if err != nil {
		return nil, err
	}
	switch err := s.deviceCodes.ApproveAppDeviceCode(ctx, r.UserCode, userID); {
	case err == nil:
		return &pb.ApproveAppDeviceCodeResponse{}, nil
	case errors.Is(err, store.ErrDeviceCodeNotFound), errors.Is(err, store.ErrAppClientUnknown), errors.Is(err, store.ErrAppScope):
		return nil, status.Error(codes.NotFound, "code not found or expired")
	default:
		log.Printf("ApproveAppDeviceCode: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
}

func (s *Service) DenyDeviceCode(ctx context.Context, r *pb.DenyDeviceCodeRequest) (*pb.DenyDeviceCodeResponse, error) {
	if _, err := s.requireSessionUser(ctx); err != nil {
		return nil, err
	}
	if err := s.deviceCodes.DenyDeviceCode(ctx, r.UserCode); err != nil {
		if errors.Is(err, store.ErrDeviceCodeNotFound) {
			return nil, status.Error(codes.NotFound, "code not found or expired")
		}
		log.Printf("DenyDeviceCode: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.DenyDeviceCodeResponse{}, nil
}

func (s *Service) ListAppTokens(ctx context.Context, _ *pb.ListAppTokensRequest) (*pb.ListAppTokensResponse, error) {
	userID, err := s.requireSessionUser(ctx)
	if err != nil {
		return nil, err
	}
	toks, err := s.deviceCodes.ListAppTokens(ctx, userID)
	if err != nil {
		log.Printf("ListAppTokens: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	out := &pb.ListAppTokensResponse{}
	for _, t := range toks {
		info := &pb.AppTokenInfo{Id: t.ID, ClientId: t.ClientID, ClientName: t.ClientName, Prefix: t.Prefix,
			Scopes: t.Scopes, CreatedAtUnix: t.CreatedAt.Unix()}
		if t.LastUsedAt != nil {
			info.LastUsedAtUnix = t.LastUsedAt.Unix()
		}
		out.Tokens = append(out.Tokens, info)
	}
	return out, nil
}

func (s *Service) RevokeAppToken(ctx context.Context, r *pb.RevokeAppTokenRequest) (*pb.RevokeAppTokenResponse, error) {
	userID, err := s.requireSessionUser(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.deviceCodes.RevokeAppToken(ctx, r.Id, userID); err != nil {
		if errors.Is(err, store.ErrApiKeyNotFound) {
			return nil, status.Error(codes.NotFound, "token not found")
		}
		log.Printf("RevokeAppToken: %v", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &pb.RevokeAppTokenResponse{}, nil
}
