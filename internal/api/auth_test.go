package api

import (
	"context"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// callWith is a test helper that calls the interceptor with the given metadata
// and fullMethod, returning the account-id and user-id seen by the handler.
func callWith(t *testing.T, interceptor grpc.UnaryServerInterceptor, md metadata.MD, fullMethod string) (gotAccount string, gotUser []string, err error) {
	t.Helper()
	ctx := metadata.NewIncomingContext(context.Background(), md)
	info := &grpc.UnaryServerInfo{FullMethod: fullMethod}
	handler := func(ctx context.Context, _ any) (any, error) {
		m, _ := metadata.FromIncomingContext(ctx)
		if a := m.Get("x-account-id"); len(a) > 0 {
			gotAccount = a[0]
		}
		gotUser = m.Get("x-user-id")
		return nil, nil
	}
	_, err = interceptor(ctx, nil, info, handler)
	return
}

func testInterceptor() grpc.UnaryServerInterceptor {
	resolve := func(_ context.Context, secret string) (string, []string, bool) {
		if secret == "ttk_good" {
			return "acct-1", []string{"servers:read"}, true
		}
		return "", nil, false
	}
	return APIKeyInterceptor("service-key", resolve)
}

func TestServiceKeyUnchanged(t *testing.T) {
	in := testInterceptor()
	// valid service key, asserts its own account → passes through untouched
	md := metadata.Pairs("x-api-key", "service-key", "x-account-id", "panel-acct", "x-user-id", "u1")
	acc, user, err := callWith(t, in, md, "/controlplane.v1.ControlPlane/ListServers")
	if err != nil || acc != "panel-acct" || len(user) != 1 || user[0] != "u1" {
		t.Fatalf("service key path altered metadata: acc=%q user=%v err=%v", acc, user, err)
	}
	// wrong key → Unauthenticated
	bad := metadata.Pairs("x-api-key", "nope")
	if _, _, err := callWith(t, in, bad, "/controlplane.v1.ControlPlane/ListServers"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("bad key: want Unauthenticated, got %v", status.Code(err))
	}
}

func TestKeyResolvesAndBinds(t *testing.T) {
	in := testInterceptor()
	// good key in scope → binds x-account-id to the key's account, drops x-user-id,
	// IGNORES the caller's asserted account/user (account-binding).
	md := metadata.Pairs("x-api-key", "ttk_good", "x-account-id", "victim-acct", "x-user-id", "evil")
	acc, user, err := callWith(t, in, md, "/controlplane.v1.ControlPlane/ListServers")
	if err != nil {
		t.Fatalf("in-scope call: %v", err)
	}
	if acc != "acct-1" {
		t.Fatalf("account not bound to key: got %q want acct-1 (asserted victim-acct must be ignored)", acc)
	}
	if len(user) != 0 {
		t.Fatalf("x-user-id not dropped for key caller: %v", user)
	}
}

func TestApplyKeyAuthStampsActorKind(t *testing.T) {
	resolve := func(_ context.Context, secret string) (string, []string, bool) {
		if secret == "ttk_good" {
			return "acc-key", []string{"servers:read"}, true
		}
		return "", nil, false
	}
	// A caller that TRIES to pass itself off as a user must be overwritten.
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-api-key", "ttk_good", "x-account-id", "acc-EVIL",
			"x-user-id", "user-EVIL", "x-actor-kind", "user"))
	out, err := applyKeyAuth(ctx, "/controlplane.v1.ControlPlane/ListServers", "ttk_good", resolve)
	if err != nil {
		t.Fatalf("applyKeyAuth error = %v, want nil", err)
	}
	if got := actorKind(out); got != actorKindAccount {
		t.Fatalf("actorKind = %q, want %q", got, actorKindAccount)
	}
	if got := callerAccount(out); got != "acc-key" {
		t.Fatalf("callerAccount = %q, want acc-key (key binds the account)", got)
	}
	if got := callerUser(out); got != "" {
		t.Fatalf("callerUser = %q, want empty (key path drops x-user-id)", got)
	}
}

func TestKeyUnknownAndScope(t *testing.T) {
	in := testInterceptor()
	// unknown ttk_ → Unauthenticated
	if _, _, err := callWith(t, in, metadata.Pairs("x-api-key", "ttk_bad"), "/controlplane.v1.ControlPlane/ListServers"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unknown key: want Unauthenticated, got %v", status.Code(err))
	}
	// good key but OUT of scope (servers:write not granted) → PermissionDenied
	if _, _, err := callWith(t, in, metadata.Pairs("x-api-key", "ttk_good"), "/controlplane.v1.ControlPlane/CreateServer"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("out-of-scope: want PermissionDenied, got %v", status.Code(err))
	}
	// good key calling a key-denied method (CreateApiKey not in scope map) → PermissionDenied
	if _, _, err := callWith(t, in, metadata.Pairs("x-api-key", "ttk_good"), "/controlplane.v1.ControlPlane/CreateApiKey"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("key-denied method: want PermissionDenied, got %v", status.Code(err))
	}
}

