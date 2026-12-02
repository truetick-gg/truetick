package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

func sessionCtx(userID string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "acc-any", "x-user-id", userID))
}

func TestApproveAppCodeBySessionUser(t *testing.T) {
	fd := newFakeAppGrants()
	fd.appCode("dev", "servers:list")
	s := &Service{deviceCodes: fd}
	if _, err := s.ApproveAppDeviceCode(sessionCtx("u-member"), &pb.ApproveAppDeviceCodeRequest{UserCode: fd.userCodeOf("dev")}); err != nil {
		t.Fatal(err) // a non-owner member may approve an APP grant
	}
	if fd.approvedFor("dev") != "u-member" {
		t.Fatal("grant not bound to the approving user")
	}
}

func TestSessionRPCsRefuseCredentials(t *testing.T) {
	fd := newFakeAppGrants()
	fd.appCode("dev", "servers:list")
	s := &Service{deviceCodes: fd}
	for _, kind := range []string{actorKindAccount, actorKindApp} {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-account-id", "a", "x-user-id", "u", "x-actor-kind", kind))
		if _, err := s.ApproveAppDeviceCode(ctx, &pb.ApproveAppDeviceCodeRequest{UserCode: fd.userCodeOf("dev")}); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s approved a grant: %v", kind, err)
		}
		if _, err := s.RevokeAppToken(ctx, &pb.RevokeAppTokenRequest{Id: "x"}); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s revoked: %v", kind, err)
		}
	}
}

func TestRevokeForeignTokenIsNotFound(t *testing.T) {
	fd := newFakeAppGrants()
	fd.tokens["tok1"] = fakeTok{user: "owner-u"}
	s := &Service{deviceCodes: fd}
	if _, err := s.RevokeAppToken(sessionCtx("other-u"), &pb.RevokeAppTokenRequest{Id: "tok1"}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign revoke: %v", err)
	}
}

func TestGetDeviceGrantCliCodeHasNoClient(t *testing.T) {
	fd := newFakeAppGrants()
	fd.cliCode("cli", "CLI0-0000")
	s := &Service{deviceCodes: fd}
	r, err := s.GetDeviceGrant(sessionCtx("u"), &pb.GetDeviceGrantRequest{UserCode: "CLI0-0000"})
	if err != nil || r.ClientId != "" {
		t.Fatalf("%+v %v", r, err)
	}
}
