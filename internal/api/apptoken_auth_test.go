package api

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

func appResolver(scopes ...string) AppTokenResolver {
	return func(_ context.Context, secret string) (string, string, []string, bool, error) {
		if secret != "tta_good" {
			return "", "", nil, false, nil
		}
		return "user-1", "test-launcher", scopes, true, nil
	}
}

// errAppResolver simulates a store failure (DB down/network blip) — distinct
// from "unknown token": it must surface as Unavailable, never Unauthenticated.
func errAppResolver(err error) AppTokenResolver {
	return func(_ context.Context, _ string) (string, string, []string, bool, error) {
		return "", "", nil, false, err
	}
}

// runPublic seeds every identity header a forging client might try to smuggle
// through — x-account-id, x-user-id, x-client-id, and even a valid-looking
// x-api-key — so a test asserting on the metadata the handler sees also
// proves none of these survive the tta_ rewrite.
func runPublic(t *testing.T, method, authz string, resolveApp AppTokenResolver) (metadata.MD, error) {
	t.Helper()
	var seen metadata.MD
	ic := PublicAPIKeyInterceptor(nil, resolveApp, nil)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"authorization", authz,
		"x-account-id", "forged-acc", // a client-supplied value must never survive
		"x-actor-kind", "account",
		"x-user-id", "forged-user",
		"x-client-id", "forged-client",
		"x-api-key", "ttk_forged",
	))
	_, err := ic(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method}, func(ctx context.Context, _ any) (any, error) {
		seen, _ = metadata.FromIncomingContext(ctx)
		return nil, nil
	})
	return seen, err
}

func TestAppTokenReachesOnlyAllowlist(t *testing.T) {
	for _, m := range pb.ControlPlane_ServiceDesc.Methods {
		full := "/controlplane.v1.ControlPlane/" + m.MethodName
		_, err := runPublic(t, full, "Bearer tta_good", appResolver("servers:list"))
		_, allowed := appTokenMethods[full]
		if allowed && err != nil {
			t.Errorf("%s: allowlisted but denied: %v", m.MethodName, err)
		}
		if !allowed && status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s: not allowlisted but got %v", m.MethodName, err)
		}
	}
}

func TestAppTokenMetadataRewrite(t *testing.T) {
	md, err := runPublic(t, "/controlplane.v1.ControlPlane/ListMyServers", "Bearer tta_good", appResolver("servers:list"))
	if err != nil {
		t.Fatal(err)
	}
	if got := md.Get("x-account-id"); len(got) != 0 {
		t.Fatalf("x-account-id leaked through: %v", got)
	}
	if got := md.Get("x-api-key"); len(got) != 0 {
		t.Fatalf("x-api-key leaked through: %v", got)
	}
	if got := md.Get("x-user-id"); len(got) != 1 || got[0] != "user-1" {
		t.Fatalf("x-user-id = %v, want exactly [user-1] (forged value must not survive/merge)", got)
	}
	if got := md.Get("x-client-id"); len(got) != 1 || got[0] != "test-launcher" {
		t.Fatalf("x-client-id = %v, want exactly [test-launcher] (forged value must not survive/merge)", got)
	}
	if got := md.Get("x-actor-kind"); len(got) != 1 || got[0] != actorKindApp {
		t.Fatalf("x-actor-kind = %v, want exactly [%s]", got, actorKindApp)
	}
}

func TestAppTokenScopeAndUnknown(t *testing.T) {
	if _, err := runPublic(t, "/controlplane.v1.ControlPlane/ListMyServers", "Bearer tta_good", appResolver()); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("no scope: %v", err)
	}
	if _, err := runPublic(t, "/controlplane.v1.ControlPlane/WhoAmI", "Bearer tta_bad", appResolver("servers:list")); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unknown token: %v", err)
	}
}

// TestAppTokenResolverErrorIsUnavailable: a store failure (DB down) must not
// look like "invalid token" to the caller — a launcher that can't tell the
// two apart would drop an otherwise-good token on a transient blip.
func TestAppTokenResolverErrorIsUnavailable(t *testing.T) {
	if _, err := runPublic(t, "/controlplane.v1.ControlPlane/WhoAmI", "Bearer tta_good", errAppResolver(errors.New("db down"))); status.Code(err) != codes.Unavailable {
		t.Fatalf("resolver error: want Unavailable, got %v", err)
	}
}

// TestBearerSchemeCaseInsensitive: RFC 7235 auth-schemes are case-insensitive;
// some launchers send "bearer" lowercase.
func TestBearerSchemeCaseInsensitive(t *testing.T) {
	if _, err := runPublic(t, "/controlplane.v1.ControlPlane/WhoAmI", "bearer tta_good", appResolver("servers:list")); err != nil {
		t.Fatalf("lowercase bearer scheme: %v", err)
	}
}

// TestAppTokenRateLimited mirrors TestPublicRateLimited (auth_test.go) for the
// tta_ path: the per-token bucket is keyed on the token's hash, same as ttk_.
func TestAppTokenRateLimited(t *testing.T) {
	in := PublicAPIKeyInterceptor(nil, appResolver("servers:list"), NewRateLimiter(1))
	call := func() error {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer tta_good"))
		_, err := in(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/controlplane.v1.ControlPlane/WhoAmI"},
			func(ctx context.Context, _ any) (any, error) { return nil, nil })
		return err
	}
	if err := call(); err != nil {
		t.Fatalf("first call denied: %v", err)
	}
	if err := call(); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("second call: want ResourceExhausted, got %v", err)
	}
}

