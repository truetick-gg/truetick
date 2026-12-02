package api

import "context"

type methodCtxKey struct{}

// withMethod stamps the gRPC FullMethod into ctx so an authorization decision
// deep inside a handler can ask WHICH RPC it is authorizing.
//
// grpc.Method(ctx) is not usable for this: that value is set by the server
// transport, and the tests in this package call service methods directly, so a
// gate reading it would be permanently empty under test — unprovable exactly
// where it matters. Carrying it explicitly makes the gate seedable.
func withMethod(ctx context.Context, full string) context.Context {
	return context.WithValue(ctx, methodCtxKey{}, full)
}

// methodFromCtx returns the stamped FullMethod. ok==false means the request did
// not come through the interceptor: every caller must read that as "deny".
func methodFromCtx(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(methodCtxKey{}).(string)
	return v, ok && v != ""
}
