package cluster

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	clusterv1 "mchost/internal/genpb/cluster/v1"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// writeCertSet writes ca.pem, cert.pem, key.pem to dir; cert is CA-signed with given SANs.
func writeCertSet(t *testing.T, dir string, sans []string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<31, 0), IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	caDER, _ := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "test-leaf"}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<31, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, DNSNames: sans}
	caCert, _ := x509.ParseCertificate(caDER)
	leafDER, _ := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	writePEM(t, filepath.Join(dir, "ca.pem"), "CERTIFICATE", caDER)
	writePEM(t, filepath.Join(dir, "cert.pem"), "CERTIFICATE", leafDER)
	kDER, _ := x509.MarshalECPrivateKey(leafKey)
	writePEM(t, filepath.Join(dir, "key.pem"), "EC PRIVATE KEY", kDER)
}

func writePEM(t *testing.T, path, typ string, der []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := pem.Encode(f, &pem.Block{Type: typ, Bytes: der}); err != nil {
		t.Fatal(err)
	}
}

// startNodeServer starts a gRPC server with the given credentials, registers
// an UnimplementedNodeServiceServer, and returns the listener address.
// The server is stopped via t.Cleanup.
func startNodeServer(t *testing.T, opt grpc.ServerOption) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := grpc.NewServer(opt)
	clusterv1.RegisterNodeServiceServer(srv, &clusterv1.UnimplementedNodeServiceServer{})
	go srv.Serve(lis) //nolint:errcheck
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

// TestMTLSHandshakeAcceptsTrusted verifies that a client holding a cert
// signed by the same CA as the server successfully completes a mutual TLS
// handshake and reaches the gRPC application layer (codes.Unimplemented
// means TLS + framing both worked; a transport failure would surface as a
// different error before any gRPC status is received).
func TestMTLSHandshakeAcceptsTrusted(t *testing.T) {
	dir := t.TempDir()
	writeCertSet(t, dir, []string{"localhost"})

	sc, err := ServerCreds(
		filepath.Join(dir, "ca.pem"),
		filepath.Join(dir, "cert.pem"),
		filepath.Join(dir, "key.pem"),
	)
	if err != nil {
		t.Fatalf("ServerCreds: %v", err)
	}

	addr := startNodeServer(t, grpc.Creds(sc))

	cc, err := ClientCreds(
		filepath.Join(dir, "ca.pem"),
		filepath.Join(dir, "cert.pem"),
		filepath.Join(dir, "key.pem"),
		"localhost",
	)
	if err != nil {
		t.Fatalf("ClientCreds: %v", err)
	}

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(cc))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Drive a real RPC — this forces the TLS handshake to complete.
	// The server stub returns codes.Unimplemented, which proves the handshake
	// succeeded: a TLS rejection would surface as a transport error, never
	// reaching the gRPC status layer.
	_, rpcErr := clusterv1.NewNodeServiceClient(conn).GetCapacity(ctx, &clusterv1.Empty{})
	if status.Code(rpcErr) != codes.Unimplemented {
		t.Fatalf("expected codes.Unimplemented (handshake ok, stub reply), got: %v", rpcErr)
	}
	t.Logf("trusted mTLS handshake succeeded: server returned %v as expected", rpcErr)
}

// TestMTLSHandshakeRejectsUntrustedCA verifies that a client presenting a cert
// signed by a DIFFERENT CA than the one the server trusts is rejected at the
// TLS layer — the RPC must fail and must NOT reach gRPC application layer
// (i.e. must not be codes.Unimplemented, which would mean the server accepted
// the handshake).
func TestMTLSHandshakeRejectsUntrustedCA(t *testing.T) {
	serverDir := t.TempDir()
	clientDir := t.TempDir()
	// Each call generates a fresh independent CA — different roots.
	writeCertSet(t, serverDir, []string{"localhost"})
	writeCertSet(t, clientDir, []string{"localhost"})

	sc, err := ServerCreds(
		filepath.Join(serverDir, "ca.pem"),
		filepath.Join(serverDir, "cert.pem"),
		filepath.Join(serverDir, "key.pem"),
	)
	if err != nil {
		t.Fatalf("ServerCreds: %v", err)
	}

	addr := startNodeServer(t, grpc.Creds(sc))

	// Client trusts clientDir's CA; server cert was signed by serverDir's CA.
	// Server also requires client cert signed by serverDir's CA — clientDir's cert fails both checks.
	cc, err := ClientCreds(
		filepath.Join(clientDir, "ca.pem"),
		filepath.Join(clientDir, "cert.pem"),
		filepath.Join(clientDir, "key.pem"),
		"localhost",
	)
	if err != nil {
		t.Fatalf("ClientCreds: %v", err)
	}

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(cc))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Drive a real RPC to force the TLS handshake.
	_, rpcErr := clusterv1.NewNodeServiceClient(conn).GetCapacity(ctx, &clusterv1.Empty{})
	if rpcErr == nil {
		t.Fatal("expected RPC to fail (untrusted CA), but it succeeded")
	}
	if status.Code(rpcErr) == codes.Unimplemented {
		t.Fatalf("RPC reached the server stub — TLS mTLS rejection did NOT fire: %v", rpcErr)
	}
	t.Logf("untrusted CA correctly rejected: %v", rpcErr)
}
