package api

import (
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
)

func TestCreateApiKeyValidatesScopes(t *testing.T) {
	svc, _ := newAlertSvc()
	ctx := ownerCtx("a")
	// unknown scope → InvalidArgument
	if _, err := svc.CreateApiKey(ctx, &pb.CreateApiKeyRequest{AccountId: "a", Name: "k", Scopes: []string{"bogus"}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad scope: want InvalidArgument, got %v", status.Code(err))
	}
	// empty name → InvalidArgument
	if _, err := svc.CreateApiKey(ctx, &pb.CreateApiKeyRequest{AccountId: "a", Name: "", Scopes: []string{"servers:read"}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty name: want InvalidArgument, got %v", status.Code(err))
	}
	// valid → returns secret + key
	res, err := svc.CreateApiKey(ctx, &pb.CreateApiKeyRequest{AccountId: "a", Name: "k", Scopes: []string{"servers:read"}})
	if err != nil || res.Secret == "" || res.Key.Prefix == "" {
		t.Fatalf("create: res=%v err=%v", res, err)
	}
	// non-owner → denied
	if _, err := svc.CreateApiKey(ownerCtx("b"), &pb.CreateApiKeyRequest{AccountId: "a", Name: "k", Scopes: []string{"servers:read"}}); status.Code(err) == codes.OK {
		t.Fatal("cross-account create allowed")
	}
}

func TestListApiKeys(t *testing.T) {
	svc, _ := newAlertSvc()
	ctx := ownerCtx("a")

	// Create two keys
	if _, err := svc.CreateApiKey(ctx, &pb.CreateApiKeyRequest{AccountId: "a", Name: "k1", Scopes: []string{"servers:read"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateApiKey(ctx, &pb.CreateApiKeyRequest{AccountId: "a", Name: "k2", Scopes: []string{"console"}}); err != nil {
		t.Fatal(err)
	}

	res, err := svc.ListApiKeys(ctx, &pb.ListApiKeysRequest{AccountId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Keys) != 2 {
		t.Fatalf("list: want 2 keys, got %d", len(res.Keys))
	}

	// cross-account list denied
	if _, err := svc.ListApiKeys(ownerCtx("b"), &pb.ListApiKeysRequest{AccountId: "a"}); status.Code(err) == codes.OK {
		t.Fatal("cross-account list allowed")
	}
}

func TestCreateApiKeyCapPerAccount(t *testing.T) {
	svc, _ := newAlertSvc()
	ctx := ownerCtx("a")

	// Create keys up to the cap — all must succeed.
	var lastID string
	for i := 0; i < maxApiKeysPerAccount; i++ {
		res, err := svc.CreateApiKey(ctx, &pb.CreateApiKeyRequest{
			AccountId: "a", Name: fmt.Sprintf("k%d", i), Scopes: []string{"servers:read"},
		})
		if err != nil {
			t.Fatalf("create key %d: %v", i, err)
		}
		lastID = res.Key.Id
	}

	// The (cap+1)th create must fail with ResourceExhausted.
	if _, err := svc.CreateApiKey(ctx, &pb.CreateApiKeyRequest{
		AccountId: "a", Name: "overflow", Scopes: []string{"servers:read"},
	}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("cap+1: want ResourceExhausted, got %v (err=%v)", status.Code(err), err)
	}

	// Revoking one active key frees a slot — the next create must succeed.
	if _, err := svc.RevokeApiKey(ctx, &pb.RevokeApiKeyRequest{AccountId: "a", Id: lastID}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := svc.CreateApiKey(ctx, &pb.CreateApiKeyRequest{
		AccountId: "a", Name: "after-revoke", Scopes: []string{"servers:read"},
	}); err != nil {
		t.Fatalf("create after revoke: %v", err)
	}
}

func TestRevokeApiKey(t *testing.T) {
	svc, _ := newAlertSvc()
	ctx := ownerCtx("a")

	res, err := svc.CreateApiKey(ctx, &pb.CreateApiKeyRequest{AccountId: "a", Name: "k1", Scopes: []string{"servers:read"}})
	if err != nil {
		t.Fatal(err)
	}
	keyID := res.Key.Id

	// Revoke existing key → OK
	if _, err := svc.RevokeApiKey(ctx, &pb.RevokeApiKeyRequest{AccountId: "a", Id: keyID}); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	// Revoke missing key → NotFound
	if _, err := svc.RevokeApiKey(ctx, &pb.RevokeApiKeyRequest{AccountId: "a", Id: "nonexistent"}); status.Code(err) != codes.NotFound {
		t.Fatalf("revoke missing: want NotFound, got %v", status.Code(err))
	}

	// cross-account revoke denied
	res2, _ := svc.CreateApiKey(ownerCtx("b"), &pb.CreateApiKeyRequest{AccountId: "b", Name: "k2", Scopes: []string{"console"}})
	if res2 != nil {
		if _, err := svc.RevokeApiKey(ctx, &pb.RevokeApiKeyRequest{AccountId: "a", Id: res2.Key.Id}); status.Code(err) != codes.NotFound {
			t.Fatalf("cross-account revoke: want NotFound, got %v", status.Code(err))
		}
	}
}