func testPublicInterceptor(perMin int) grpc.UnaryServerInterceptor {
	resolve := func(_ context.Context, secret string) (string, []string, bool) {
		if secret == "ttk_good" {
			return "acct-1", []string{"servers:read"}, true
		}
		return "", nil, false
	}
	return PublicAPIKeyInterceptor(resolve, nil, NewRateLimiter(perMin))
}

func TestPublicRejectsServiceKey(t *testing.T) {
	in := testPublicInterceptor(0)
	// A non-ttk_ key (even if it were the real service key) → Unauthenticated.
	// There is NO service-key branch on the public interceptor.
	md := metadata.Pairs("x-api-key", "service-key", "x-account-id", "panel-acct")
	if _, _, err := callWith(t, in, md, "/controlplane.v1.ControlPlane/ListServers"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("service key on public: want Unauthenticated, got %v", status.Code(err))
	}
}

func TestPublicBindsAndScopes(t *testing.T) {
	in := testPublicInterceptor(0)
	// good ttk_ in scope → binds to acct-1, drops x-user-id, ignores asserted account
	md := metadata.Pairs("x-api-key", "ttk_good", "x-account-id", "victim", "x-user-id", "evil")
	acc, user, err := callWith(t, in, md, "/controlplane.v1.ControlPlane/ListServers")
	if err != nil || acc != "acct-1" || len(user) != 0 {
		t.Fatalf("public bind: acc=%q user=%v err=%v", acc, user, err)
	}
	// out of scope → PermissionDenied
	if _, _, err := callWith(t, in, metadata.Pairs("x-api-key", "ttk_good"), "/controlplane.v1.ControlPlane/CreateServer"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("out-of-scope: want PermissionDenied, got %v", status.Code(err))
	}
	// unknown ttk_ → Unauthenticated
	if _, _, err := callWith(t, in, metadata.Pairs("x-api-key", "ttk_bad"), "/controlplane.v1.ControlPlane/ListServers"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unknown: want Unauthenticated, got %v", status.Code(err))
	}
}

func TestPublicRateLimited(t *testing.T) {
	in := testPublicInterceptor(2) // burst 2
	md := metadata.Pairs("x-api-key", "ttk_good")
	for i := 0; i < 2; i++ {
		if _, _, err := callWith(t, in, md, "/controlplane.v1.ControlPlane/ListServers"); err != nil {
			t.Fatalf("req %d denied early: %v", i, err)
		}
	}
	if _, _, err := callWith(t, in, md, "/controlplane.v1.ControlPlane/ListServers"); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("over limit: want ResourceExhausted, got %v", status.Code(err))
	}
}

// TestAPIKeyInterceptor and TestAPIKeyInterceptorRejectsWrongKey retain the
// original service-key-only contract (updated to the new 2-arg signature with
// nil resolver — nil means no per-account key path).

func TestAPIKeyInterceptor(t *testing.T) {
	interceptor := APIKeyInterceptor("secret", nil)
	handler := func(_ context.Context, _ any) (any, error) { return "ok", nil }

	// missing key -> Unauthenticated
	_, err := interceptor(context.Background(), nil, &grpc.UnaryServerInfo{}, handler)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("missing key: got %v", err)
	}
	// wrong key
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-api-key", "nope"))
	if _, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{}, handler); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("wrong key: got %v", err)
	}
	// correct key
	ctx = metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-api-key", "secret"))
	out, err := interceptor(ctx, nil, &grpc.UnaryServerInfo{}, handler)
	if err != nil || out != "ok" {
		t.Fatalf("correct key: out=%v err=%v", out, err)
	}
}

// TestAPIKeyInterceptorRejectsWrongKey documents the constant-time compare
// contract: wrong keys (same and different length) are rejected with
// Unauthenticated and never reach the handler; the correct key passes through.
func TestAPIKeyInterceptorRejectsWrongKey(t *testing.T) {
	const key = "correct-horse"
	interceptor := APIKeyInterceptor(key, nil)

	called := false
	handler := func(_ context.Context, _ any) (any, error) {
		called = true
		return "ok", nil
	}
	info := &grpc.UnaryServerInfo{}

	withKey := func(k string) context.Context {
		return metadata.NewIncomingContext(context.Background(),
			metadata.Pairs("x-api-key", k))
	}

	t.Run("wrong key same length", func(t *testing.T) {
		called = false
		_, err := interceptor(withKey("correct-zebra"), nil, info, handler)
		if status.Code(err) != codes.Unauthenticated {
			t.Fatalf("code = %v, want Unauthenticated", status.Code(err))
		}
		if called {
			t.Fatal("handler should not be called for a wrong key")
		}
	})

	t.Run("wrong key different length", func(t *testing.T) {
		called = false
		_, err := interceptor(withKey("nope"), nil, info, handler)
		if status.Code(err) != codes.Unauthenticated {
			t.Fatalf("code = %v, want Unauthenticated", status.Code(err))
		}
		if called {
			t.Fatal("handler should not be called for a wrong key")
		}
	})

	t.Run("correct key passes through", func(t *testing.T) {
		called = false
		out, err := interceptor(withKey(key), nil, info, handler)
		if err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		if !called {
			t.Fatal("handler should be called for the correct key")
		}
		if out != "ok" {
			t.Fatalf("out = %v, want ok", out)
		}
	})
}

