package clustersvc_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
)

// peerCtx builds a context carrying a verified mTLS peer whose leaf CommonName
// is cn — mirroring what grpc populates under RequireAndVerifyClientCert.
func peerCtx(cn string) context.Context {
	leaf := &x509.Certificate{Subject: pkix.Name{CommonName: cn}}
	ti := credentials.TLSInfo{State: tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{leaf}},
	}}
	return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: ti})
}

func TestPeerCNExtractsCommonName(t *testing.T) {
	if got := clustersvc.PeerCN(peerCtx("eu-1")); got != "eu-1" {
		t.Fatalf("PeerCN = %q, want eu-1", got)
	}
	if got := clustersvc.PeerCN(context.Background()); got != "" {
		t.Fatalf("PeerCN with no peer = %q, want empty", got)
	}
}

// A node may only heartbeat as itself: a verified peer CN must match the
// claimed NodeId. Closes M-4 (client-supplied NodeId) on the heartbeat path.
func TestHeartbeatRejectsNodeIdMismatch(t *testing.T) {
	nodes := &fakeNodes{}
	srv := clustersvc.NewControlServer(fakeGates{}, nodes, nil, nil, nil, nil, nil)
	_, err := srv.Heartbeat(peerCtx("eu-1"), &clusterv1.HeartbeatRequest{NodeId: "na-1"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("heartbeat as a foreign node must be PermissionDenied, got %v", err)
	}
	if nodes.calls != 0 {
		t.Fatal("MarkAlive must not run for a rejected heartbeat")
	}
	// Same node → allowed.
	if _, err := srv.Heartbeat(peerCtx("eu-1"), &clusterv1.HeartbeatRequest{NodeId: "eu-1"}); err != nil {
		t.Fatalf("heartbeat as own node must succeed, got %v", err)
	}
}

// WatchServers must refuse to stream another node's server specs (which embed
// SFTP password hashes) — bind the watched node to the caller's cert.
func TestWatchServersRejectsForeignNode(t *testing.T) {
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, fakeSource{}, nil, nil, nil)
	stream := &fakeStream{ctx: peerCtx("eu-1")}
	err := srv.WatchServers(&clusterv1.WatchServersRequest{NodeId: "na-1"}, stream)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("watching a foreign node must be PermissionDenied, got %v", err)
	}
}

// ReportState must refuse to mutate a server that belongs to another node
// (addr-hijack / state-corruption vector, M-4).
func TestReportStateRejectsForeignServer(t *testing.T) {
	sink := &fakeSink{}
	src := fakeSource{records: []lifecycle.ServerRecord{{ID: "s1", NodeID: "na-1"}}}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, sink, src, nil, nil, nil)
	_, err := srv.ReportState(peerCtx("eu-1"), &clusterv1.ReportStateRequest{
		NodeId: "eu-1", ServerId: "s1", State: "running", Addr: "evil:25565",
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("reporting state for a foreign node's server must be PermissionDenied, got %v", err)
	}
	if len(sink.states) != 0 || len(sink.addrs) != 0 {
		t.Fatalf("rejected ReportState must not mutate the sink: %+v %+v", sink.states, sink.addrs)
	}
	// Own server → allowed.
	src2 := fakeSource{records: []lifecycle.ServerRecord{{ID: "s2", NodeID: "eu-1"}}}
	srv2 := clustersvc.NewControlServer(fakeGates{}, nil, &fakeSink{}, src2, nil, nil, nil)
	if _, err := srv2.ReportState(peerCtx("eu-1"), &clusterv1.ReportStateRequest{
		NodeId: "eu-1", ServerId: "s2", State: "running",
	}); err != nil {
		t.Fatalf("reporting state for own server must succeed, got %v", err)
	}
}

// The NodeService interceptor permits only the configured control node and
// rejects any other verified caller; an empty controlCN disables the check.
func TestNodeAuthInterceptor(t *testing.T) {
	called := false
	handler := func(ctx context.Context, req any) (any, error) { called = true; return nil, nil }

	deny := clustersvc.NodeAuthUnaryInterceptor("na-control")
	if _, err := deny(peerCtx("eu-1"), nil, nil, handler); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("non-control caller must be denied, got %v", err)
	}
	if called {
		t.Fatal("handler must not run for a denied caller")
	}

	called = false
	if _, err := deny(peerCtx("na-control"), nil, nil, handler); err != nil || !called {
		t.Fatalf("control caller must pass: err=%v called=%v", err, called)
	}

	called = false
	off := clustersvc.NodeAuthUnaryInterceptor("") // disabled
	if _, err := off(peerCtx("eu-1"), nil, nil, handler); err != nil || !called {
		t.Fatalf("empty controlCN must disable the check: err=%v called=%v", err, called)
	}
}

