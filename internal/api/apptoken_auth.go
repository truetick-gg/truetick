package api

import (
	"context"
	"log"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"mchost/internal/apikey"
)

// AppTokenResolver resolves a tta_ secret to the user and app it was issued to
// (ADR-0084). ok=false for unknown, revoked, or disabled-client tokens — that
// is the ONLY case that should surface as Unauthenticated. err is a store
// failure (DB down/network blip) and must stay distinct from "unknown token":
// a launcher that can't tell them apart will treat a transient outage as
// "revoked" and drop an otherwise-good token.
type AppTokenResolver func(ctx context.Context, secret string) (userID, clientID string, scopes []string, ok bool, err error)

// actorKindApp marks a caller acting as a third-party app on behalf of ONE user.
// It carries no account: account gates refuse it (requireMemberOfRole).
const actorKindApp = "app"

// ScopeServersList is the only v1 app scope: see your servers and how to join.
const ScopeServersList = "servers:list"

// appTokenMethods is the complete allowlist for tta_ callers: method → required
// scope ("" = any valid tta_). Anything absent is PermissionDenied. Adding an
// RPC here is a product decision (ADR-0084), never a convenience.
var appTokenMethods = map[string]string{
	"/controlplane.v1.ControlPlane/WhoAmI":        "",
	"/controlplane.v1.ControlPlane/ListMyServers": ScopeServersList,
}

// AppTokenScope reports whether fullMethod is reachable by a tta_ app token
// and, if so, the scope it requires ("" = any valid tta_, e.g. WhoAmI). Used
// by the public-spec generator to annotate the AppToken security requirement
// exactly where appTokenMethods actually allows it — never more, never less.
func AppTokenScope(fullMethod string) (scope string, ok bool) {
	scope, ok = appTokenMethods[fullMethod]
	return scope, ok
}

// bearerAppToken returns the tta_ secret from an `authorization: Bearer …`
// header. The scheme is matched case-insensitively (RFC 7235 §2.1: auth-scheme
// is a token, and tokens are compared case-insensitively) — some launchers
// send "bearer".
func bearerAppToken(md metadata.MD) (string, bool) {
	v := md.Get("authorization")
	if len(v) == 0 {
		return "", false
	}
	h := v[0]
	if len(h) <= 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return "", false
	}
	tok := h[7:]
	if !strings.HasPrefix(tok, apikey.AppPrefix) {
		return "", false
	}
	return tok, true
}

// applyAppTokenAuth resolves the token, enforces the allowlist + scope, and
// rewrites identity metadata: x-user-id/x-client-id/x-actor-kind are SET, and
// x-account-id is DELETED so no account-scoped gate can ever pass for an app.
func applyAppTokenAuth(ctx context.Context, fullMethod, secret string, resolve AppTokenResolver) (context.Context, error) {
	if resolve == nil {
		return nil, status.Error(codes.Unauthenticated, "invalid or missing token")
	}
	userID, clientID, scopes, ok, err := resolve(ctx, secret)
	if err != nil {
		// A store failure is not "invalid token": logged server-side (not
		// returned to the caller — the launcher gets no diagnostic detail from
		// an unauthenticated surface), reported as Unavailable so a launcher
		// retries instead of discarding an otherwise-good token.
		log.Printf("applyAppTokenAuth: resolve tta_ for %s: %v", fullMethod, err)
		return nil, status.Error(codes.Unavailable, "temporarily unavailable")
	}
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "invalid or missing token")
	}
	scope, allowed := appTokenMethods[fullMethod]
	if !allowed || (scope != "" && !hasScope(scopes, scope)) {
		return nil, status.Error(codes.PermissionDenied, "app token not authorized for this operation")
	}
	md, _ := metadata.FromIncomingContext(ctx)
	md = md.Copy()
	md.Delete("x-account-id")
	md.Delete("x-api-key")
	md.Set("x-user-id", userID)
	md.Set("x-client-id", clientID)
	md.Set("x-actor-kind", actorKindApp)
	return metadata.NewIncomingContext(ctx, md), nil
}