// TestInternalInterceptorRejectsAppToken: the internal (panel/bot) gRPC server
// has no tta_ path at all — a token presented either as a Bearer header or
// crammed into x-api-key must fail exactly like any other unrecognized
// credential, never fall through to the service-key compare.
func TestInternalInterceptorRejectsAppToken(t *testing.T) {
	in := APIKeyInterceptor("svc", nil)
	handler := func(_ context.Context, _ any) (any, error) { return "ok", nil }
	cases := []metadata.MD{
		metadata.Pairs("authorization", "Bearer tta_good"),
		metadata.Pairs("x-api-key", "tta_good"),
	}
	for _, md := range cases {
		ctx := metadata.NewIncomingContext(context.Background(), md)
		if _, err := in(ctx, nil, &grpc.UnaryServerInfo{}, handler); status.Code(err) != codes.Unauthenticated {
			t.Fatalf("md=%v: want Unauthenticated, got %v", md, err)
		}
	}
}

// TestAppTokenPrecedenceOverValidLookingTtk: when both an authorization Bearer
// tta_ header AND an x-api-key ttk_ header are present, a bad/unknown tta_
// must not fall back to a valid ttk_ — the credential kind is chosen by which
// header is present, not by which one resolves. Uses a real (non-nil) ttk_
// resolver, unlike runPublic, so a broken precedence would actually bind the
// account instead of merely panicking on a nil resolver.
func TestAppTokenPrecedenceOverValidLookingTtk(t *testing.T) {
	resolve := func(_ context.Context, secret string) (string, []string, bool) {
		if secret == "ttk_x" {
			return "acct-should-not-be-reached", []string{"servers:list"}, true
		}
		return "", nil, false
	}
	in := PublicAPIKeyInterceptor(resolve, appResolver("servers:list"), nil)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"authorization", "Bearer tta_bad",
		"x-api-key", "ttk_x",
	))
	_, err := in(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/controlplane.v1.ControlPlane/WhoAmI"},
		func(ctx context.Context, _ any) (any, error) { return nil, nil })
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("tta_bad + valid-looking ttk_: want Unauthenticated (no ttk_ fallback), got %v", err)
	}
}

func TestRequireMemberOfRefusesAppActor(t *testing.T) {
	s := &Service{}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"x-account-id", "acc", "x-user-id", "u", "x-actor-kind", actorKindApp))
	if _, err := s.requireMemberOfRole(ctx, "acc", "limited"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("app actor passed an account gate: %v", err)
	}
}

func TestWhoAmIForAppToken(t *testing.T) {
	fm := &fakeMembers{users: map[string]store.User{"user-1": {ID: "user-1", Email: "p@x.gg", AccountID: "acc-home"}}}
	s := &Service{members: fm}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-user-id", "user-1", "x-actor-kind", actorKindApp))
	r, err := s.WhoAmI(ctx, &pb.WhoAmIRequest{})
	if err != nil || r.Email != "p@x.gg" {
		t.Fatalf("whoami = %+v %v", r, err)
	}
	// The consent screen tells the user the app sees their email — not their
	// account id; a tta_ token can't use one anyway (ADR-0084 final review, M2).
	if r.AccountId != "" {
		t.Fatalf("app WhoAmI leaked account_id %q", r.AccountId)
	}
}

// TestWhoAmIForAppTokenUnknownUser: GetUserByID signals "not found" with a
// zero User and a NIL error (same convention as Membership/GetInvite) — that
// must map to Unauthenticated, distinct from a real store failure (Internal).
func TestWhoAmIForAppTokenUnknownUser(t *testing.T) {
	s := &Service{members: &fakeMembers{}}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-user-id", "ghost", "x-actor-kind", actorKindApp))
	if _, err := s.WhoAmI(ctx, &pb.WhoAmIRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unknown user: want Unauthenticated, got %v", err)
	}
}

func TestEveryRPCClassifiedForAppTokens(t *testing.T) {
	for full := range appTokenMethods {
		found := false
		for _, m := range pb.ControlPlane_ServiceDesc.Methods {
			if "/controlplane.v1.ControlPlane/"+m.MethodName == full {
				found = true
			}
		}
		if !found {
			t.Errorf("appTokenMethods lists %s which is not a unary RPC", full)
		}
	}
}

// AppTokenScope is the public-spec generator's window into appTokenMethods: it
// must report exactly what appTokenMethods says, no more, no less, so the
// published spec's AppToken security block matches what a tta_ caller can
// actually reach.
func TestAppTokenScope(t *testing.T) {
	scope, ok := AppTokenScope("/controlplane.v1.ControlPlane/ListMyServers")
	if !ok || scope != ScopeServersList {
		t.Fatalf("ListMyServers: got (%q, %v), want (%q, true)", scope, ok, ScopeServersList)
	}
	scope, ok = AppTokenScope("/controlplane.v1.ControlPlane/WhoAmI")
	if !ok || scope != "" {
		t.Fatalf("WhoAmI: got (%q, %v), want (\"\", true)", scope, ok)
	}
	if _, ok := AppTokenScope("/controlplane.v1.ControlPlane/CreateServer"); ok {
		t.Fatal("CreateServer: not an app-token method, want ok=false")
	}
}
