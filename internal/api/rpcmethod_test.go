package api

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

func TestMethodFromCtxIsEmptyWithoutTheStamp(t *testing.T) {
	// The zero value must be "deny", not "allow": a request that reached a gate
	// without passing the interceptor gets no override.
	if m, ok := methodFromCtx(context.Background()); ok {
		t.Fatalf("unstamped context returned %q, want no method", m)
	}
	if m, ok := methodFromCtx(withMethod(context.Background(), "")); ok {
		t.Fatalf("empty stamp returned %q, want no method", m)
	}
}

func TestAPIKeyInterceptorStampsTheMethod(t *testing.T) {
	const full = "/controlplane.v1.ControlPlane/GetWallet"
	in := APIKeyInterceptor("svc-key", nil)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-api-key", "svc-key"))
	var seen string
	var ok bool
	_, err := in(ctx, nil, &grpc.UnaryServerInfo{FullMethod: full},
		func(c context.Context, _ any) (any, error) { seen, ok = methodFromCtx(c); return nil, nil })
	if err != nil {
		t.Fatalf("interceptor: %v", err)
	}
	if !ok || seen != full {
		t.Fatalf("handler saw %q,%v; want %q,true", seen, ok, full)
	}
}
