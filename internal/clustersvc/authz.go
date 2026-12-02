package clustersvc

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// PeerCN returns the CommonName of the verified client-leaf certificate on a
// cluster mTLS context, or "" when no verified peer is present. Under
// RequireAndVerifyClientCert (internal/cluster.ServerCreds) a verified chain is
// always present in production, so "" only occurs off the mTLS path (unit
// tests) — where the peer-identity checks below intentionally no-op.
func PeerCN(ctx context.Context) string {
	pr, ok := peer.FromContext(ctx)
	if !ok {
		return ""
	}
	ti, ok := pr.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return ""
	}
	if len(ti.State.VerifiedChains) == 0 || len(ti.State.VerifiedChains[0]) == 0 {
		return ""
	}
	return ti.State.VerifiedChains[0][0].Subject.CommonName
}

// requireClaimedNode rejects a call whose verified peer CN does not match the
// claimed node id (ADR-0037, H-2 / M-4). Enforce-when-present: an empty CN (no
// mTLS — i.e. unit tests) is allowed through; production cluster traffic always
// carries a verified CN.
func requireClaimedNode(ctx context.Context, claimed string) error {
	if cn := PeerCN(ctx); cn != "" && cn != claimed {
		return status.Errorf(codes.PermissionDenied, "cluster: caller %q may not act as node %q", cn, claimed)
	}
	return nil
}

// NodeAuthUnaryInterceptor permits only the control node (matched by leaf CN) to
// call the NodeService — the entire service is control-only (ADR-0037, H-2). An
// empty controlCN disables the check so an un-migrated agent keeps working until
// the operator sets cluster.controlCN; the absence is logged once at startup.
func NodeAuthUnaryInterceptor(controlCN string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := requireControl(ctx, controlCN); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// NodeAuthStreamInterceptor is the streaming counterpart of NodeAuthUnaryInterceptor.
func NodeAuthStreamInterceptor(controlCN string) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := requireControl(ss.Context(), controlCN); err != nil {
			return err
		}
		return handler(srv, ss)
	}
}

// requireControl rejects any caller whose verified CN is not controlCN. When
// controlCN is empty the check is disabled (returns nil).
func requireControl(ctx context.Context, controlCN string) error {
	if controlCN == "" {
		return nil
	}
	if cn := PeerCN(ctx); cn != controlCN {
		return status.Errorf(codes.PermissionDenied, "cluster: NodeService caller %q is not the control node", cn)
	}
	return nil
}
