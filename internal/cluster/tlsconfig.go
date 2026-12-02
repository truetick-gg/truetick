package cluster

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc/credentials"
)

// MaxMsgBytes is the gRPC message-size cap for the cluster (control↔agent)
// channel. Must be ≥ files.WriteCap (32 MiB) to allow WriteFile to carry its
// maximum inline payload without hitting a ResourceExhausted error at the wire.
// Set to 40 MiB for a comfortable headroom above the 32 MiB file-write ceiling.
const MaxMsgBytes = 40 << 20 // 40 MiB

// HeartbeatInterval is the cadence at which agents send liveness heartbeats to
// the control-plane. All node-down timeout calculations are derived from this
// single value so they stay in lockstep.
const HeartbeatInterval = 10 * time.Second

// NodeDownTimeout is the duration after which a node that has sent no heartbeat
// is considered down. It is 3× HeartbeatInterval (30 s) — one missed beat
// triggers no alarm; two missed beats are suspicious; three is a hard cut.
const NodeDownTimeout = 3 * HeartbeatInterval

func loadPool(caFile string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read CA %q: %w", caFile, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no certs parsed from CA %q", caFile)
	}
	return pool, nil
}

// ServerCreds builds mTLS server credentials that require and verify a
// CA-signed client cert (mutual auth).
func ServerCreds(caFile, certFile, keyFile string) (credentials.TransportCredentials, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load keypair: %w", err)
	}
	pool, err := loadPool(caFile)
	if err != nil {
		return nil, err
	}
	return credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	}), nil
}

// ClientCreds builds mTLS client credentials that verify the server cert
// against the CA and pin serverName.
func ClientCreds(caFile, certFile, keyFile, serverName string) (credentials.TransportCredentials, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load keypair: %w", err)
	}
	pool, err := loadPool(caFile)
	if err != nil {
		return nil, err
	}
	return credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
		ServerName:   serverName,
		MinVersion:   tls.VersionTLS12,
	}), nil
}