func TestDenyStreams(t *testing.T) {
	in := DenyStreams()
	err := in(nil, nil, &grpc.StreamServerInfo{FullMethod: "/x/Y"}, func(any, grpc.ServerStream) error { return nil })
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("DenyStreams: want Unimplemented, got %v", status.Code(err))
	}
}

// TestDenyStreamsDeniesStreamServerLogs pins down the specific concern that
// motivated APIKeyStreamInterceptor: StreamServerLogs is the first streaming
// RPC on the shared ControlPlaneServer implementation, and the PUBLIC gRPC
// server (pubGrpc in main.go) must keep rejecting it exactly like every other
// stream — DenyStreams doesn't inspect FullMethod at all, so this is really a
// documentation test, but it's cheap insurance against someone "fixing" the
// public server to allow this one RPC through without re-deriving its auth.
func TestDenyStreamsDeniesStreamServerLogs(t *testing.T) {
	in := DenyStreams()
	err := in(nil, nil, &grpc.StreamServerInfo{FullMethod: "/controlplane.v1.ControlPlane/StreamServerLogs"},
		func(any, grpc.ServerStream) error { return nil })
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("DenyStreams must deny StreamServerLogs on the public API: got %v", status.Code(err))
	}
}

// fakeServerStream is a minimal grpc.ServerStream for interceptor tests: only
// Context() is meaningful for APIKeyStreamInterceptor's auth check; the rest
// are no-ops (never invoked before the auth check runs, and the test handlers
// below never call them either).
type fakeServerStream struct{ ctx context.Context }

func (f *fakeServerStream) SetHeader(metadata.MD) error  { return nil }
func (f *fakeServerStream) SendHeader(metadata.MD) error { return nil }
func (f *fakeServerStream) SetTrailer(metadata.MD)       {}
func (f *fakeServerStream) Context() context.Context     { return f.ctx }
func (f *fakeServerStream) SendMsg(any) error            { return nil }
func (f *fakeServerStream) RecvMsg(any) error            { return nil }

// TestAPIKeyStreamInterceptor mirrors TestAPIKeyInterceptorRejectsWrongKey's
// three cases (missing / wrong / correct key) for the STREAM path — this is
// the test that would have caught StreamServerLogs shipping unauthenticated:
// gRPC never runs a UnaryServerInterceptor for streaming RPCs, so without
// this interceptor a streaming RPC registered on gsrv is reachable by anyone
// who can open a TCP connection to it, no key at all.
func TestAPIKeyStreamInterceptor(t *testing.T) {
	interceptor := APIKeyStreamInterceptor("secret", nil)
	info := &grpc.StreamServerInfo{FullMethod: "/controlplane.v1.ControlPlane/StreamServerLogs"}

	var called bool
	var gotStream grpc.ServerStream
	handler := func(_ any, stream grpc.ServerStream) error {
		called = true
		gotStream = stream
		return nil
	}

	t.Run("missing key", func(t *testing.T) {
		called = false
		err := interceptor(nil, &fakeServerStream{ctx: context.Background()}, info, handler)
		if status.Code(err) != codes.Unauthenticated {
			t.Fatalf("missing key: got %v", err)
		}
		if called {
			t.Fatal("handler must not be called for a missing key")
		}
	})

	t.Run("wrong key", func(t *testing.T) {
		called = false
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-api-key", "nope"))
		err := interceptor(nil, &fakeServerStream{ctx: ctx}, info, handler)
		if status.Code(err) != codes.Unauthenticated {
			t.Fatalf("wrong key: got %v", err)
		}
		if called {
			t.Fatal("handler must not be called for a wrong key")
		}
	})

	t.Run("correct key passes through unchanged", func(t *testing.T) {
		called = false
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-api-key", "secret"))
		stream := &fakeServerStream{ctx: ctx}
		err := interceptor(nil, stream, info, handler)
		if err != nil {
			t.Fatalf("correct key: %v", err)
		}
		if !called {
			t.Fatal("handler must be called for the correct key")
		}
		if gotStream != stream {
			t.Fatal("service-key path must pass the original ServerStream through unchanged")
		}
	})
}

