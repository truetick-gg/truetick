package api

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"mchost/internal/apikey"
)

// KeyResolver resolves a presented ttk_ secret to its account + scopes.
// ok=false for unknown or revoked keys.
type KeyResolver func(ctx context.Context, secret string) (accountID string, scopes []string, ok bool)

// APIKeyInterceptor authenticates the ControlPlane service. Two trust paths:
//   - the shared service key (panel/bot): trusted, asserts its own account, no scope limits.
//   - a ttk_ per-account key: resolved to (account, scopes); the caller is BOUND to
//     that account (x-account-id rewritten, x-user-id dropped) and scope-gated per RPC.
func APIKeyInterceptor(serviceKey string, resolve KeyResolver) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		// Stamped before any branch so both trust paths carry it.
		ctx = withMethod(ctx, info.FullMethod)
		md, _ := metadata.FromIncomingContext(ctx)
		vals := md.Get("x-api-key")
		if len(vals) == 0 {
			return nil, status.Error(codes.Unauthenticated, "invalid or missing api key")
		}
		presented := vals[0]

		if resolve != nil && strings.HasPrefix(presented, apikey.Prefix) {
			ctx2, err := applyKeyAuth(ctx, info.FullMethod, presented, resolve)
			if err != nil {
				return nil, err
			}
			return handler(ctx2, req)
		}

		// Service key path (unchanged): constant-time compare, trust asserted headers.
		if !serviceKeyMatches(presented, serviceKey) {
			return nil, status.Error(codes.Unauthenticated, "invalid or missing api key")
		}
		return handler(ctx, req)
	}
}

// serviceKeyMatches is the constant-time comparison shared by the unary and
// streaming service-key paths (APIKeyInterceptor / APIKeyStreamInterceptor) —
// factored out so the timing-safe compare exists in exactly one place.
func serviceKeyMatches(presented, serviceKey string) bool {
	return subtle.ConstantTimeCompare([]byte(presented), []byte(serviceKey)) == 1
}

// authorizeKeySecret resolves a ttk_ secret, enforces scope, and returns the bound account.
// allowed==false means the method or endpoint is entirely off-limits to per-account keys.
// scope=="" (with allowed==true) means any valid key is sufficient (no specific scope check).
// This is the single authoritative gate shared by applyKeyAuth (gRPC) and AuthorizeKeyHTTP (HTTP).
// Errors use gRPC status codes: Unauthenticated for invalid/unknown keys, PermissionDenied
// for scope or access failures.
func authorizeKeySecret(ctx context.Context, presented, scope string, allowed bool, resolve KeyResolver) (string, error) {
	account, scopes, ok := resolve(ctx, presented)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "invalid or missing api key")
	}
	if !allowed || (scope != "" && !hasScope(scopes, scope)) {
		return "", status.Error(codes.PermissionDenied, "api key not authorized for this operation")
	}
	return account, nil
}

// applyKeyAuth resolves a ttk_ secret, enforces the per-RPC scope gate, and binds
// the caller to the key's account by rewriting metadata (x-account-id = key account,
// x-user-id dropped). Shared by the panel dual-trust interceptor and the public
// interceptor. Returns a new context on success.
func applyKeyAuth(ctx context.Context, fullMethod, presented string, resolve KeyResolver) (context.Context, error) {
	scope, keyAllowed := requiredScope(fullMethod)
	account, err := authorizeKeySecret(ctx, presented, scope, keyAllowed, resolve)
	if err != nil {
		return nil, err
	}
	md, _ := metadata.FromIncomingContext(ctx)
	md = md.Copy()
	md.Set("x-account-id", account)
	md.Delete("x-user-id")
	// x-client-id is the tta_ app-token identity header (ADR-0084); a ttk_
	// caller has no client of its own and must not be able to smuggle a
	// forged one through to whatever later reads it.
	md.Delete("x-client-id")
	// Declare the caller's kind explicitly. requireMemberOf must not infer
	// "acts for the whole account" from a MISSING x-user-id — that inference is
	// what let the panel bypass every owner-only gate. Set (not Append) so a
	// caller-supplied value is overwritten, never merged.
	md.Set("x-actor-kind", actorKindAccount)
	return metadata.NewIncomingContext(ctx, md), nil
}

func hasScope(scopes []string, want string) bool {
	for _, s := range scopes {
		if s == want {
			return true
		}
	}
	return false
}