// ReportStartError must refuse a foreign node's server (ADR-0037 pattern) and
// must persist — or clear, with "" — only for the owner node.
func TestReportStartErrorAuthzAndPersist(t *testing.T) {
	type call struct{ id, msg string }
	var calls []call
	rec := func(_ context.Context, id, msg string) error {
		calls = append(calls, call{id, msg})
		return nil
	}
	src := fakeSource{records: []lifecycle.ServerRecord{{ID: "s1", NodeID: "na-1"}}}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, rec, nil)
	_, err := srv.ReportStartError(peerCtx("eu-1"), &clusterv1.ReportStartErrorRequest{ServerId: "s1", Message: "boom"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("foreign node's server must be PermissionDenied, got %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("rejected report must not persist: %+v", calls)
	}
	src2 := fakeSource{records: []lifecycle.ServerRecord{{ID: "s2", NodeID: "eu-1"}}}
	srv2 := clustersvc.NewControlServer(fakeGates{}, nil, nil, src2, nil, rec, nil)
	if _, err := srv2.ReportStartError(peerCtx("eu-1"), &clusterv1.ReportStartErrorRequest{ServerId: "s2", Message: "boom"}); err != nil {
		t.Fatalf("own server must persist, got %v", err)
	}
	if _, err := srv2.ReportStartError(peerCtx("eu-1"), &clusterv1.ReportStartErrorRequest{ServerId: "s2", Message: ""}); err != nil {
		t.Fatalf("clear (empty message) must succeed, got %v", err)
	}
	if len(calls) != 2 || calls[0] != (call{"s2", "boom"}) || calls[1] != (call{"s2", ""}) {
		t.Fatalf("calls = %+v, want [{s2 boom} {s2 }]", calls)
	}
}

// ReportInstallError: same ownership rule and persist/clear contract as
// ReportStartError — an agent node's install failure must reach the DB the
// panel reads (atm-10 on na-3, 2026-09-25: install_failed with no reason).
func TestReportInstallErrorAuthzAndPersist(t *testing.T) {
	type call struct{ id, msg string }
	var calls []call
	rec := func(_ context.Context, id, msg string) error {
		calls = append(calls, call{id, msg})
		return nil
	}
	src := fakeSource{records: []lifecycle.ServerRecord{{ID: "s1", NodeID: "na-1"}, {ID: "s2", NodeID: "eu-1"}}}
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, src, nil, nil, nil)
	srv.SetInstallErrorRecorder(rec)
	_, err := srv.ReportInstallError(peerCtx("eu-1"), &clusterv1.ReportInstallErrorRequest{ServerId: "s1", Message: "boom"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("foreign node's server must be PermissionDenied, got %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("rejected report must not persist: %+v", calls)
	}
	if _, err := srv.ReportInstallError(peerCtx("eu-1"), &clusterv1.ReportInstallErrorRequest{ServerId: "s2", Message: "boom"}); err != nil {
		t.Fatalf("own server must persist, got %v", err)
	}
	if _, err := srv.ReportInstallError(peerCtx("eu-1"), &clusterv1.ReportInstallErrorRequest{ServerId: "s2", Message: ""}); err != nil {
		t.Fatalf("clear (empty message) must succeed, got %v", err)
	}
	if len(calls) != 2 || calls[0] != (call{"s2", "boom"}) || calls[1] != (call{"s2", ""}) {
		t.Fatalf("calls = %+v, want [{s2 boom} {s2 }]", calls)
	}
}

func TestReportInstallErrorNilRecorderUnimplemented(t *testing.T) {
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, fakeSource{}, nil, nil, nil)
	_, err := srv.ReportInstallError(peerCtx("eu-1"), &clusterv1.ReportInstallErrorRequest{ServerId: "s1", Message: "x"})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("nil recorder must be Unimplemented, got %v", err)
	}
}

// Nil recorder → Unimplemented (mirrors ReportState's nil-sink contract).
func TestReportStartErrorNilRecorderUnimplemented(t *testing.T) {
	srv := clustersvc.NewControlServer(fakeGates{}, nil, nil, fakeSource{}, nil, nil, nil)
	_, err := srv.ReportStartError(peerCtx("eu-1"), &clusterv1.ReportStartErrorRequest{ServerId: "s1", Message: "x"})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("nil recorder must be Unimplemented, got %v", err)
	}
}