// TestAPIKeyStreamInterceptorKeyDeniedForStreamServerLogs proves the stream
// interceptor enforces the SAME scope map as the unary interceptor: a ttk_
// per-account key is denied StreamServerLogs (it's in keyDenied — see
// scopes.go) even though it authenticates fine, because only the bridge's
// shared service key is meant to reach this RPC.
func TestAPIKeyStreamInterceptorKeyDeniedForStreamServerLogs(t *testing.T) {
	resolve := func(_ context.Context, secret string) (string, []string, bool) {
		if secret == "ttk_good" {
			return "acct-1", []string{"servers:read"}, true
		}
		return "", nil, false
	}
	interceptor := APIKeyStreamInterceptor("secret", resolve)
	handler := func(_ any, _ grpc.ServerStream) error { return nil }
	info := &grpc.StreamServerInfo{FullMethod: "/controlplane.v1.ControlPlane/StreamServerLogs"}

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-api-key", "ttk_good"))
	err := interceptor(nil, &fakeServerStream{ctx: ctx}, info, handler)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("ttk_ key on StreamServerLogs (keyDenied): want PermissionDenied, got %v", err)
	}
}

// TestAPIKeyStreamInterceptorBindsAccount proves the ttk_ path rebinds the
// stream's context exactly like applyKeyAuth does for unary calls (account
// bound, x-user-id dropped) — using a scope-allowed method so the bind
// actually reaches the handler instead of being rejected by scope.
func TestAPIKeyStreamInterceptorBindsAccount(t *testing.T) {
	resolve := func(_ context.Context, secret string) (string, []string, bool) {
		if secret == "ttk_good" {
			return "acct-1", []string{ScopeServersRead}, true
		}
		return "", nil, false
	}
	interceptor := APIKeyStreamInterceptor("secret", resolve)
	info := &grpc.StreamServerInfo{FullMethod: "/controlplane.v1.ControlPlane/ListServers"}

	var gotAccount string
	var gotUser []string
	handler := func(_ any, stream grpc.ServerStream) error {
		md, _ := metadata.FromIncomingContext(stream.Context())
		if a := md.Get("x-account-id"); len(a) > 0 {
			gotAccount = a[0]
		}
		gotUser = md.Get("x-user-id")
		return nil
	}

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-api-key", "ttk_good", "x-account-id", "victim-acct", "x-user-id", "evil"))
	if err := interceptor(nil, &fakeServerStream{ctx: ctx}, info, handler); err != nil {
		t.Fatalf("in-scope call: %v", err)
	}
	if gotAccount != "acct-1" {
		t.Fatalf("account not bound to key: got %q want acct-1 (asserted victim-acct must be ignored)", gotAccount)
	}
	if len(gotUser) != 0 {
		t.Fatalf("x-user-id not dropped for key caller: %v", gotUser)
	}
}

// httpResolver returns a KeyResolver where only "ttk_good" is valid,
// granting "servers:read". Used by the AuthorizeKeyHTTP tests.
func httpResolver() KeyResolver {
	return func(_ context.Context, secret string) (string, []string, bool) {
		if secret == "ttk_good" {
			return "acct-http", []string{ScopeServersRead}, true
		}
		return "", nil, false
	}
}

func TestAuthorizeKeyHTTP_MissingKey(t *testing.T) {
	req := httptest.NewRequest("GET", "/v1/servers", nil)
	// no X-Api-Key header at all
	_, err := AuthorizeKeyHTTP(req, ScopeServersRead, httpResolver())
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("missing key: want Unauthenticated, got %v (err=%v)", status.Code(err), err)
	}
}

func TestAuthorizeKeyHTTP_WrongScope(t *testing.T) {
	req := httptest.NewRequest("GET", "/v1/servers", nil)
	req.Header.Set("X-Api-Key", "ttk_good") // only has servers:read
	// require servers:write → PermissionDenied
	_, err := AuthorizeKeyHTTP(req, ScopeServersWrite, httpResolver())
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("wrong scope: want PermissionDenied, got %v (err=%v)", status.Code(err), err)
	}
}

func TestAuthorizeKeyHTTP_BindsAccount(t *testing.T) {
	req := httptest.NewRequest("GET", "/v1/servers", nil)
	req.Header.Set("X-Api-Key", "ttk_good")
	account, err := AuthorizeKeyHTTP(req, ScopeServersRead, httpResolver())
	if err != nil {
		t.Fatalf("valid key in scope: unexpected error %v", err)
	}
	if account != "acct-http" {
		t.Fatalf("account: got %q, want acct-http", account)
	}
}