// PublicAPIKeyInterceptor authenticates the PUBLIC API surface. Two credential
// kinds, neither of them the service key: a per-account ttk_ key in x-api-key,
// or a user-bound tta_ app token in `authorization: Bearer` (ADR-0084). Order
// for both: resolve kind → per-token rate limit → kind-specific gate.
func PublicAPIKeyInterceptor(resolve KeyResolver, resolveApp AppTokenResolver, limiter *RateLimiter) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		if tok, ok := bearerAppToken(md); ok {
			if limiter != nil && !limiter.Allow(string(apikey.Hash(tok))) {
				return nil, status.Error(codes.ResourceExhausted, "rate limit exceeded")
			}
			ctx2, err := applyAppTokenAuth(ctx, info.FullMethod, tok, resolveApp)
			if err != nil {
				return nil, err
			}
			return handler(ctx2, req)
		}
		vals := md.Get("x-api-key")
		if len(vals) == 0 || !strings.HasPrefix(vals[0], apikey.Prefix) {
			return nil, status.Error(codes.Unauthenticated, "invalid or missing api key")
		}
		presented := vals[0]
		if limiter != nil && !limiter.Allow(string(apikey.Hash(presented))) {
			return nil, status.Error(codes.ResourceExhausted, "rate limit exceeded")
		}
		ctx2, err := applyKeyAuth(ctx, info.FullMethod, presented, resolve)
		if err != nil {
			return nil, err
		}
		return handler(ctx2, req)
	}
}

// AuthorizeKeyHTTP resolves the X-Api-Key on an HTTP request, enforces requiredScope,
// and returns the key's bound account. Mirrors PublicAPIKeyInterceptor's gate exactly.
// Errors use gRPC status codes (Unauthenticated / PermissionDenied) so the HTTP handler
// can map them to appropriate HTTP status codes.
func AuthorizeKeyHTTP(req *http.Request, requiredScope string, resolve KeyResolver) (account string, err error) {
	key := req.Header.Get("X-Api-Key")
	if key == "" || !strings.HasPrefix(key, apikey.Prefix) {
		return "", status.Error(codes.Unauthenticated, "invalid or missing api key")
	}
	// HTTP endpoints that use this helper are always key-allowed (allowed=true);
	// the caller passes the required scope directly.
	return authorizeKeySecret(req.Context(), key, requiredScope, true, resolve)
}

// DenyStreams rejects all streaming RPCs. The public gRPC server has only unary
// RPCs today; this guards against a future streaming RPC being served unauthenticated.
func DenyStreams() grpc.StreamServerInterceptor {
	return func(_ any, _ grpc.ServerStream, _ *grpc.StreamServerInfo, _ grpc.StreamHandler) error {
		return status.Error(codes.Unimplemented, "streaming not available on the public API")
	}
}

// wrappedServerStream overrides Context() on an embedded grpc.ServerStream so
// APIKeyStreamInterceptor can rebind a resolved ttk_ key's account into the
// context the RPC handler sees, exactly like applyKeyAuth rewrites the
// context on the unary path (x-account-id set to the key's account,
// x-user-id dropped). All other ServerStream methods pass through to the
// original stream unchanged.
type wrappedServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (w *wrappedServerStream) Context() context.Context { return w.ctx }

// APIKeyStreamInterceptor is the streaming counterpart to APIKeyInterceptor.
// gRPC does NOT run a UnaryServerInterceptor for streaming RPCs — a server
// constructed with only grpc.UnaryInterceptor(...) serves any streaming RPC
// registered on it completely unauthenticated (this is what made
// StreamServerLogs, the first streaming RPC on the internal gRPC server
// `gsrv`, a real gap: docker logs reachable with no x-api-key at all). This
// interceptor performs the identical check as the unary path — service key
// OR a resolved ttk_ per-account key, scope-gated via requiredScope — and
// must be wired with grpc.StreamInterceptor(...) alongside the unary one.
//
// Shares applyKeyAuth / authorizeKeySecret / requiredScope / serviceKeyMatches
// with APIKeyInterceptor rather than re-implementing any of that logic.
func APIKeyStreamInterceptor(serviceKey string, resolve KeyResolver) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := ss.Context()
		md, _ := metadata.FromIncomingContext(ctx)
		vals := md.Get("x-api-key")
		if len(vals) == 0 {
			return status.Error(codes.Unauthenticated, "invalid or missing api key")
		}
		presented := vals[0]

		if resolve != nil && strings.HasPrefix(presented, apikey.Prefix) {
			ctx2, err := applyKeyAuth(ctx, info.FullMethod, presented, resolve)
			if err != nil {
				return err
			}
			return handler(srv, &wrappedServerStream{ServerStream: ss, ctx: ctx2})
		}

		// Service key path (unchanged): constant-time compare, original stream untouched.
		if !serviceKeyMatches(presented, serviceKey) {
			return status.Error(codes.Unauthenticated, "invalid or missing api key")
		}
		return handler(srv, ss)
	}
}
